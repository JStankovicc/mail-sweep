# mail-sweep

Local IMAP inbox cleaner with a web UI. It connects over TLS, filters out spam, promotional mail, and disposable automated reports using a local System 1 decision model (`laya:multilingual` via [Ollaya](https://github.com/ollaya-dev/ollaya)), and moves selected messages to Trash without sending mail to any external API.

## How it works

Every message in `INBOX` passes through four ordered stages:

```text
Message (From, Subject, Date)
  │
  ├─ 1. Explicit rules (subject keyword / exact sender) ──────► Trash
  │
  ├─ 2. Protected categories (EN + SR) ───────────────────────► Keep
  │     invoices, bank statements, orders, activations,
  │     OTP/2FA codes, licenses, client/account settings
  │
  ├─ 3. Automated reports (cron, Wordfence, backup, etc.)
  │     ├─ older than 48h ────────────────────────────────────► Trash
  │     └─ under 48h: scan full body (up to 100 KB)
  │           ├─ error / warning / failure / empty ───────────► Keep
  │           └─ clean ───────────────────────────────────────► Trash
  │
  └─ 4. Laya Multilingual (POST /v1/systemone)
        ├─ Pass 1: sender, subject, date
        │     ├─ keep ────────────────────────────────────────► Keep
        │     ├─ drop (p >= 0.65) ────────────────────────────► Trash
        │     └─ read / uncertain drop ──┐
        └─ Pass 2: head+tail body snippet◄┘
              ├─ drop (p >= 0.60) ────────────────────────────► Trash
              └─ keep / low confidence / error ───────────────► Keep
```

"Delete" always means IMAP `MOVE` to the `\Trash` mailbox (or a matching Trash folder such as `Trash`, `Deleted`, or `Korpa`). The app never sends `EXPUNGE`, so removed messages stay recoverable until you empty Trash in your mail client.

### Why Laya (`laya:multilingual`)

- **Single small model (~678 MB):** runs comfortably on CPU without pulling multi-gigabyte LLMs.
- **No text generation or JSON fragility:** non-autoregressive System 1 classifier returning a typed `choice` and calibrated probabilities directly.
- **Multilingual out of the box:** English instructions classify messages across 100+ languages (including Serbian Latin and Cyrillic) natively.
- **Automatic lifecycle:** starts the Ollaya container on launch, skips `/api/pull` if the model is already cached, and runs `docker compose down` immediately on `Ctrl+C` or `SIGTERM` instead of leaving background containers running.

## Requirements

- Go 1.22+
- Docker with `docker compose` (or `docker-compose`)
- An IMAP account with TLS (port `993` implicit TLS, or port `143` with `STARTTLS`)

## Quick start

```bash
go run ./cmd/mail-sweep
```

The web UI opens at `http://127.0.0.1:8741` and brings up `ghcr.io/ollaya-dev/ollaya:latest` on `127.0.0.1:11435`. The first run pulls `laya:multilingual` into a Docker volume; subsequent starts reuse it.

Flags:
- `-addr` — listen address, restricted to loopback hosts (`127.0.0.1`, `localhost`, `::1`; default `127.0.0.1:8741`)
- `-open=false` — start the server without launching a browser

Stop the app with `Ctrl+C` (or `SIGTERM`) to shut down both the web server and the Ollaya container.

Always run **Preview** first. It scans `INBOX` and shows proposed actions without modifying the mailbox. **Move to Trash** requires explicit confirmation.

## Web interface

- **Status & progress:** live connection indicator, current stage (`Connecting to IMAP`, `Listing INBOX`, `Classifying`, `Moving to Trash`), and explicit error banner if anything fails.
- **Report & filters:** summary counters (`Scanned`, `To Trash` / `Moved`, `Kept`, `Errors / Uncertain`) with filter tabs and per-row reasons (including rule match, protected category, 48h report status, or model probability).
- **Rules & criterion:** manage unconditional subject keywords, exact sender rules, and the classification criterion directly from the browser.

## Configuration

Settings are stored in `~/.config/mail-sweep/config.json` (directory mode `0700`, file mode `0600`). Existing configs at `~/.config/inbox-cleanup/config.json` are read automatically as a fallback. See [config.example.json](config.example.json) for a clean template.

| Field | Description |
| --- | --- |
| `imap.host`, `imap.port`, `imap.username`, `imap.password` | IMAP account credentials. Leaving the password blank in the UI preserves the saved one. |
| `subject_keywords` | Case-insensitive subject substrings sent straight to Trash (overrides protection rules). |
| `senders` | Exact sender addresses sent straight to Trash (overrides protection rules). |
| `criterion` | English filtering instructions passed to Laya Multilingual (classifies messages across languages, including Serbian). |
| `models.subject`, `models.full` | Model names for subject and body passes (default `laya:multilingual`). |
| `models.base_url` | Ollaya API base URL (default `http://127.0.0.1:11435`). |

`MAILSWEEP_COMPOSE` overrides the path to `deploy/docker-compose.yml` when running the binary outside the repository directory.

## Safety & security

- Binds strictly to loopback and rejects non-local `Host` headers.
- Passwords are never rendered into HTML or written to logs.
- **Delete from disk** removes `config.json` completely.
- Uses standard TLS certificate verification with compact curve preferences (`X25519`, `P256`, `P384`) for compatibility with older mail servers and middleboxes.
- Automated body truncation (`1,800` bytes head+tail for the model, with UTF-8-safe retry on `422 STATE_TRUNCATED`) keeps long emails from failing while scanning up to `100 KB` locally for report errors.
- Timeouts, model errors, unreadable responses, and low-confidence `drop` scores always keep the message in `INBOX`.

## Project layout

```text
cmd/mail-sweep        entry point, HTTP server, and graceful container shutdown
internal/config       config.json persistence (0600) and legacy path fallback
internal/decide       rules, protected categories, 48h report logic, and thresholds
internal/imapclient   staged TLS/STARTTLS IMAP client, MIME extraction, and MOVE
internal/ollaya       Ollaya container lifecycle and /v1/systemone client
internal/sweep        INBOX scan pass with progress and status callbacks
internal/web          loopback HTTP handlers and embedded HTML interface
deploy                Docker Compose definition for Ollaya
testdata              synthetic cron fixtures used by unit tests
```

## Development

```bash
go test ./...
```

Tests run against an in-memory IMAP server and local fake HTTP servers. They do not connect to real mailboxes or start Docker.

## License

[MIT](LICENSE)
