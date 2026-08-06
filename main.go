package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/mail"

	patchcord "github.com/lucasglmt/patchcord/sdk/go-plugin"
)

const (
	pluginID         = "fr.glmtsolutions.patchcord-imap-plugin"
	pluginVersion    = "0.1.0"
	connectorType    = "imap.connection@1"
	listMessagesID   = "imap.list_messages@1"
	getMessageID     = "imap.get_message@1"
	defaultMailbox   = "INBOX"
	defaultListLimit = 10
)

// schema and property helpers keep JSON Schema declarations compact while the
// plugin remains standalone and imports only the Patchcord SDK plus public
// third-party libraries.
func schema(properties map[string]any, required ...string) patchcord.Schema {
	s := patchcord.Schema{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		req := make([]any, len(required))
		for i, r := range required {
			req[i] = r
		}
		s["required"] = req
	}
	return s
}

func stringProp(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func integerProp(description string) map[string]any {
	return map[string]any{"type": "integer", "description": description}
}

func boolProp(description string) map[string]any {
	return map[string]any{"type": "boolean", "description": description}
}

type imapSettings struct {
	Host     string
	Port     int
	Username string
	Password string
	Mailbox  string
	TLS      bool
	StartTLS bool
}

func settingsFromConnector(connector *patchcord.ConnectorConfig) (imapSettings, error) {
	if connector == nil {
		return imapSettings{}, fmt.Errorf("action requires a bound connector")
	}
	if connector.Type != "" && connector.Type != connectorType {
		return imapSettings{}, fmt.Errorf("connector type must be %q", connectorType)
	}

	host, _ := connector.Config["host"].(string)
	if host == "" {
		return imapSettings{}, fmt.Errorf("connector config %q must be a non-empty string", "host")
	}
	username, _ := connector.Config["username"].(string)
	if username == "" {
		return imapSettings{}, fmt.Errorf("connector config %q must be a non-empty string", "username")
	}
	password, _ := connector.Secrets["password"].(string)
	if password == "" {
		return imapSettings{}, fmt.Errorf("connector secret %q must be a non-empty string", "password")
	}

	settings := imapSettings{
		Host:     host,
		Username: username,
		Password: password,
		Mailbox:  defaultMailbox,
		TLS:      true,
	}
	if mailbox, _ := connector.Config["mailbox"].(string); mailbox != "" {
		settings.Mailbox = mailbox
	}
	if tlsValue, ok := connector.Config["tls"].(bool); ok {
		settings.TLS = tlsValue
	}
	if startTLS, ok := connector.Config["start_tls"].(bool); ok {
		settings.StartTLS = startTLS
	}
	settings.Port = defaultPort(settings.TLS, settings.StartTLS)
	if port, ok := numberToInt(connector.Config["port"]); ok {
		if port <= 0 || port > 65535 {
			return imapSettings{}, fmt.Errorf("connector config %q must be a TCP port between 1 and 65535", "port")
		}
		settings.Port = port
	}

	return settings, nil
}

func defaultPort(useTLS, startTLS bool) int {
	if startTLS || !useTLS {
		return 143
	}
	return 993
}

func mailboxFromInput(input patchcord.ActionInput, fallback string) (string, error) {
	mailbox, _ := input["mailbox"].(string)
	if mailbox == "" {
		mailbox = fallback
	}
	if mailbox == "" {
		return "", fmt.Errorf("mailbox must be a non-empty string")
	}
	return mailbox, nil
}

func numberToInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case uint32:
		return int(n), true
	case uint64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

type imapMessage struct {
	SeqNum       uint32
	UID          imap.UID
	Flags        []imap.Flag
	Envelope     *imap.Envelope
	InternalDate time.Time
	Size         int64
	RawBody      []byte
}

type imapSession interface {
	Select(mailbox string) error
	Search(criteria *imap.SearchCriteria) ([]imap.UID, error)
	Fetch(uids []imap.UID, includeBody bool) ([]imapMessage, error)
	Logout() error
	Close() error
}

var dialIMAP = dialRealIMAP

type realIMAPSession struct {
	client *imapclient.Client
}

func dialRealIMAP(_ context.Context, settings imapSettings) (imapSession, error) {
	address := net.JoinHostPort(settings.Host, fmt.Sprintf("%d", settings.Port))
	options := &imapclient.Options{
		TLSConfig: &tls.Config{ServerName: settings.Host, MinVersion: tls.VersionTLS12},
		Dialer:    &net.Dialer{Timeout: 30 * time.Second},
	}

	var (
		client *imapclient.Client
		err    error
	)
	switch {
	case settings.StartTLS:
		client, err = imapclient.DialStartTLS(address, options)
	case settings.TLS:
		client, err = imapclient.DialTLS(address, options)
	default:
		client, err = imapclient.DialInsecure(address, options)
	}
	if err != nil {
		return nil, fmt.Errorf("connect to IMAP server: %w", err)
	}

	if err := client.Login(settings.Username, settings.Password).Wait(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("login to IMAP server: %w", err)
	}

	return &realIMAPSession{client: client}, nil
}

func (s *realIMAPSession) Select(mailbox string) error {
	_, err := s.client.Select(mailbox, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		return fmt.Errorf("select mailbox %q: %w", mailbox, err)
	}
	return nil
}

func (s *realIMAPSession) Search(criteria *imap.SearchCriteria) ([]imap.UID, error) {
	data, err := s.client.UIDSearch(criteria, nil).Wait()
	if err != nil {
		return nil, fmt.Errorf("search messages: %w", err)
	}
	return data.AllUIDs(), nil
}

func (s *realIMAPSession) Fetch(uids []imap.UID, includeBody bool) ([]imapMessage, error) {
	if len(uids) == 0 {
		return nil, nil
	}
	set := imap.UIDSetNum(uids...)
	bodySection := &imap.FetchItemBodySection{Peek: true}
	options := &imap.FetchOptions{
		Envelope:     true,
		Flags:        true,
		InternalDate: true,
		RFC822Size:   true,
		UID:          true,
	}
	if includeBody {
		options.BodySection = []*imap.FetchItemBodySection{bodySection}
	}

	buffers, err := s.client.Fetch(set, options).Collect()
	if err != nil {
		return nil, fmt.Errorf("fetch messages: %w", err)
	}

	messages := make([]imapMessage, 0, len(buffers))
	for _, buf := range buffers {
		msg := imapMessage{
			SeqNum:       buf.SeqNum,
			UID:          buf.UID,
			Flags:        buf.Flags,
			Envelope:     buf.Envelope,
			InternalDate: buf.InternalDate,
			Size:         buf.RFC822Size,
		}
		if includeBody {
			msg.RawBody = buf.FindBodySection(bodySection)
		}
		messages = append(messages, msg)
	}
	return messages, nil
}

func (s *realIMAPSession) Logout() error {
	return s.client.Logout().Wait()
}

func (s *realIMAPSession) Close() error {
	return s.client.Close()
}

func openSession(ctx context.Context, connector *patchcord.ConnectorConfig) (imapSettings, imapSession, error) {
	settings, err := settingsFromConnector(connector)
	if err != nil {
		return imapSettings{}, nil, err
	}
	session, err := dialIMAP(ctx, settings)
	if err != nil {
		return imapSettings{}, nil, err
	}
	return settings, session, nil
}

func closeSession(session imapSession) {
	if session == nil {
		return
	}
	_ = session.Logout()
	_ = session.Close()
}

func buildSearchCriteria(input patchcord.ActionInput) (*imap.SearchCriteria, error) {
	criteria := &imap.SearchCriteria{}

	read, hasRead := input["read"].(bool)
	unread, hasUnread := input["unread"].(bool)
	if hasRead && hasUnread && read && unread {
		return nil, fmt.Errorf("inputs %q and %q cannot both be true", "read", "unread")
	}
	if hasRead && read {
		criteria.Flag = append(criteria.Flag, imap.FlagSeen)
	}
	if hasUnread && unread {
		criteria.NotFlag = append(criteria.NotFlag, imap.FlagSeen)
	}
	for _, filter := range []struct {
		inputKey  string
		headerKey string
	}{
		{"from", "From"},
		{"to", "To"},
		{"subject", "Subject"},
	} {
		value, _ := input[filter.inputKey].(string)
		if value != "" {
			criteria.Header = append(criteria.Header, imap.SearchCriteriaHeaderField{
				Key:   filter.headerKey,
				Value: value,
			})
		}
	}

	return criteria, nil
}

func listLimit(input patchcord.ActionInput) (int, error) {
	if raw, ok := input["limit"]; ok {
		limit, ok := numberToInt(raw)
		if !ok || limit <= 0 {
			return 0, fmt.Errorf("input %q must be a positive integer", "limit")
		}
		return limit, nil
	}
	return defaultListLimit, nil
}

func includeBody(input patchcord.ActionInput) bool {
	if value, ok := input["include_body"].(bool); ok {
		return value
	}
	return true
}

func newestUIDs(uids []imap.UID, limit int) []imap.UID {
	copied := append([]imap.UID(nil), uids...)
	sort.Slice(copied, func(i, j int) bool { return copied[i] > copied[j] })
	if len(copied) > limit {
		copied = copied[:limit]
	}
	return copied
}

func sortMessagesNewestFirst(messages []imapMessage) {
	sort.Slice(messages, func(i, j int) bool { return messages[i].UID > messages[j].UID })
}

func messageSummaryOutput(msg imapMessage) map[string]any {
	envelope := msg.Envelope
	subject := ""
	var date time.Time
	from, to := []any{}, []any{}
	if envelope != nil {
		subject = envelope.Subject
		date = envelope.Date
		from = addressesOutput(envelope.From)
		to = addressesOutput(envelope.To)
	}
	if date.IsZero() {
		date = msg.InternalDate
	}

	return map[string]any{
		"uid":     float64(msg.UID),
		"seq_num": float64(msg.SeqNum),
		"subject": subject,
		"from":    from,
		"to":      to,
		"date":    formatTime(date),
		"flags":   flagsOutput(msg.Flags),
		"seen":    hasFlag(msg.Flags, imap.FlagSeen),
		"size":    float64(msg.Size),
	}
}

func messageOutput(msg imapMessage, withBody bool) map[string]any {
	out := messageSummaryOutput(msg)
	if withBody {
		out["body"] = extractTextBody(msg.RawBody)
	}
	return out
}

func addressesOutput(addresses []imap.Address) []any {
	out := make([]any, 0, len(addresses))
	for _, addr := range addresses {
		email := addr.Addr()
		if email == "" {
			continue
		}
		out = append(out, map[string]any{
			"name":  addr.Name,
			"email": email,
		})
	}
	return out
}

func flagsOutput(flags []imap.Flag) []any {
	out := make([]any, 0, len(flags))
	for _, flag := range flags {
		out = append(out, string(flag))
	}
	return out
}

func hasFlag(flags []imap.Flag, want imap.Flag) bool {
	for _, flag := range flags {
		if strings.EqualFold(string(flag), string(want)) {
			return true
		}
	}
	return false
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

func extractTextBody(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}

	reader, err := mail.CreateReader(bytes.NewReader(raw))
	if err != nil && reader == nil {
		return string(raw)
	}
	defer reader.Close()

	var firstText string
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil && part == nil {
			break
		}
		inline, ok := part.Header.(*mail.InlineHeader)
		if !ok {
			continue
		}
		contentType, _, _ := inline.ContentType()
		if !strings.HasPrefix(strings.ToLower(contentType), "text/") {
			continue
		}
		body, readErr := io.ReadAll(part.Body)
		if readErr != nil {
			continue
		}
		text := string(body)
		if strings.EqualFold(contentType, "text/plain") {
			return text
		}
		if firstText == "" {
			firstText = text
		}
	}
	if firstText != "" {
		return firstText
	}
	return string(raw)
}

type listMessagesAction struct{}

func (listMessagesAction) ID() string { return listMessagesID }

func (listMessagesAction) Description() string {
	return "Retrieves IMAP message summaries from a mailbox, optionally filtered by read state and headers."
}

func (listMessagesAction) InputSchema() patchcord.Schema {
	return schema(map[string]any{
		"mailbox": stringProp("Mailbox to search. Defaults to the connector mailbox, then INBOX."),
		"limit":   integerProp("Maximum number of newest matching messages to return. Defaults to 10."),
		"read":    boolProp("When true, only return messages marked as read."),
		"unread":  boolProp("When true, only return messages not marked as read."),
		"from":    stringProp("Case-insensitive IMAP header search value for the From field."),
		"to":      stringProp("Case-insensitive IMAP header search value for the To field."),
		"subject": stringProp("Case-insensitive IMAP header search value for the Subject field."),
	})
}

func (listMessagesAction) OutputSchema() patchcord.Schema {
	messageSchema := mailMessageSchema(false)
	return schema(map[string]any{
		"messages": map[string]any{
			"type":        "array",
			"description": "Newest matching messages first.",
			"items":       messageSchema,
		},
		"count": integerProp("Number of messages returned."),
	}, "messages", "count")
}

func (listMessagesAction) Run(ctx context.Context, input patchcord.ActionInput, connector *patchcord.ConnectorConfig) (patchcord.ActionOutput, error) {
	settings, session, err := openSession(ctx, connector)
	if err != nil {
		return nil, err
	}
	defer closeSession(session)

	mailbox, err := mailboxFromInput(input, settings.Mailbox)
	if err != nil {
		return nil, err
	}
	if err := session.Select(mailbox); err != nil {
		return nil, err
	}
	criteria, err := buildSearchCriteria(input)
	if err != nil {
		return nil, err
	}
	limit, err := listLimit(input)
	if err != nil {
		return nil, err
	}

	uids, err := session.Search(criteria)
	if err != nil {
		return nil, err
	}
	uids = newestUIDs(uids, limit)

	messages, err := session.Fetch(uids, false)
	if err != nil {
		return nil, err
	}
	sortMessagesNewestFirst(messages)

	items := make([]any, 0, len(messages))
	for _, msg := range messages {
		items = append(items, messageSummaryOutput(msg))
	}
	return patchcord.ActionOutput{
		"messages": items,
		"count":    len(items),
	}, nil
}

type getMessageAction struct{}

func (getMessageAction) ID() string { return getMessageID }

func (getMessageAction) Description() string {
	return "Retrieves one IMAP message by UID from a mailbox."
}

func (getMessageAction) InputSchema() patchcord.Schema {
	return schema(map[string]any{
		"uid":          integerProp("IMAP UID of the message to retrieve."),
		"mailbox":      stringProp("Mailbox containing the message. Defaults to the connector mailbox, then INBOX."),
		"include_body": boolProp("Whether to include the message text body. Defaults to true."),
	}, "uid")
}

func (getMessageAction) OutputSchema() patchcord.Schema {
	return schema(map[string]any{
		"message": mailMessageSchema(true),
	}, "message")
}

func (getMessageAction) Run(ctx context.Context, input patchcord.ActionInput, connector *patchcord.ConnectorConfig) (patchcord.ActionOutput, error) {
	settings, session, err := openSession(ctx, connector)
	if err != nil {
		return nil, err
	}
	defer closeSession(session)

	uidInt, ok := numberToInt(input["uid"])
	if !ok || uidInt <= 0 {
		return nil, fmt.Errorf("input %q must be a positive integer", "uid")
	}
	mailbox, err := mailboxFromInput(input, settings.Mailbox)
	if err != nil {
		return nil, err
	}
	withBody := includeBody(input)

	if err := session.Select(mailbox); err != nil {
		return nil, err
	}
	messages, err := session.Fetch([]imap.UID{imap.UID(uidInt)}, withBody)
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		return nil, fmt.Errorf("message with UID %d was not found in mailbox %q", uidInt, mailbox)
	}

	return patchcord.ActionOutput{
		"message": messageOutput(messages[0], withBody),
	}, nil
}

type imapTester struct{}

func (imapTester) TestConnector(ctx context.Context, connector patchcord.ConnectorConfig) error {
	settings, session, err := openSession(ctx, &connector)
	if err != nil {
		return err
	}
	defer closeSession(session)

	if err := session.Select(settings.Mailbox); err != nil {
		return err
	}
	return nil
}

func mailMessageSchema(includeBody bool) map[string]any {
	addressSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name":  stringProp("Display name."),
			"email": stringProp("Email address."),
		},
	}
	properties := map[string]any{
		"uid":     integerProp("IMAP UID."),
		"seq_num": integerProp("Mailbox sequence number at fetch time."),
		"subject": stringProp("Message subject."),
		"from": map[string]any{
			"type":  "array",
			"items": addressSchema,
		},
		"to": map[string]any{
			"type":  "array",
			"items": addressSchema,
		},
		"date":  stringProp("Message date in RFC3339 format, or empty if unavailable."),
		"flags": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"seen":  boolProp("Whether the message has the \\\\Seen flag."),
		"size":  integerProp("Message size in bytes when reported by the server."),
	}
	required := []string{"uid", "seq_num", "subject", "from", "to", "date", "flags", "seen", "size"}
	if includeBody {
		properties["body"] = stringProp("Best-effort text body extracted from the message, or raw RFC822 content if no text part is found.")
		required = append(required, "body")
	}
	return schema(properties, required...)
}

func connectorConfigSchema() patchcord.Schema {
	return schema(map[string]any{
		"host":      stringProp("IMAP server hostname, e.g. imap.example.com."),
		"port":      integerProp("IMAP server port. Defaults to 993 for TLS and 143 for STARTTLS/insecure."),
		"username":  stringProp("Username used for IMAP LOGIN authentication."),
		"mailbox":   stringProp("Default mailbox to use. Defaults to INBOX."),
		"tls":       boolProp("Use implicit TLS. Defaults to true. Ignored when start_tls is true."),
		"start_tls": boolProp("Use STARTTLS on a plain connection. Defaults to false."),
	}, "host", "username")
}

func main() {
	plugin := patchcord.Plugin{
		Manifest: patchcord.Manifest{
			ID:      pluginID,
			Version: pluginVersion,
		},
		Actions: []patchcord.Action{
			listMessagesAction{},
			getMessageAction{},
		},
		Connectors: []patchcord.Connector{
			{
				Type:         connectorType,
				Description:  "An IMAP mailbox connection authenticated with a password secret.",
				ConfigSchema: connectorConfigSchema(),
			},
		},
		Tester: imapTester{},
		Permissions: []string{
			"network.outbound",
		},
	}

	if err := patchcord.Serve(plugin); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
