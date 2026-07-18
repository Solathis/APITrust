# ADR-0001: Single-Instance Trust and State Boundaries

- Status: Accepted
- Date: 2026-07-18

## Context

APITrust enforces security policy, persistent IP bindings, and client identity at one process boundary. These concerns are linked: accepting a second policy or state writer, changing lock identity or renewal semantics, or trusting attacker-supplied forwarding data would undermine the same authorization boundary. The approved design is the current product and architecture baseline and already states these facts; this ADR records why they remain one cohesive deployment decision without duplicating that baseline.

## Decision

- Versioned YAML is immutable static policy. Versioned JSON is mutable runtime binding state, and `state.Store` is its sole writer and transition owner; handlers do not mutate configuration or write state directly.
- Each lock is keyed by `(account, proxy)` and uses a fixed, non-sliding window. Same-IP access does not extend the deadline.
- Forwarding headers are trusted only when the direct TCP peer is in configured trusted-proxy CIDRs. Trusted chains are resolved right to left to the first untrusted hop; forwarding data from an untrusted direct peer is ignored.
- JSON file state deliberately supports one process only. Multi-instance deployment requires replacing it with a shared store that provides atomic lock transitions; multiple processes must never write the JSON file concurrently.

## Alternatives Considered

- Main configuration mutation: rejected because it mixes deployed policy with runtime state, creates a second policy writer, and makes binding persistence rewrite secret-adjacent configuration.
- SQLite: viable for stronger local transactional storage, but rejected for the initial single-process scope because serialized atomic JSON replacement satisfies the approved behavior with less operational and dependency complexity.
- Redis: viable for shared atomic transitions and is a migration option for multiple instances, but rejected because distributed deployment and its operational dependency are non-goals for this release.

## Consequences

- Static policy changes require configuration replacement and process restart; runtime lock updates cannot alter policy.
- Persistence failures fail binding transitions closed, and file access is serialized within the process.
- Lock identity and expiration are predictable across requests and restarts, but one account may bind independently to different proxies.
- Correct client identity depends on an accurately configured direct trusted-peer boundary.
- Horizontal scaling is intentionally unavailable until the state owner is replaced.

## Invariants

- YAML never stores runtime IP bindings, and JSON never becomes an account, authorization, credential, proxy-target, or trust-policy source.
- All binding checks and writes pass through one `state.Store` operation.
- Same-IP access cannot slide `locked_until`; competing IP transitions for one `(account, proxy)` are atomic.
- No forwarding header can move the trust boundary unless the direct peer is configured as trusted.
- One JSON state file has at most one writing process.

## Falsifiers and Migration Triggers

This decision must be revisited if high availability, horizontal scaling, cross-process failover, or externally coordinated lock updates become requirements. Such a change falsifies the single-process storage premise and requires a shared atomic store, format and deployment migration, and renewed race/failure/security verification. Evidence that trusted-hop parsing permits an untrusted peer to select its identity, that same-IP traffic extends a lock, or that any component bypasses `state.Store` also falsifies implementation conformance and blocks deployment until corrected.

## Implementation Evidence

- Approved design: `docs/aegis/specs/2026-07-17-apitrust-proxy-design.md`, especially Sections 4-8, 12, 14, and 15.
- Current implementation: `HEAD` `61ca0a7`.
- Final independent code review: PASS for ownership, state transitions, forwarding trust, and request-controlled attack surfaces, as recorded in `docs/aegis/work/2026-07-17-apitrust-proxy/90-evidence.md`.
- Work evidence: per-task reviews and tests, race suite, sanitization tests, and process smoke recorded in that evidence file.

These references demonstrate implementation alignment; this ADR does not grant completion, architecture-review, security-review, or final-verification approval.

## Compatibility and Non-Goals

There is no legacy compatibility path: configuration and state remain strictly versioned, and unknown versions fail closed. This decision does not add multi-instance operation, state-file sharing, hot reload, runtime administration, SQLite, Redis, or a migration adapter.

## Baseline Sync

The approved design remains the current product and architecture baseline and already states every decision above. It is cited unchanged; no duplicate baseline snapshot is created.
