# Patchcord IMAP Plugin

This Patchcord plugin provides actions for retrieving email messages from an
IMAP mailbox. It runs as a standalone Patchcord plugin process and uses a bound
connector for mailbox credentials.

## Connector

### `imap.connection@1`

Connects to an IMAP account with username/password authentication.

Non-secret configuration:

| Field | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `host` | string | yes | | IMAP server hostname, for example `imap.example.com`. |
| `username` | string | yes | | Username used for IMAP `LOGIN`. |
| `port` | integer | no | `993` for TLS, `143` for STARTTLS/insecure | IMAP server port. |
| `mailbox` | string | no | `INBOX` | Default mailbox for actions and connector tests. |
| `tls` | boolean | no | `true` | Use implicit TLS. Ignored when `start_tls` is true. |
| `start_tls` | boolean | no | `false` | Use STARTTLS on a plain TCP connection. |

Secret values:

| Secret | Required | Description |
| --- | --- | --- |
| `password` | yes | Password or app password for the IMAP account. |

Secrets are never declared in the connector schema and are never returned by the
actions.

## Actions

### `imap.list_messages@1`

Retrieves message summaries from a mailbox. Results are returned newest UID
first.

Input:

| Field | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `mailbox` | string | no | connector mailbox / `INBOX` | Mailbox to search. |
| `limit` | integer | no | `10` | Maximum number of newest matching messages to return. |
| `read` | boolean | no | | When true, only return messages with the `\\Seen` flag. |
| `unread` | boolean | no | | When true, only return messages without the `\\Seen` flag. |
| `from` | string | no | | IMAP header search value for the `From` field. |
| `to` | string | no | | IMAP header search value for the `To` field. |
| `subject` | string | no | | IMAP header search value for the `Subject` field. |

Output:

```json
{
  "messages": [
    {
      "uid": 42,
      "seq_num": 7,
      "subject": "Hello",
      "from": [{"name": "Alice", "email": "alice@example.com"}],
      "to": [{"name": "Bob", "email": "bob@example.com"}],
      "date": "2026-08-06T12:00:00Z",
      "flags": ["\\Seen"],
      "seen": true,
      "size": 12345
    }
  ],
  "count": 1
}
```

`read` and `unread` cannot both be true.

### `imap.get_message@1`

Retrieves one message by IMAP UID.

Input:

| Field | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `uid` | integer | yes | | IMAP UID of the message to retrieve. |
| `mailbox` | string | no | connector mailbox / `INBOX` | Mailbox containing the message. |
| `include_body` | boolean | no | `true` | Include a best-effort text body. |

Output:

```json
{
  "message": {
    "uid": 42,
    "seq_num": 7,
    "subject": "Hello",
    "from": [{"name": "Alice", "email": "alice@example.com"}],
    "to": [{"name": "Bob", "email": "bob@example.com"}],
    "date": "2026-08-06T12:00:00Z",
    "flags": ["\\Seen"],
    "seen": true,
    "size": 12345,
    "body": "Hello Bob!"
  }
}
```

When `include_body` is true, the action fetches `BODY.PEEK[]` so the message is
not marked as read by the fetch itself. The plugin returns the first
`text/plain` MIME part when available, otherwise another inline `text/*` part,
otherwise the raw RFC822 message content.

## Development

```bash
go mod tidy
go test ./...
make build
make pack
make install-local
patchcord plugin inspect fr.glmtsolutions.patchcord-imap-plugin
```

The plugin declares the `network.outbound` permission because it connects to
IMAP servers.
