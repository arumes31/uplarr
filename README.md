<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset=".github/assets/banner-dark.svg">
  <img src=".github/assets/banner-light.svg" width="100%" alt="Uplarr — Browse, queue and resume SFTP uploads">
</picture>

**Browse, queue, and resume SFTP uploads from your browser.**

<a href="#quick-start">Quick start</a> · <a href="guide/README.md">Reference</a> · <a href="https://github.com/arumes31/uplarr/issues">Support</a>

</div>

[![CI][badge-ci]][ci-link] [![GHCR][badge-pkg]][pkg-link] [![GitHub stars][badge-stars]][stars-link] [![Issues][badge-issues]][issues-link] [![MIT license][badge-license]][license-link]

<picture>
  <source media="(prefers-reduced-motion: reduce)" srcset=".github/assets/interface.png">
  <source media="(prefers-color-scheme: dark)" srcset=".github/assets/walkthrough-dark.webp">
  <img src=".github/assets/walkthrough-light.webp" width="100%" alt="Annotated product screenshot showing local files, remote files, the queue, connection settings and logs">
</picture>

<details>
<summary>Contents</summary>

- [Features](#features)
- [How it works](#how-it-works)
- [Quick start](#quick-start)
- [Installation](#installation)
- [Configuration](#configuration)
- [Documentation](#documentation)
- [Contributing and support](#contributing-and-support)
- [License](#license)

</details>

## Features

<picture>
  <source media="(prefers-color-scheme: dark)" srcset=".github/assets/features-dark.svg">
  <img src=".github/assets/features-light.svg" width="100%" alt="Uplarr feature overview: Two file panes, Persistent queue, Resumable uploads, Read-only source, Web UI password, SFTP tuning">
</picture>

- Browse local and remote files side by side and queue transfers.
- Persist the queue across restarts and resume interrupted uploads.
- Mount the source data read-only; save configuration, SSH trust and queue state separately.

## How it works

<picture>
  <source media="(prefers-color-scheme: dark)" srcset=".github/assets/how-it-works-dark.svg">
  <img src=".github/assets/how-it-works-light.svg" width="100%" alt="Uplarr illustrated workflow: Pick local files, Queue transfers, Upload to SFTP">
</picture>

Pick files from the local data root, select a remote SFTP destination, and queue the transfer. Uplarr verifies the remote host key and reports progress in the web UI.

## Quick start

```sh
git clone https://github.com/arumes31/uplarr.git && cd uplarr
```

In [docker-compose.ghcr.yml](docker-compose.ghcr.yml), replace `/path/to/your/media` with the actual local directory. Then run:

```sh
docker compose -f docker-compose.ghcr.yml up -d
docker compose -f docker-compose.ghcr.yml logs uplarr
```

Open [localhost:8080](http://localhost:8080). If you did not set `AUTH_PASSWORD`, read the generated password from `/config/.auth_password` (`docker exec uplarr cat /config/.auth_password`); it is not logged. Review the [security notes](guide/README.md#ref-security) before exposing the service.

## Installation

<details open>
<summary>Docker (GHCR)</summary>

The Compose example drops container capabilities and uses a read-only root filesystem. The `uplarr_config` volume must survive replacement: it holds the queue and settings. The verified public image has **linux/amd64 and linux/arm64** variants.

| Reference | Use |
| --- | --- |
| `ghcr.io/arumes31/uplarr:main` | Rolling main-branch image, used by the Compose example. |
| `ghcr.io/arumes31/uplarr:sha-4e66ea4f075f35e6d910c94bea5a2cea49dde243` | Verified full commit pin. |
| `ghcr.io/arumes31/uplarr@sha256:622674504423ceb15c03f42655fb10cb42ee268dc52b18df50dfe96ac74d72ed` | Manifest digest for that commit, useful for an exact rollback. |

Set `UPLARR_IMAGE` (for example in a local `.env`) to pin the digest. After backing up the config volume, run `docker compose -f docker-compose.ghcr.yml pull` followed by `docker compose -f docker-compose.ghcr.yml up -d` to apply the selected version. Pin deployment and rollback images before scheduling an update.

</details>

<details>
<summary>Docker run: alternative</summary>

Use a host path that already exists. This example only publishes the UI on host loopback:

```sh
docker run -d --name uplarr --restart unless-stopped -p 127.0.0.1:8080:8080 -e LOCAL_DIR=/data -e CONFIG_DIR=/config -v /your/local/data:/data:ro -v uplarr_config:/config ghcr.io/arumes31/uplarr:main
```

For the full hardened options prefer the checked-in Compose file.

</details>

<details>
<summary>Build or run from source</summary>

Use [docker-compose.yml](docker-compose.yml) for the local container build, or follow [the native Go steps](guide/README.md#ref-from-source).

</details>

## Configuration

| Variable | Default | Required | Description |
| --- | --- | --- | --- |
| `LOCAL_DIR` | `/data` in the Compose example | Yes | Root of the files to browse. |
| `CONFIG_DIR` | `/config` in the Compose example | Yes | Persistent settings and queue. |
| `AUTH_PASSWORD` | Generated if unset | No | Web UI password; keep it private. |
| `SSH_KNOWN_HOSTS` | `CONFIG_DIR/known_hosts` | No | SSH host keys used to validate the destination. |
| `SSH_TOFU` | `true` | No | Set false to require preconfigured host keys. |
| `UPLARR_IMAGE` | `ghcr.io/arumes31/uplarr:main` | No | Override the Compose image tag or digest. |


### Troubleshooting

First check that the host data directory exists and is readable inside the container. If SFTP host-key verification fails, verify the fingerprint through an independent trusted channel before changing the stored key. Do not turn off verification to complete a transfer.

## Documentation

- [Configuration reference](guide/README.md#ref-configuration) and [SFTP tuning](guide/README.md#ref-sftp-tuning)
- [Storage and persistence](guide/README.md#ref-storage-persistence)
- [Security settings](guide/README.md#ref-security) and [tests](guide/README.md#ref-testing)

## Contributing and support

Open an [issue](https://github.com/arumes31/uplarr/issues) with the app version, platform, and reproducible steps. Remove credentials, tokens, private hosts, and personal data from logs. Report vulnerabilities through [SECURITY.md](SECURITY.md), not a public issue.

For implementation changes, use the test and development instructions in the [reference](guide/README.md).

## Star history

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=arumes31/uplarr&amp;type=Date&amp;theme=dark">
  <img src="https://api.star-history.com/svg?repos=arumes31/uplarr&amp;type=Date" alt="Star history for Uplarr">
</picture>

## License

[MIT](LICENSE).

[badge-ci]: https://img.shields.io/github/actions/workflow/status/arumes31/uplarr/ci.yml?branch=main&style=flat-square&labelColor=black&logo=githubactions
[ci-link]: https://github.com/arumes31/uplarr/actions/workflows/ci.yml
[badge-pkg]: https://img.shields.io/badge/GHCR-uplarr-2486ed?style=flat-square&labelColor=black&logo=docker
[pkg-link]: https://github.com/arumes31/uplarr/pkgs/container/uplarr
[badge-stars]: https://img.shields.io/github/stars/arumes31/uplarr?style=flat-square&labelColor=black&logo=github
[stars-link]: https://github.com/arumes31/uplarr/stargazers
[badge-issues]: https://img.shields.io/github/issues/arumes31/uplarr?style=flat-square&labelColor=black&logo=github
[issues-link]: https://github.com/arumes31/uplarr/issues
[badge-license]: https://img.shields.io/github/license/arumes31/uplarr?style=flat-square&labelColor=black
[license-link]: LICENSE
