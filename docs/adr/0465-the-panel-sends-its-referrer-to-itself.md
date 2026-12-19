# ADR 0465 — The panel sends its referrer to itself

**Summary:** The panel serves its pages with `Referrer-Policy: same-origin`, where it served `no-referrer`.
It costs the panel's own pages seeing each other's addresses, which they already hold, and buys a browser that can post the panel's forms.

- **Status:** Accepted
- **Date:** 2026-12-20

## Context

The panel guards a form post twice: its cookie is `SameSite=Strict`, and
`CheckOrigin` refuses a state-changing request whose `Origin` header is not
the panel's own host. It also served every page with
`Referrer-Policy: no-referrer`, so that a panel address, which names an
order or a customer, never leaves with a click.

A referrer policy decides more than the `Referer` header. For a form post a
browser serializes the request's origin by that policy, and under
`no-referrer` it sends `Origin: null`, to the page's own origin as to any
other. The origin check refused it: signing in from a browser answered
"This request appears to come from another site", and so did every other
form. Each test of the check wrote the header by hand.

Measurement: [measurements/0465](../measurements/0465-a-browser-posts-origin-null-under-no-referrer.md)

## Decision

The panel's referrer policy is `same-origin`: a browser sends the panel's
address and origin to the panel and nothing to another site. A test derives
the `Origin` a browser sends from the policy the panel serves and passes it
through the origin check.

## Consequences

- A browser signs in and posts the panel's forms. No release since the
  policy and the check first met could be operated from a browser.
- A panel page's address reaches the panel's own next request as `Referer`.
  The request log does not record that header.
- A panel address still reaches no other site, by link or by form.
- The origin check is unchanged: a missing header, `null` and another
  host are refused as before.
- `examples/storefront` keeps `no-referrer`: it has no origin check.

## Rejected

- Accepting `Origin: null` when `Sec-Fetch-Site` says `same-origin`: a second header to trust, and `null` is also what a sandboxed frame sends.
- Dropping the origin check and resting on `SameSite=Strict`: it reopens the subdomain case the check exists for.
- A CSRF token in every form: more moving parts for what one header value fixes.
- `strict-origin`: it sends the panel's origin to other sites, which `same-origin` does not.
