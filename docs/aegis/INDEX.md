# Aegis Index

## Specifications

- [APITrust Proxy Design](specs/2026-07-17-apitrust-proxy-design.md) - Approved design specification
- [APITrust Container Release Brief](specs/2026-07-18-container-release-brief.md) - Approved documentation and GHCR release contract

## Plans

- [APITrust Proxy Implementation Plan](plans/2026-07-17-apitrust-proxy-implementation.md) - Implementation and verification plan
- [Plaintext Account Secret Implementation Plan](plans/2026-07-18-plaintext-account-secret.md) - Breaking account-secret configuration change
- [Transparent Response Rewriting Implementation Plan](plans/2026-07-18-transparent-response-rewriting.md) - Same-upstream redirect and cookie adaptation
- [APITrust Container Release Implementation Plan](plans/2026-07-18-container-release.md) - Docker, GitHub Actions, integration, and publishing

## Architecture Decision Records

- [ADR-0001: Single-Instance Trust and State Boundaries](adr/ADR-0001-single-instance-trust-and-state-boundaries.md) - Accepted state ownership, lock, forwarding-trust, and deployment boundaries
- [ADR-0002: Plaintext Account Secrets In Static Configuration](adr/ADR-0002-plaintext-account-secrets.md) - Accepted single-source plaintext account-secret contract
- [ADR-0003: Transparent Same-Upstream Response Rewriting](adr/ADR-0003-transparent-response-rewriting.md) - Accepted redirect and cookie adaptation boundary
- [ADR-0004: Container Distribution Boundary](adr/ADR-0004-container-distribution-boundary.md) - Accepted GHCR, mount, and non-root runtime contract
