# Measurement for ADR 0465 — a browser posts `Origin: null` under `no-referrer`

Measured on 2026-12-20 with Chrome against a local build of v0.17.0.

## The panel

A fresh installation, the bootstrap administrator created from the
environment. `GET /admin/ui/login` in the browser rendered the form.
Submitting it with the right password answered 403, the page titled
"Request rejected" with the text "This request appears to come from another
site." The server logged the POST with status 403.

The same POST from `curl` with the `Origin` header written as the panel's
own address passed the check and reached the sign-in (401 for a wrong
password); with `Origin: null` it answered 403.

## What the browser sends

A page served from one local address with a single form posting to itself,
once with `Referrer-Policy: no-referrer` and once with no policy, recorded
the `Origin` header of the POST the browser made:

| page served with | `Origin` of the form post |
|---|---|
| `Referrer-Policy: no-referrer` | `null` |
| no referrer policy | the page's own origin |

This is the Fetch standard's rule for serializing a request's origin when
the request is not a CORS one: `no-referrer` serializes it as `null`.

## After the change

The same build with the policy `same-origin`: the browser's sign-in reached
the product list.
