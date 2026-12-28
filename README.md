# mail-sweep

Local IMAP inbox cleaner with a web UI. It connects over TLS, filters out spam, newsletters, and disposable automated reports using a local System 1 decision model (`laya:multilingual` via [Ollaya](https://github.com/ollaya-dev/ollaya)), and moves selected messages to Trash.

Everything runs on localhost. No mail leaves your machine to a third-party classifier, and the Ollaya container is stopped (`docker compose down`) as soon as you exit the app.

## Requirements

- Go 1.22+
- Docker with `docker compose` (or `docker-compose`)
- An IMAP account with TLS (port 993, or 143 with STARTTLS)

## Quick start

```bash
go run ./cmd/mail-sweep
```

This starts the UI at `http://127.0.0.1:8741` and brings up `ghcr.io/ollaya-dev/ollaya:latest` on `127.0.0.1:11435`. On the first run, `laya:multilingual` (~678 MB) is pulled into a Docker volume; later runs skip the pull if it is already present.

Flags:
- `-addr` — listen address (loopback only, default `127.0.0.1:8741`)
- `-open=false` — do not open the browser automatically

Stop with `Ctrl+C` (or `SIGTERM`) to shut down both the web server and the Ollaya container.

Always run **Preview** first to inspect what will be moved before running **Move to Trash**.

## How classification works

1. **Explicit rules** — If the subject matches a configured keyword or the sender matches exactly, the message goes straight to Trash without consulting the model.
2. **Protected mail (EN + SR)** — Invoices/billing, bank statements, orders/purchases, activations, verification/OTP codes, licenses, and client/account configuration settings are kept automatically (unless overridden by an explicit rule in step 1).
3. **Automated reports (48h rule)** — Reports from cron, anacron, logwatch, Wordfence, backup, certbot, Let's Encrypt, fail2ban, rkhunter, unattended upgrades, mailer-daemon, and similar tools are handled deterministically:
   - Older than 48h: moved to Trash without reading the body.
   - Newer than 48h: body is scanned for errors/warnings/failures (English and Serbian). Clean reports go to Trash; empty reports or reports with errors stay in the inbox.
4. **Laya Multilingual (`POST /v1/systemone`)** — Everything else is classified with bilingual English/Serbian criteria:
   - First pass checks sender, subject, and date (`drop`, `keep`, or `read`). A `drop` below 65% probability escalates to the body pass.
   - Second pass checks a head+tail snippet of the body (automatically trimmed on `422 STATE_TRUNCATED`). A `drop` requires at least 60% probability.
   - On model errors, timeouts, or low confidence, the message stays in the inbox.

"Delete" always means IMAP `MOVE` to the `\Trash` mailbox (or a matching Trash folder). The app never sends `EXPUNGE`.

## Configuration

Settings are saved in `~/.config/mail-sweep/config.json` (`0600` file, `0700` directory). Existing configs at `~/.config/inbox-cleanup/config.json` are still picked up automatically. See [config.example.json](config.example.json) for the schema.

| Field | Description |
| --- | --- |
| `imap.host`, `imap.port`, `imap.username`, `imap.password` | IMAP account credentials. Leave password blank in the UI to keep the saved one. |
| `subject_keywords` | Case-insensitive subject substrings sent straight to Trash. |
| `senders` | Exact sender addresses sent straight to Trash. |
| `criterion` | Bilingual EN/SR filtering instructions sent to the model. |
| `models.subject`, `models.full` | Model name (default `laya:multilingual`). |
| `models.base_url` | Ollaya base URL (default `http://127.0.0.1:11435`). |

`MAILSWEEP_COMPOSE` overrides the path to `deploy/docker-compose.yml`.

## Security

- Binds only to loopback and rejects non-local `Host` headers.
- Credentials stay out of HTML output and logs.
- **Delete from disk** removes `config.json` completely.
- Failed, unreadable, or uncertain classifications never move mail.

## Tests

```bash
go test ./...
```

Tests run against an in-memory IMAP server and local fake HTTP endpoints — they do not touch real mailboxes or start Docker.

## License

[MIT](LICENSE)
