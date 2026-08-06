package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	patchcord "github.com/lucasglmt/patchcord/sdk/go-plugin"
)

type fakeIMAPSession struct {
	selected   []string
	searches   []*imap.SearchCriteria
	fetchUIDs  []imap.UID
	fetchBody  bool
	loggedOut  bool
	closed     bool
	searchUIDs []imap.UID
	messages   []imapMessage
	selectErr  error
	searchErr  error
	fetchErr   error
}

func (s *fakeIMAPSession) Select(mailbox string) error {
	s.selected = append(s.selected, mailbox)
	return s.selectErr
}

func (s *fakeIMAPSession) Search(criteria *imap.SearchCriteria) ([]imap.UID, error) {
	s.searches = append(s.searches, criteria)
	return s.searchUIDs, s.searchErr
}

func (s *fakeIMAPSession) Fetch(uids []imap.UID, includeBody bool) ([]imapMessage, error) {
	s.fetchUIDs = append([]imap.UID(nil), uids...)
	s.fetchBody = includeBody
	return s.messages, s.fetchErr
}

func (s *fakeIMAPSession) Logout() error {
	s.loggedOut = true
	return nil
}

func (s *fakeIMAPSession) Close() error {
	s.closed = true
	return nil
}

func validConnector() *patchcord.ConnectorConfig {
	return &patchcord.ConnectorConfig{
		Type: connectorType,
		Config: map[string]any{
			"host":     "imap.example.com",
			"username": "alice",
		},
		Secrets: map[string]any{"password": "secret"},
	}
}

func withDialer(t *testing.T, session *fakeIMAPSession) *imapSettings {
	t.Helper()
	var gotSettings imapSettings
	original := dialIMAP
	dialIMAP = func(_ context.Context, settings imapSettings) (imapSession, error) {
		gotSettings = settings
		return session, nil
	}
	t.Cleanup(func() { dialIMAP = original })
	return &gotSettings
}

func TestSettingsFromConnector(t *testing.T) {
	t.Run("applies secure defaults", func(t *testing.T) {
		settings, err := settingsFromConnector(validConnector())
		if err != nil {
			t.Fatalf("settingsFromConnector() error = %v", err)
		}
		if settings.Host != "imap.example.com" || settings.Username != "alice" || settings.Mailbox != defaultMailbox {
			t.Fatalf("settings = %+v, want host username and default INBOX", settings)
		}
		if !settings.TLS || settings.StartTLS || settings.Port != 993 {
			t.Fatalf("settings = %+v, want implicit TLS on port 993", settings)
		}
	})

	t.Run("start tls defaults to port 143", func(t *testing.T) {
		connector := validConnector()
		connector.Config["start_tls"] = true

		settings, err := settingsFromConnector(connector)
		if err != nil {
			t.Fatalf("settingsFromConnector() error = %v", err)
		}
		if !settings.StartTLS || settings.Port != 143 {
			t.Fatalf("settings = %+v, want STARTTLS on port 143", settings)
		}
	})

	t.Run("requires password without leaking it", func(t *testing.T) {
		connector := validConnector()
		connector.Secrets = map[string]any{}

		_, err := settingsFromConnector(connector)
		if err == nil {
			t.Fatal("expected an error, got nil")
		}
		if strings.Contains(err.Error(), "secret-value") {
			t.Fatalf("error leaked secret: %v", err)
		}
	})
}

func TestBuildSearchCriteria(t *testing.T) {
	criteria, err := buildSearchCriteria(patchcord.ActionInput{
		"unread":  true,
		"from":    "alerts@example.com",
		"to":      "ops@example.com",
		"subject": "Incident",
	})
	if err != nil {
		t.Fatalf("buildSearchCriteria() error = %v", err)
	}
	if len(criteria.NotFlag) != 1 || criteria.NotFlag[0] != imap.FlagSeen {
		t.Fatalf("NotFlag = %v, want \\\\Seen", criteria.NotFlag)
	}
	if len(criteria.Header) != 3 {
		t.Fatalf("Header = %v, want 3 filters", criteria.Header)
	}
	if criteria.Header[0].Key != "From" || criteria.Header[0].Value != "alerts@example.com" {
		t.Fatalf("first header filter = %+v, want From alerts@example.com", criteria.Header[0])
	}

	_, err = buildSearchCriteria(patchcord.ActionInput{"read": true, "unread": true})
	if err == nil {
		t.Fatal("expected conflicting read/unread filters to fail")
	}
}

func TestListMessagesAction_Run(t *testing.T) {
	date := time.Date(2026, 8, 6, 12, 0, 0, 0, time.UTC)
	session := &fakeIMAPSession{
		searchUIDs: []imap.UID{1, 2, 3, 4},
		messages: []imapMessage{
			{
				SeqNum: 4,
				UID:    4,
				Flags:  []imap.Flag{imap.FlagSeen},
				Envelope: &imap.Envelope{
					Date:    date,
					Subject: "Newest",
					From:    []imap.Address{{Name: "Alice", Mailbox: "alice", Host: "example.com"}},
					To:      []imap.Address{{Name: "Bob", Mailbox: "bob", Host: "example.com"}},
				},
				Size: 1234,
			},
			{
				SeqNum:   3,
				UID:      3,
				Flags:    []imap.Flag{},
				Envelope: &imap.Envelope{Subject: "Older"},
				Size:     567,
			},
		},
	}
	gotSettings := withDialer(t, session)

	output, err := listMessagesAction{}.Run(context.Background(), patchcord.ActionInput{
		"mailbox": "Archive",
		"limit":   float64(2),
		"read":    true,
	}, validConnector())
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if gotSettings.Port != 993 || gotSettings.Mailbox != defaultMailbox {
		t.Fatalf("dial settings = %+v, want defaults", gotSettings)
	}
	if len(session.selected) != 1 || session.selected[0] != "Archive" {
		t.Fatalf("selected = %v, want Archive", session.selected)
	}
	if len(session.searches) != 1 || len(session.searches[0].Flag) != 1 || session.searches[0].Flag[0] != imap.FlagSeen {
		t.Fatalf("search criteria = %+v, want read filter", session.searches)
	}
	if got := session.fetchUIDs; len(got) != 2 || got[0] != 4 || got[1] != 3 {
		t.Fatalf("fetchUIDs = %v, want [4 3]", got)
	}
	if session.fetchBody {
		t.Fatal("list action should not fetch message bodies")
	}
	if !session.loggedOut || !session.closed {
		t.Fatal("session was not closed")
	}

	if output["count"] != 2 {
		t.Fatalf("count = %v, want 2", output["count"])
	}
	messages, ok := output["messages"].([]any)
	if !ok || len(messages) != 2 {
		t.Fatalf("messages = %#v, want two summaries", output["messages"])
	}
	first := messages[0].(map[string]any)
	if first["uid"] != float64(4) || first["subject"] != "Newest" || first["seen"] != true {
		t.Fatalf("first summary = %#v, want UID 4 Newest seen", first)
	}
	from := first["from"].([]any)[0].(map[string]any)
	if from["email"] != "alice@example.com" {
		t.Fatalf("from = %#v, want alice@example.com", from)
	}
}

func TestGetMessageAction_Run(t *testing.T) {
	raw := "From: Alice <alice@example.com>\r\nTo: Bob <bob@example.com>\r\nSubject: Hello\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nHello Bob!"
	session := &fakeIMAPSession{
		messages: []imapMessage{{
			SeqNum: 9,
			UID:    42,
			Envelope: &imap.Envelope{
				Subject: "Hello",
				From:    []imap.Address{{Name: "Alice", Mailbox: "alice", Host: "example.com"}},
				To:      []imap.Address{{Name: "Bob", Mailbox: "bob", Host: "example.com"}},
			},
			RawBody: []byte(raw),
		}},
	}
	withDialer(t, session)

	output, err := getMessageAction{}.Run(context.Background(), patchcord.ActionInput{
		"uid": float64(42),
	}, validConnector())
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got := session.fetchUIDs; len(got) != 1 || got[0] != 42 {
		t.Fatalf("fetchUIDs = %v, want [42]", got)
	}
	if !session.fetchBody {
		t.Fatal("get action should fetch the body by default")
	}
	message := output["message"].(map[string]any)
	if message["uid"] != float64(42) || message["body"] != "Hello Bob!" {
		t.Fatalf("message = %#v, want UID 42 with text body", message)
	}
}

func TestGetMessageAction_Run_Validation(t *testing.T) {
	t.Run("requires connector", func(t *testing.T) {
		_, err := getMessageAction{}.Run(context.Background(), patchcord.ActionInput{"uid": float64(1)}, nil)
		if err == nil {
			t.Fatal("expected an error, got nil")
		}
	})

	t.Run("requires uid", func(t *testing.T) {
		session := &fakeIMAPSession{}
		withDialer(t, session)

		_, err := getMessageAction{}.Run(context.Background(), patchcord.ActionInput{}, validConnector())
		if err == nil {
			t.Fatal("expected an error, got nil")
		}
	})

	t.Run("returns not found when fetch has no messages", func(t *testing.T) {
		session := &fakeIMAPSession{}
		withDialer(t, session)

		_, err := getMessageAction{}.Run(context.Background(), patchcord.ActionInput{"uid": float64(999)}, validConnector())
		if err == nil {
			t.Fatal("expected an error, got nil")
		}
		if !strings.Contains(err.Error(), "999") {
			t.Fatalf("error = %q, want it to identify the missing UID", err)
		}
	})
}

func TestExtractTextBody(t *testing.T) {
	raw := strings.Join([]string{
		"From: Alice <alice@example.com>",
		"To: Bob <bob@example.com>",
		"Subject: Multipart",
		"MIME-Version: 1.0",
		`Content-Type: multipart/alternative; boundary="b"`,
		"",
		"--b",
		"Content-Type: text/html; charset=utf-8",
		"",
		"<p>Hello</p>",
		"--b",
		"Content-Type: text/plain; charset=utf-8",
		"",
		"Hello plain",
		"--b--",
		"",
	}, "\r\n")

	if got := extractTextBody([]byte(raw)); got != "Hello plain" {
		t.Fatalf("extractTextBody() = %q, want %q", got, "Hello plain")
	}
}

func TestIMAPTester(t *testing.T) {
	session := &fakeIMAPSession{}
	withDialer(t, session)

	if err := (imapTester{}).TestConnector(context.Background(), *validConnector()); err != nil {
		t.Fatalf("TestConnector() error = %v", err)
	}
	if len(session.selected) != 1 || session.selected[0] != defaultMailbox {
		t.Fatalf("selected = %v, want default mailbox", session.selected)
	}
	if !session.loggedOut || !session.closed {
		t.Fatal("session was not closed")
	}
}
