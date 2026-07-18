# ADR-0004: Container Distribution Boundary

- Status: Accepted
- Date: 2026-07-18

## Context

APITrust needs reproducible multi-platform distribution without embedding secret-bearing policy or mutable lock state in an image. Its existing single-process state ownership must remain explicit in container deployments.

## Decision

- GitHub Actions is the sole automated image publisher and publishes `linux/amd64` and `linux/arm64` images to `ghcr.io/solathis/apitrust`.
- The runtime image uses a non-root UID/GID `10001`, a read-only root filesystem in the deployment examples, and no Linux capabilities.
- Static configuration is mounted read-only at `/etc/apitrust/config.yaml`.
- Mutable state is mounted separately at `/var/lib/apitrust`; one mounted state directory has exactly one APITrust process owner.
- Native binary execution remains supported and has the same application contract.

## Alternatives Considered

- Bake configuration into the image: rejected because it couples credentials and deployment policy to immutable distribution artifacts.
- Publish to Docker Hub: viable, but rejected because GHCR integrates with repository identity and `GITHUB_TOKEN` without another registry secret.
- Run as root: rejected because APITrust does not require privileged runtime operations.

## Consequences

- Linux bind-mounted state directories must grant UID `10001` write access.
- Multi-instance deployment still requires replacing the JSON state owner; container orchestration does not make a shared JSON directory safe.
- Package visibility and Actions package permissions remain GitHub repository administration concerns.

## Baseline Sync

`docs/aegis/specs/2026-07-18-container-release-brief.md` and `README.md` describe the current distribution and mount contract. ADR-0001 remains authoritative for single-instance state ownership.
