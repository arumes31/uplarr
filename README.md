<p align="center">
  <img src="assets/readme/hero.svg" width="100%" alt="Uplarr: browse local files, queue them, and upload to any SFTP server from your browser">
</p>

<p align="center">
  <a href="https://github.com/arumes31/uplarr/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/arumes31/uplarr/ci.yml?branch=main&style=for-the-badge&logo=github-actions&label=CI" alt="CI Status"></a>
  <a href="https://github.com/arumes31/uplarr/releases"><img src="https://img.shields.io/github/v/release/arumes31/uplarr?style=for-the-badge&logo=github&color=blue" alt="Latest Release"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/arumes31/uplarr?style=for-the-badge&logo=go&logoColor=white" alt="Go Version">
  <a href="https://github.com/arumes31/uplarr/pkgs/container/uplarr"><img src="https://img.shields.io/badge/Docker-amd64%20%7C%20arm64-2496ED?style=for-the-badge&logo=docker&logoColor=white" alt="Docker"></a>
  <a href="https://goreportcard.com/report/github.com/arumes31/uplarr"><img src="https://goreportcard.com/badge/github.com/arumes31/uplarr?style=for-the-badge" alt="Go Report Card"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-MIT-green?style=for-the-badge" alt="License"></a>
</p>

<p align="center">
  <a href="#-quick-start">Quick Start</a> ·
  <a href="#️-configuration-environment-variables">Configuration</a> ·
  <a href="#-security-notes">Security</a> ·
  <a href="#-sftp-tuning">SFTP Tuning</a>
</p>

# Uplarr

**Uplarr** is a self-hosted Go web app for moving files from local storage to remote SFTP servers. Pick files in a dual-pane browser, queue them, and watch each transfer live — the queue survives restarts, and your data directory can stay mounted read-only.

<p align="center">
  <img src="assets/readme/interface.png" width="100%" alt="Uplarr web interface: local and remote file panes, transfer queue, SFTP connection form and live log">
</p>

---

## ✨ Key Features

- 📦 **Background Queue**: Persistent task manager that survives container restarts, with full queue management and pause/resume support.
- 📁 **File Management**: Create folders, rename, and delete files on both local and remote filesystems.
- 📂 **WinSCP-Style Browser**: Advanced dual-pane interface for browsing local and remote files with full directory navigation.
- 🔄 **Mass Rename Utility**: Powerful regex-based bulk renaming with real-time preview and sequence formatting (`$idx`).
- 🖱️ **Drag & Drop**: Seamlessly upload files by dragging them from the local pane to the remote directory of your choice.
- 🛠 **Dynamic Configuration**: Configure and test SFTP connections, including host key verification toggles and advanced latency floor tuning.
- 📉 **Compact View Mode**: Toggleable high-density interface for managing large file structures with horizontal layout optimization.
- 📡 **Real-time SSE Logs**: Integrated Server-Sent Events (SSE) provide live terminal-style feedback for all operations.
- 🔐 **Encrypted Storage**: Settings saved in the browser are AES-GCM encrypted with secure master-key management, and SFTP passwords in the server-side queue state are AES-GCM encrypted at rest.
- 🐳 **Multi-arch Images**: `amd64` and `arm64` images on the GitHub Container Registry.

---

## 🚀 Quick Start

### Using Docker (Recommended)

```bash
docker run -d \
  -p 8080:8080 \
  -e LOCAL_DIR=/data \
  -e CONFIG_DIR=/config \
  -v /your/local/data:/data:ro \
  -v uplarr_config:/config \
  --name uplarr \
  ghcr.io/arumes31/uplarr:latest
```

> [!NOTE]
> Without `AUTH_PASSWORD`, a random Web UI password is generated on first start. Read it from the log (`docker logs uplarr`) or with `docker exec uplarr cat /config/.auth_password`.

### Using Docker Compose

For a complete production-ready setup using the GitHub Container Registry image, see the [docker-compose.ghcr.yml](docker-compose.ghcr.yml) example.

Quick setup: `docker compose -f docker-compose.ghcr.yml up -d`

Or create a manual `docker-compose.yml`:

```yaml
services:
  uplarr:
    image: ghcr.io/arumes31/uplarr:main
    ports:
      - "8080:8080"
    environment:
      - LOCAL_DIR=/data
      - CONFIG_DIR=/config
      - AUTH_PASSWORD=your_secure_password
    volumes:
      - uplarr_config:/config
      - /path/to/local/data:/data:ro

volumes:
  uplarr_config:
```

Run with: `docker compose up -d`

### Local Development

1. **Prerequisites**: Go 1.27.4+ installed.
2. **Install & Run**:
   ```bash
   go mod download
   go run ./cmd/uplarr
   ```
3. **Access**: Open [http://localhost:8080](http://localhost:8080).

---

## 📊 How It Works

```mermaid
graph TD
    User([User]) <--> WebGUI[Modern Web GUI - Vanilla JS/CSS]
    WebGUI <--> API[Go HTTP API]
    
    subgraph Backend [Go Backend]
        API <--> Broadcaster[SSE Log Broadcaster]
        API <--> Queue[File Queue Manager]
        Queue --> SFTP[SFTP Client - golang.org/x/crypto/ssh]
        SFTP <--> Limiter[Rate Limiter - golang.org/x/time/rate]
    end
    
    subgraph Storage
        Local[(Local Storage /test_data)]
        Remote[(Remote SFTP Server)]
    end
    
    Queue <--> Local
    SFTP <--> Remote
    Broadcaster -- Push Updates --> User
```

---

## ⚙️ Configuration (Environment Variables)

| Variable | Description | Default |
| :--- | :--- | :--- |
| `LOCAL_DIR` | Directory to monitor for files | `./test_data` |
| `CONFIG_DIR` | Directory for application state (queue) | `./config` |
| `WEB_PORT` | Port for the Web GUI | `8080` |
| `BIND_ADDR` | Interface the Web GUI listens on (the Docker image sets `0.0.0.0`) | `127.0.0.1` |
| `AUTH_PASSWORD` | Password for Web UI authentication. If empty, a random password is generated on first start, logged once and stored in `CONFIG_DIR/.auth_password` | (generated) |
| `ALLOW_NO_AUTH` | Set to `true` to run without any Web UI password (not recommended) | `false` |
| `TRUST_PROXY` | Trust `X-Forwarded-Proto`/`X-Forwarded-For` from a single reverse proxy in front of Uplarr | `false` |
| `SSH_KNOWN_HOSTS` | known_hosts file used to verify SFTP host keys | `CONFIG_DIR/known_hosts` |
| `SSH_TOFU` | Pin the host key of unknown servers on first connect (`false` = only keys already in `SSH_KNOWN_HOSTS` are accepted) | `true` |
| `SSH_KEYS_DIR` | Only directory private keys can be loaded from; the UI's key field takes a file name inside it | `CONFIG_DIR/keys` |
| `UPLARR_SECRET_KEY` | Key used to encrypt queued SFTP passwords at rest. If unset, a random key is generated in `CONFIG_DIR/.secret_key` | (generated) |
| `UPLARR_ALLOW_LINK_LOCAL` | Allow SFTP connections to link-local addresses such as `169.254.169.254` (blocked by default) | `false` |
| `UPLARR_SFTP_MAX_PACKET` | SFTP payload bytes per request (1024–131072) | `32768` |
| `UPLARR_SFTP_MAX_REQUESTS` | Concurrent in-flight requests per file (1–1024) | `128` |

*Connection details (host, credentials, remote path) are managed dynamically via
the Web UI. The two `UPLARR_SFTP_*` variables tune transport throughput — see
[SFTP Tuning](#-sftp-tuning) below.*

---

## 🔒 Security Notes

- **Authentication is on by default.** Without `AUTH_PASSWORD`, Uplarr generates a password on first start; read it from the container log or with `docker exec uplarr cat /config/.auth_password`. Set `ALLOW_NO_AUTH=true` to opt out explicitly.
- **CSRF protection.** State-changing API requests must be `application/json` and same-origin (checked through `Sec-Fetch-Site`/`Origin`), whether or not authentication is enabled.
- **Host key verification.** Untick *Skip Host Key Verification* to verify SFTP servers: the first key seen for a host is pinned in `SSH_KNOWN_HOSTS` (its fingerprint is written to the log) and a changed key is refused. To trust a changed key, remove the host's line from that file. Pre-populate the file and set `SSH_TOFU=false` for strict verification.
- **Private keys** must live in `SSH_KEYS_DIR` (mount them read-only, e.g. `./keys:/config/keys:ro`); enter only the file name in the UI.
- **Reverse proxies.** With `TRUST_PROXY=true`, the login rate limiter uses the rightmost `X-Forwarded-For` entry (the one your proxy appends). Failed logins are also limited globally.

---

## 💾 Storage & Persistence

Uplarr maintains a background queue that survives container and process restarts. Uploads that are running when the app stops go back to *Pending* and resume from the partial `<name>.uplarr-part` file on the server. Uploads are sent in 64 MiB segments, and after each fully acknowledged segment a checkpoint (`<name>.uplarr-part.ok`) records how far the file is complete (the segment is flushed to the server's disk first where the server supports `fsync@openssh.com`, as OpenSSH does; on other servers a server crash can lose data a checkpoint already counted). A resume continues from that checkpoint, so a transfer cut off mid-write never leaves a gap in the finished file; an unreadable checkpoint, or a source that changed, restarts the upload. The checkpoint is written before the partial file, so a `.uplarr-part` file on the server without one (for example a finished file uploaded under that name by an older version) is never overwritten: that upload fails and asks you to move or delete it. Queue changes are saved within about two seconds and always on a clean shutdown; if the process is killed abruptly, changes from those last seconds can be missing.

- **State File**: `.queue_state.json` (SFTP passwords are stored AES-GCM encrypted with the key from `UPLARR_SECRET_KEY` or `.secret_key`)
- **Location**: Stored in your configured `CONFIG_DIR` (defaults to `./config`).
- **Isolation**: Keeping state in a separate directory allows you to mount `LOCAL_DIR` as **read-only** (`:ro`), improving overall security for your media files.
- **Persistence**: The `CONFIG_DIR` mount **must be writable** (`:rw`) for the application to save its queue.
- **Remote file names**: Files are uploaded into the remote directory by file name, without their local subfolders. A batch that would put two files on the same remote name (for example `2025/IMG_0001.jpg` and `2026/IMG_0001.jpg`), or one that clashes with a file still in the queue, is refused. Local files whose names contain `.uplarr-part` cannot be queued, because that name is reserved for partial uploads and their checkpoints. Partial `.tmp` files left by older versions are not resumed; those uploads restart, and the old `.tmp` files can be deleted.

---

## 🔧 SFTP Tuning

Uploads pipeline many requests at once, so a single large file is not limited
to one packet per network round trip. Both knobs below are environment
variables — no rebuild needed — and the values actually in use are written to
the log on every connection.

### `UPLARR_SFTP_MAX_PACKET` (default `32768`)

Payload bytes per request, and the single biggest throughput lever. Against an
in-memory test server, raising this from `32768` to `131072` roughly doubled
single-file throughput.

`32768` is the default because it is the only payload size the SFTP
specification requires every server to accept. Raise it only against a server
you control:

```yaml
environment:
  - UPLARR_SFTP_MAX_PACKET=131072
```

Values above `131072` are rejected, because the packet header shares SFTP's
256 KiB message limit and an oversized packet makes the server drop the
connection mid-transfer.

### `UPLARR_SFTP_MAX_REQUESTS` (default `128`)

Concurrent outstanding requests per file, raised from the library default of 64
to improve throughput on high-bandwidth or high-latency links.

**Compatibility notes for both settings:**
- **OpenSSH sshd**: handles 128 concurrent requests and packets well above 32 KiB.
- **ProFTPD mod_sftp**: some configurations with strict per-connection request limits may reject transfers. If you see disconnects, drop requests to `64` and keep the packet size at `32768`.
- **FileZilla Server**: generally works, but restrictive configurations may need lower values.

If transfers begin failing after a change, revert to `UPLARR_SFTP_MAX_PACKET=32768`
first — an oversized packet is the more likely culprit, and it presents as an
unhelpful mid-transfer disconnect rather than a clear error.

---
## 🧪 Testing

```bash
# Run the full suite
go test ./...

# View a coverage report
go test -coverprofile=coverage.out ./...
go tool cover -html=coverage.out
```

CI runs the suite with the race detector on code changes to `main` and uploads coverage to Codecov.

---

## 🤝 Contributing

Contributions are welcome:

1. Fork the Project.
2. Create a Feature Branch (`git checkout -b feature/AmazingFeature`).
3. Commit Changes (`git commit -m 'Add some AmazingFeature'`).
4. Push to the Branch (`git push origin feature/AmazingFeature`).
5. Open a Pull Request to the `main` branch.

---

## 📄 License

Distributed under the **MIT License**. See `LICENSE` for more information.

---
<p align="center">
  <i>Built with ❤️ using Go and Vanilla JS.</i>
</p>
