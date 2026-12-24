[← Back to the README](../README.md)

<p align="center">
  <img src="../assets/readme/hero.svg?v=2" width="100%" alt="Uplarr: browse local files, queue them, and upload to any SFTP server from your browser">
</p>

<p align="center">
  <a href="https://github.com/arumes31/uplarr/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/arumes31/uplarr/ci.yml?branch=main&style=for-the-badge&logo=github-actions&label=CI" alt="CI Status"></a>
  <a href="https://github.com/arumes31/uplarr/actions/workflows/security.yml"><img src="https://img.shields.io/github/actions/workflow/status/arumes31/uplarr/security.yml?branch=main&style=for-the-badge&logo=github-actions&label=Security" alt="Security Scan Status"></a>
  <a href="https://github.com/arumes31/uplarr/releases"><img src="https://img.shields.io/github/v/release/arumes31/uplarr?style=for-the-badge&logo=github&color=blue" alt="Latest Release"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/arumes31/uplarr?style=for-the-badge&logo=go&logoColor=white" alt="Go Version">
  <a href="https://github.com/arumes31/uplarr/pkgs/container/uplarr"><img src="https://img.shields.io/badge/Docker-amd64%20%7C%20arm64-2496ED?style=for-the-badge&logo=docker&logoColor=white" alt="Docker"></a>
  <a href="https://goreportcard.com/report/github.com/arumes31/uplarr"><img src="https://goreportcard.com/badge/github.com/arumes31/uplarr?style=for-the-badge" alt="Go Report Card"></a>
  <a href="../LICENSE"><img src="https://img.shields.io/badge/License-MIT-green?style=for-the-badge" alt="License"></a>
</p>

<p align="center">
  <a href="#getting-started">Getting Started</a> ·
  <a href="#configuration">Configuration</a> ·
  <a href="#security">Security</a> ·
  <a href="#project-architecture">Architecture</a> ·
  <a href="#sftp-tuning">SFTP Tuning</a> ·
  <a href="#contributing">Contributing</a>
</p>

<a id="ref-uplarr"></a>
# Uplarr

**Uplarr** is a self-hosted Go web app for moving files from local storage to remote SFTP servers. Pick files in a dual-pane browser, queue them, and watch each transfer live. The queue survives restarts, interrupted uploads resume from a checkpoint, and your data directory can stay mounted read-only.

<p align="center">
  <img src="../assets/readme/interface.png" width="100%" alt="Uplarr web interface: local and remote file panes, transfer queue, SFTP connection form and live log">
</p>

<a id="ref-technology-stack"></a>
## Technology Stack

| Layer | Technology |
| :--- | :--- |
| Language | Go 1.27.5 (standard library `net/http`, `os.Root`, `embed`) |
| SFTP / SSH | [`github.com/pkg/sftp`](https://github.com/pkg/sftp) v1.13.13, [`golang.org/x/crypto/ssh`](https://pkg.go.dev/golang.org/x/crypto/ssh) v0.59.0 |
| Rate limiting | [`golang.org/x/time/rate`](https://pkg.go.dev/golang.org/x/time/rate) v0.16.0 |
| Frontend | Vanilla JavaScript, HTML and CSS, embedded in the binary; installable as a PWA. No framework, no CDN |
| Storage | No database. Queue state is one JSON file in `CONFIG_DIR` |
| Packaging | Single static binary (GoReleaser: Linux, Windows, macOS on amd64/arm64) and an Alpine 3.24 image that runs as a non-root user |
| CI | GitHub Actions: golangci-lint v2.14.0, `go test -race`, gosec, govulncheck, Trivy, CodeQL, Gitleaks, dependency review |

<a id="ref-project-architecture"></a>
## Project Architecture

One Go process serves the embedded web UI and a JSON API, runs the upload queue, and holds the SFTP connections. The browser never talks to the SFTP server.

```mermaid
graph TD
    User([Browser]) <--> MW[Security middleware<br/>headers, same-origin check, JSON-only, body limits]
    MW <--> API[HTTP API - internal/api]

    subgraph Backend [Go process]
        API <--> Logs[SSE log broadcaster - internal/logger]
        API <--> Queue[Queue manager - internal/queue]
        API <--> Pool[Remote browse pool]
        Queue --> SFTP[SFTP client - internal/sftpclient]
        Pool --> SFTP
        SFTP <--> Limiter[Adaptive rate limiter]
    end

    subgraph Storage
        Local[(LOCAL_DIR)]
        State[(CONFIG_DIR<br/>queue state, keys, known_hosts)]
        Remote[(Remote SFTP server)]
    end

    API <--> Local
    Queue <--> Local
    Queue <--> State
    SFTP <--> Remote
    Logs -- live log --> User
```

- **`internal/api`** registers every route on one mux behind `secureHandler`. Local file access goes through `os.Root`, so neither `..` nor a symlink can leave `LOCAL_DIR`.
- **`internal/queue`** owns the task list, persists it (SFTP passwords AES-GCM encrypted), and runs up to 10 transfers at once.
- **`internal/sftpclient`** connects, verifies host keys, uploads in checkpointed segments, verifies the result, and throttles on latency.
- **`internal/logger`** writes timestamp-prefixed JSON log lines to stderr and streams the JSON to the UI over Server-Sent Events.

<a id="ref-getting-started"></a>
## Getting Started

<a id="ref-docker-recommended"></a>
### Docker (recommended)

```bash
docker run -d \
  -p 8080:8080 \
  -e LOCAL_DIR=/data \
  -e CONFIG_DIR=/config \
  -v /your/local/data:/data:ro \
  -v uplarr_config:/config \
  --name uplarr \
  ghcr.io/arumes31/uplarr:main
```

> [!NOTE]
> Without `AUTH_PASSWORD`, a random Web UI password is generated on first start. It is not logged. Authorized host or container operators can read the protected Linux container file with `docker exec uplarr cat /config/.auth_password`. On native Windows, restrict the configuration directory's ACL to authorized operators. If an earlier first-start log was shared, replace that credential with a newly provisioned `AUTH_PASSWORD`.

<a id="ref-docker-compose"></a>
### Docker Compose

[docker-compose.ghcr.yml](../docker-compose.ghcr.yml) runs the published image with a read-only root filesystem and all capabilities dropped. Before starting it, replace `/path/to/your/media` with the host directory that contains your files.

```bash
docker compose -f docker-compose.ghcr.yml up -d
```

[docker-compose.yml](../docker-compose.yml) builds the image from source with the same hardening. Replace `/path/to/your/local/files` in that file before starting it.

<a id="ref-from-source"></a>
### From source

Prerequisite: Go 1.27.5 or newer.

```bash
go mod download
go run ./cmd/uplarr
```

Open [http://localhost:8080](http://localhost:8080). Run from source, the app listens on `127.0.0.1` only and browses `./test_data`.

<a id="ref-configuration"></a>
### Configuration

| Variable | Description | Default |
| :--- | :--- | :--- |
| `LOCAL_DIR` | Directory whose files can be browsed and uploaded | `./test_data` |
| `CONFIG_DIR` | Directory for application state (queue) | `./config` |
| `WEB_PORT` | Port for the Web GUI | `8080` |
| `BIND_ADDR` | Interface the Web GUI listens on (the Docker image sets `0.0.0.0`) | `127.0.0.1` |
| `AUTH_PASSWORD` | Password for Web UI authentication. If empty, a random password is generated on first start and stored only in `CONFIG_DIR/.auth_password` (`0600` on Unix-like systems; directory ACL on Windows) | (generated) |
| `ALLOW_NO_AUTH` | Set to `true` to run without any Web UI password (not recommended) | `false` |
| `TRUST_PROXY` | Trust `X-Forwarded-Proto`/`X-Forwarded-For` from a single reverse proxy in front of Uplarr | `false` |
| `SSH_KNOWN_HOSTS` | known_hosts file used to verify SFTP host keys | `CONFIG_DIR/known_hosts` |
| `SSH_TOFU` | Pin the host key of unknown servers on first connect (`false` = only keys already in `SSH_KNOWN_HOSTS` are accepted) | `true` |
| `SSH_KEYS_DIR` | Only directory private keys can be loaded from; the UI's key field takes a file name inside it | `CONFIG_DIR/keys` |
| `UPLARR_SECRET_KEY` | Key used to encrypt queued SFTP passwords at rest. If unset, a random key is generated in `CONFIG_DIR/.secret_key` | (generated) |
| `UPLARR_ALLOW_LINK_LOCAL` | Allow SFTP connections to link-local addresses such as `169.254.169.254` (blocked by default) | `false` |
| `UPLARR_SFTP_MAX_PACKET` | SFTP payload bytes per request (1024–131072) | `32768` |
| `UPLARR_SFTP_MAX_REQUESTS` | Concurrent in-flight requests per file (1–1024) | `128` |

Connection details (host, credentials, remote path) are entered in the Web UI. The two `UPLARR_SFTP_*` variables tune transport throughput; see [SFTP Tuning](#sftp-tuning).

<a id="ref-project-structure"></a>
## Project Structure

```text
cmd/uplarr/          entry point: environment config, password bootstrap, HTTP server
internal/api/        routes, sessions, login limiter, security middleware, remote browse pool
internal/queue/      persistent upload queue and credential encryption
internal/sftpclient/ SSH/SFTP connection, host key checks, resumable upload, rate limiter
internal/logger/     JSON logging and the SSE broadcast
internal/models/     request, task and config types
ui/static/           web UI (HTML, CSS, JS, fonts, service worker), embedded with go:embed
assets/readme/       README images
.github/workflows/   CI, security scans, Docker and release pipelines
```

<a id="ref-key-features"></a>
## Key Features

- **Dual-pane browser**: navigate local and remote directories side by side, then drag files across to queue them.
- **Persistent queue**: pause, resume, retry and remove tasks; the queue survives container restarts.
- **Resumable, verified uploads**: transfers continue from a checkpoint after an interruption and are verified before the partial file is renamed into place.
- **File management**: create folders, rename and delete on both sides. Local changes require a writable `/data` mount. Both Compose examples mount it read-only; keep that default unless local writes are needed.
- **Mass rename**: regex-based bulk rename with a live preview and sequence numbers (`$idx`).
- **Adaptive throttling**: a speed cap that backs off when latency to the server rises, adjustable while transfers run.
- **Live log**: every operation is streamed to the UI over Server-Sent Events.
- **Encrypted settings**: the SFTP password is AES-GCM encrypted both in the browser's storage and in the server-side queue state.
- **Multi-arch images**: `amd64` and `arm64` on the GitHub Container Registry.

<a id="ref-security"></a>
## Security

Uplarr is a single-user admin tool: whoever holds the Web UI password can read and delete everything in `LOCAL_DIR` and connect to SFTP servers from the host's network. Put it behind HTTPS (a reverse proxy with `TRUST_PROXY=true`) for anything other than `localhost`: the login page needs a secure context (HTTPS or `localhost`) to derive the key that encrypts saved settings, and refuses to log in over plain HTTP from another address.

Before enabling `TRUST_PROXY`, make sure only your reverse proxy can reach Uplarr’s backend port. For a proxy on the same host, bind the published port to loopback (`-p 127.0.0.1:8080:8080` or `"127.0.0.1:8080:8080"` in Compose). For a proxy on another host, restrict the backend port to that proxy with a firewall or private network. The examples above publish on all host interfaces unless you change the binding.

- **Authentication is on by default.** Without `AUTH_PASSWORD`, Uplarr generates a password on first start. Set `ALLOW_NO_AUTH=true` to opt out explicitly. Sessions are random 256-bit tokens in an `HttpOnly`, `SameSite=Lax` cookie (also `Secure` over HTTPS) that expire after seven days and are dropped on logout or restart.
- **Login rate limiting.** Five attempts per address, then a 15-minute block; attempts are counted before the password is checked, so parallel requests cannot exceed the budget. Failed logins are also limited globally (100 per 15 minutes). With `TRUST_PROXY=true` the limiter uses the rightmost `X-Forwarded-For` entry, the one your proxy appends.
- **CSRF protection.** State-changing API endpoints accept only `POST` with `application/json` from the same origin (checked through `Sec-Fetch-Site`/`Origin`), whether or not authentication is enabled.
- **Browser hardening.** Every response carries a Content-Security-Policy (scripts from the app's own origin only, no framing), `X-Content-Type-Options`, `X-Frame-Options`, `Referrer-Policy`, `Cross-Origin-Opener-Policy`, `Cross-Origin-Resource-Policy` and `Permissions-Policy`. `Strict-Transport-Security` is added on HTTPS requests, and API responses are sent with `Cache-Control: no-store`.
- **Path containment.** Local file operations run inside `LOCAL_DIR` through `os.Root`; private keys are read only from `SSH_KEYS_DIR`.
- **Host key verification.** Untick *Skip Host Key Verification* to verify SFTP servers: the first key seen for a host is pinned in `SSH_KNOWN_HOSTS` (its fingerprint is written to the log) and a changed key is refused. To trust a changed key, remove the host's line from that file. Pre-populate the file and set `SSH_TOFU=false` for strict verification.
- **Private keys** must live in `SSH_KEYS_DIR` (mount them read-only, e.g. `./keys:/config/keys:ro`); enter only the file name in the UI.
- **Outbound connections.** SFTP connections to link-local addresses, which include cloud metadata endpoints, are refused unless `UPLARR_ALLOW_LINK_LOCAL=true`. Connection errors returned to the browser are generic; details go to the server log only.
- **Secrets at rest.** Queued SFTP passwords are AES-256-GCM encrypted with `UPLARR_SECRET_KEY` or a generated key file. Keep `CONFIG_DIR` private: it holds that key, the generated Web UI password and the pinned host keys.

Known limits: the CSP still allows inline styles, authenticated API calls are not rate limited, and Uplarr does not terminate TLS itself. Report vulnerabilities as described in [SECURITY.md](../SECURITY.md).

<a id="ref-storage-persistence"></a>
## Storage & Persistence

Uplarr maintains a background queue that survives container and process restarts. Uploads that are running when the app stops go back to *Pending* and resume from the partial `<name>.uplarr-part` file on the server. Uploads are sent in 64 MiB segments, and after each fully acknowledged segment a checkpoint (`<name>.uplarr-part.ok`) records how far the file is complete (the segment is flushed to the server's disk first where the server supports `fsync@openssh.com`, as OpenSSH does; on other servers a server crash can lose data a checkpoint already counted). A resume continues from that checkpoint, so a transfer cut off mid-write never leaves a gap in the finished file; an unreadable checkpoint, or a source that changed, restarts the upload. The checkpoint is written before the partial file, so a `.uplarr-part` file on the server without one (for example a finished file uploaded under that name by an older version) is never overwritten: that upload fails and asks you to move or delete it. Queue changes are saved within about two seconds and always on a clean shutdown; if the process is killed abruptly, changes from those last seconds can be missing.

- **State File**: `.queue_state.json` (SFTP passwords are stored AES-GCM encrypted with the key from `UPLARR_SECRET_KEY` or `.secret_key`)
- **Location**: Stored in your configured `CONFIG_DIR` (defaults to `./config`).
- **Isolation**: Keeping state in a separate directory allows you to mount `LOCAL_DIR` as **read-only** (`:ro`), improving overall security for your media files.
- **Persistence**: The `CONFIG_DIR` mount **must be writable** (`:rw`) for the application to save its queue.
- **Remote file names**: Files are uploaded into the remote directory by file name, without their local subfolders. A batch that would put two files on the same remote name (for example `2025/IMG_0001.jpg` and `2026/IMG_0001.jpg`), or one that clashes with a file still in the queue, is refused. Local files whose names contain `.uplarr-part` cannot be queued, because that name is reserved for partial uploads and their checkpoints. Partial `.tmp` files left by older versions are not resumed; those uploads restart, and the old `.tmp` files can be deleted.

<a id="ref-sftp-tuning"></a>
## SFTP Tuning

Uploads pipeline many requests at once, so a single large file is not limited
to one packet per network round trip. Both knobs below are environment
variables — no rebuild needed — and the values actually in use are written to
the log on every connection.

<a id="ref-uplarrsftpmaxpacket-default-32768"></a>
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

<a id="ref-uplarrsftpmaxrequests-default-128"></a>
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

<a id="ref-development-workflow"></a>
## Development Workflow

- **Branching**: `main` is the release branch and the base of every pull request. Work on a topic branch; do not push to `main` directly.
- **Checks on a pull request**: lint, race-enabled tests, a build on Linux, Windows and macOS, gosec, govulncheck, a Trivy scan of the built image, CodeQL, Gitleaks and dependency review.
- **Releases**: the Docker workflow builds and publishes multi-arch `ghcr.io/arumes31/uplarr:main` and commit-SHA tags on pushes to `main`, independently of the CI workflow. The automatic patch tag (`vX.Y.Z`) requires successful lint, test and build jobs. GoReleaser binaries and version-tagged images are built when a maintainer pushes a matching version tag; the automatic tags do not trigger them.
- **Dependencies**: Dependabot opens weekly grouped updates for Go modules, GitHub Actions and Docker base images. Actions and base images are pinned by digest.

<a id="ref-coding-standards"></a>
## Coding Standards

- Format with `gofmt` and keep `golangci-lint run ./...` clean (v2.14.0, default linters).
- Standard library first: there are three direct dependencies. Add one only when the alternative is a substantial amount of code.
- Every local path from a request is normalised with `queue.LocalRel` and opened through `os.Root`. Do not build paths into `LOCAL_DIR` with `filepath.Join` and open them directly.
- New API routes go on the mux inside `SetupApp`, wrapped in `withAuth`, and in `post` when they change state.
- Never return raw SFTP or file system errors to the client; log them and return a generic message (see `sftpclient.PublicConnectError`).
- A `#nosec` annotation names the rule and gives the reason on the same line.
- Comments explain why, not what.
- Frontend: no external scripts, fonts or CDNs. Render untrusted text with `textContent` or `escapeHTML`, and keep the page working under the CSP.

<a id="ref-testing"></a>
## Testing

```bash
# Run the full suite
go test ./...

# With the race detector, as CI does
go test -race ./...

# View a coverage report
go test -coverprofile=coverage.out ./...
go tool cover -html=coverage.out
```

Tests live next to the code they cover and use only the standard `testing` package. SFTP behaviour is tested against an in-process SSH/SFTP server, so no network or external service is needed. Security behaviour (path containment, CSRF checks, headers, login limiting, host key handling) has its own tests in `internal/api/security_test.go` and `internal/sftpclient/security_test.go`; add to them when you change that code. CI uploads coverage to Codecov.

<a id="ref-contributing"></a>
## Contributing

Contributions are welcome:

1. Fork the project and create a branch (`git checkout -b fix/short-description`).
2. Make the change with a test that fails without it.
3. Run `golangci-lint run ./...` and `go test -race ./...`.
4. Open a pull request against `main` and fill in the [pull request template](../.github/PULL_REQUEST_TEMPLATE.md).

Good examples to follow: `internal/api/middleware.go` for a small, commented middleware; `internal/api/security_test.go` for the HTTP test style; `internal/sftpclient/security.go` for error handling that keeps details out of client responses.

Use the [issue templates](../.github/ISSUE_TEMPLATE) for bugs and feature requests, and [SECURITY.md](../SECURITY.md) for vulnerabilities.

<a id="ref-license"></a>
## License

Distributed under the **MIT License**. See [LICENSE](../LICENSE).

---
<p align="center">
  <i>Built with Go and vanilla JS.</i>
</p>
