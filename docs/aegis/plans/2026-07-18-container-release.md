# APITrust Container Release Implementation Plan

## Goal

Containerize APITrust, automate multi-platform GHCR publishing, document operation, integrate the feature worktree into `master`, and push the repository to GitHub.

## Architecture

Use a multi-stage Docker build and a non-root runtime image. Preserve the existing config/state ownership split through separate bind mounts. Use one GitHub Actions workflow as the CI and image publication owner.

## Tech Stack

Go 1.24+, Docker BuildKit/Buildx, GitHub Actions, GHCR, Git.

## Baseline/Authority Refs

- `docs/aegis/specs/2026-07-17-apitrust-proxy-design.md`
- `docs/aegis/adr/ADR-0001-single-instance-trust-and-state-boundaries.md`
- `docs/aegis/specs/2026-07-18-container-release-brief.md`
- User-approved GHCR release design from 2026-07-18.

## Compatibility Boundary

Native execution remains supported. Container deployment changes no API, authentication, lock, proxy, or persistence semantics. Configuration and state remain external files.

## TDD Route

- Mode: off
- Decision: skipped
- Strict authority: not applicable
- Test posture: post-change regression and deployment smoke test
- Reason: strict TDD was not requested.
- Verification: Go tests, race suite, Docker build/smoke where available, workflow inspection, clean Git integration, and remote push readback.

## Change Necessity

Documentation alone cannot create reproducible images or publish manifests. New release artifacts are necessary: `Dockerfile`, `.dockerignore`, Compose example, Docker config example, and a GitHub Actions workflow. No application source change is required.

## Tasks

1. Add the multi-stage `Dockerfile`, `.dockerignore`, container config example, and Compose example.
2. Add `.github/workflows/container.yml` with test and Buildx publish jobs for `linux/amd64` and `linux/arm64`, using GHCR metadata tags and minimal permissions.
3. Expand README usage and deployment documentation with native, Docker, Compose, request formats, mounted config/state, security, concurrency, redirects, upgrades, and troubleshooting.
4. Verify Go tests, race tests, Docker build and mount behavior where Docker is available, workflow syntax, ignored secrets, and Git diff integrity.
5. Commit the feature branch, fast-forward `master`, add `origin`, push `master`, and read back the remote reference.

## Risks And Retirement

- Multi-platform emulation can be slower; the static Go build keeps architecture dependencies minimal.
- GHCR publication requires repository Actions package permissions; workflow uses only `GITHUB_TOKEN` and `packages: write`.
- Container replicas must not share one JSON state directory. No HA adapter or fallback is added.
- The temporary worktree remains local infrastructure and is not copied or published as a directory; Git commits are the integration mechanism.
