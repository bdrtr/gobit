# ADR 0463 — An in-process subscriber spells a topic as gobit publishes it

**Summary:** The bus's eighteen topics and thirty payload fields are published as constants in `core/events`, each topic documented with the fields it carries, and a test holds the package to the publishers in both directions.
It costs forty-eight names under the Go promise, and buys a plugin a rename that fails its build instead of a subscription that stops hearing.

- **Status:** Accepted
- **Date:** 2026-11-14
- **Amends:** [0435](0435-a-webhook-receiver-builds-against-a-published-contract.md), which rejected topic and field constants for a receiver in another process

## Context

depremtek's marketplace plugin runs inside the installation, subscribes to
eleven topics through `Host.Subscribe` and reads their payloads by field. It
spells each topic and field as a string of its own, in a file its authors
keep as the plugin's stability risk: gobit published none of them
as a Go identifier, so a rename on gobit's side compiles in the plugin and
leaves it subscribed to a topic nobody publishes. ADR 0435 published the
same names for a webhook receiver in `/openapi.json` and rejected constants
because a constant compiled from one release says nothing about the server
another process talks to. An in-process plugin is compiled with the release
it runs on, so for it a constant is the server's own name.

## Decision

Every topic published on the bus and every field its payload carries is a
string constant in `core/events`, the topic's documentation linking the
fields it carries. A test reads the package and the publishers' census and
fails on a topic or field either side has and the other lacks, and on a
topic's documented fields that differ from its payload's.

## Consequences

- A plugin writes `events.OrderPlaced` and `events.FieldOrderID`; renaming or removing either is a breaking change, a new topic or field is not.
- The package needs only the standard library and declares no type, so importing it brings no dependency.
- The publishers keep their own constants and webhook-out its own; the census holds all of them to the same names.
- The constants describe the whole bus payload, `customer_id` and `cart_id` included, which webhook-out withholds from a receiver outside the installation (ADR 0218); the package documentation says so.
- Status values, a payment session's among them, stay unpublished, as ADR 0435 left them (known limits).
- depremtek replaces its own spellings once it takes the release that carries the package.

## Rejected

- Moving the publishers onto `core/events`: twenty-five files touched for no new guarantee, since the census already holds each to the name.
- Constants in `core/eventbus`: the transport would then promise commerce names.
- A map of topic to fields as a variable: a variable is not a promise a caller can rely on, and the documentation already carries the list.
- Status values as constants: every module's DTOs, wider than this report.
