# wpp-headless

Persistent headless WhatsApp daemon and CLI written in Go (`go.mau.fi/whatsmeow` + pure-Go SQLite via `modernc.org/sqlite`), compiled into a single static binary with zero CGO dependencies.

## Highlights
- **Single Static Binary:** Runs both `wpp daemon` (systemd user service) and all CLI commands (`wpp status`, `wpp chats`, `wpp ler`, `wpp enviar`, `wpp baixar`, etc.) with `--json` output for automation and AI agents.
- **Localhost-Only Authenticated API:** Binds exclusively to `127.0.0.1:18789` with constant-time Bearer token authentication (`api.token`, mode `0600`).
- **Safety Guards Built In:**
  - Ambiguous contact/group names are rejected with HTTP `409 Conflict` listing exact JID candidates.
  - Destructive operations (`logout`, leaving groups, blocking) require `--confirmar`.
  - Automatic normalization of Brazilian `+55` / 9th-digit numbers (`IsOnWhatsApp`) and unified `@lid` ↔ `@s.whatsapp.net` thread lookup.
- **Private Local Media Cache:** Decrypts incoming/outgoing images, videos, voice notes, stickers, and documents locally with optional `ffmpeg` conversion (`--formato mp3|wav`) and automatic TTL/size pruning.

## Build & Test
Requires **Go 1.24+**.

```bash
go test ./...
go build -o ~/.local/bin/wpp ./cmd/wpp
```

## Quick Start
```bash
# Start daemon locally (or install deploy/wpp-headless.service)
wpp daemon

# Pair via QR code or phone pairing code
wpp qr --png /tmp/qr.png --aguardar
wpp parear-codigo 5511999998888

# Inspect chats & messages
wpp status --json
wpp chats 20 --json
wpp ler "<contact-or-jid>" --limite 30 --json
```

## Configuration (Environment Variables)
- `WPP_DATA_DIR` — Data directory for `whatsmeow.db`, `mensagens.db`, `api.token`, and `.cache/midia` (default: `~/.config/wpp-headless`)
- `WPP_LISTEN_ADDR` — Daemon bind address (default: `127.0.0.1:18789`)

## License
MPL-2.0 — see [LICENSE](./LICENSE). Built on top of [`go.mau.fi/whatsmeow`](https://github.com/tulir/whatsmeow).
