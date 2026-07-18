# APITrust Container Release Brief

Date: 2026-07-18
Status: approved

## Goal

Publish APITrust source to `https://github.com/Solathis/APITrust.git`, provide complete usage documentation, and publish multi-platform container images through GitHub Actions.

## Requirements

- Build a minimal non-root Linux container for `linux/amd64` and `linux/arm64`.
- Keep configuration outside the image and mount it read-only at `/etc/apitrust/config.yaml`.
- Persist mutable lock state through a separate mount at `/var/lib/apitrust`.
- Publish `ghcr.io/solathis/apitrust` from `master` and semantic version tags using GitHub's built-in token.
- Run Go tests before image publication.
- Document native, Docker, Compose, JSON and multipart usage, redirect behavior, concurrency, security, configuration, and lifecycle operations.

## Boundaries

- The container does not add configuration interpolation, secret management, TLS, hot reload, or multi-instance state sharing.
- A mounted configuration remains the static policy source and the mounted state directory remains the mutable runtime source.
- One writable state directory must have only one APITrust process owner.
- Real credentials are never baked into an image or committed.

## Acceptance

- `go test ./...` and `go test -race ./...` pass.
- The Docker image builds locally where Docker is available.
- A container starts from a read-only mounted config and writable mounted state directory, and `/healthz` returns `200 ok`.
- GitHub Actions validates tests and publishes a multi-platform manifest to GHCR on configured events.
- The feature branch is committed, fast-forwarded into `master`, and pushed to the configured GitHub remote.
