# ADR-0003: Transparent Same-Upstream Response Rewriting

- Status: Accepted
- Date: 2026-07-18

## Context

Upstreams can return relative redirects and origin-scoped cookies. Passing those headers through unchanged makes clients resolve them against APITrust without its proxy prefix or authentication controls, so redirected requests leave the proxy route and fail. Blindly rewriting every redirect would instead disclose APITrust credentials to external origins.

## Decision

- The existing `httputil.ReverseProxy` remains the sole owner of request forwarding and response adaptation.
- Relative redirects and absolute redirects to the configured upstream origin are rewritten through the configured proxy prefix with the authenticated request's control parameters.
- Redirects to another origin remain unchanged and never receive APITrust credentials.
- For a non-root upstream base path, same-origin redirects outside that base path remain unchanged because they cannot be mapped without changing target semantics.
- Upstream cookie domains are removed and absolute cookie paths within the configured base path are mapped under the proxy prefix. Cookies outside a non-root base path, with unknown or invalid attributes, or otherwise not safely parseable remain unchanged as a whole.
- Redirects are rewritten only when query and escaped-path semantics can be preserved; otherwise they remain unchanged.
- Response bodies are not rewritten.

## Alternatives Considered

- Pass all headers through: rejected because upstream-relative navigation cannot remain inside the authenticated proxy route.
- Follow redirects inside APITrust: rejected because it hides redirect semantics, changes client behavior, and complicates method and cookie handling.
- Rewrite all absolute redirects: rejected because external redirects could receive account credentials and cross-origin behavior would change.

## Consequences

- Clients can follow representable same-upstream redirects through APITrust.
- Rewritten redirect URLs contain the account secret under the current query-parameter authentication contract and remain sensitive in histories, Referer headers, and logs.
- `curl --request POST --location` may preserve POST across a `302` and create an upstream redirect loop; clients should not force the method when standard redirect method conversion is desired.

## Baseline Sync

`docs/aegis/specs/2026-07-17-apitrust-proxy-design.md` and `README.md` describe the current response adaptation contract. ADR-0001 state and trust boundaries and ADR-0002 credential-source behavior remain unchanged.
