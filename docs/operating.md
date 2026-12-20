# Running and developing against gobit

This document covers what an installation needs after it starts: the two health
endpoints and what their answers commit to, where the settings live and why the
document describing them cannot drift from the code, which event bus backend
loses events and which does not, what the framework tells you about itself while
it runs (observability), the loop you develop in (the make targets, what each
layer of tests actually proves, what CI does and does not run), how to move the
module path into your own repository, and what a version number means here.

It is for the operator who has to see inside a running installation and for the
developer working on gobit itself or on a project that embeds it. It assumes you
have already been through the README's quick start (`make up`, `make run`) — the
entry point, and the map of everything else, is [`README.md`](../README.md).

## Health and readiness

`/health` reports only that the process is alive (liveness) and does not test the
dependencies — a transient database outage must not lead to the process being
killed.

`/ready` does test the dependencies, but it does not give them ALL THE SAME VOTE,
because readiness is a routing decision: the question is "can this instance serve
a request", not "is everything fine".

| `status` in the body | code | meaning |
|---|---|---|
| `ok` | 200 | every probe passed |
| `degraded` | 200 | a DEGRADING dependency is down; **this instance keeps serving** |
| `unavailable` | 503 | a dependency that CUTS traffic is down; the instance must be taken out of the load balancer |

Postgres cuts: without it no endpoint answers correctly. Redis DEGRADES, and that
is a measured decision — while Redis is unreachable a catalog read returns 200, a
write carrying no `Idempotency-Key` returns 200, and a write that carries one
returns a 503 that is retryable per request. Putting Redis on the cutting side
would take EVERY replica out of traffic at the same instant (they all share the
same Redis), so it would carry away the requests that return 200 along with the
rest: a partial degradation would be turned into a full outage. The same decision
is taken one layer down, for the protection rings, in
[ADR 0007](adr/0007-sertlestirme-arizada-davranis.md).

The budget for the degrading probes is `READINESS_DEGRADED_TIMEOUT` (250 ms by
default) and it has to be short: a single `PING` thrown at an unreachable Redis
takes 1.7 seconds (the client retries five times) and kubelet's default probe
timeout is 1 second — a probe with no budget would bring back, by failing the
probe itself, exactly the outage it exists to prevent. Every failing degrading
probe also logs at WARN: because the code stays 200 it produces no event in the
orchestrator, which makes that line the ONLY alarm channel for the degradation.

The `version` field is embedded at build time from the output of
`git describe --tags --always --dirty`, so the value in your own working tree
will differ (a dirty working tree gets `-dirty` appended); `make run` and
`make build` always embed it. A binary built without ldflags reports the version
the Go toolchain stamped into it instead: its tag, its pseudo-version, `+dirty`
for a tree with changes, or the version `go install` and `go run` fetched
([ADR 0183](adr/0183-a-stranger-starts-with-one-command.md)). `dev` is only the
answer of a build that stamped none — `go run .` inside a checkout, for
instance.

## Configuration

Every setting is read from an environment variable (12-factor). The defaults
agree with `deploy/docker-compose.yml`, so no `.env` file is needed locally.

`cp .env.example .env` to customise. For the list of variables see `.env.example`
or `internal/core/config/config.go`.

The two CANNOT drift apart: a test walks `Config` by reflection and verifies that
every field carrying an `env` tag is written in `.env.example` and that the value
there is the same as the `envDefault`. The reverse direction is audited too — a
variable that stands in the document but is read by neither the application, nor
compose, nor a plugin cannot be left behind
(`internal/arch/configuration_test.go`). The one deliberate divergence is
`LOG_FORMAT`: the code's default is `json` and this file's is `text`; the
justification is written in the test, and if the divergence disappears the test
asks for the RECORD to be deleted.

A setting whose documentation has gone stale is as harmful as a wrong default,
and quieter: both end with the operator not setting the thing they believe they
set, but no test fails and no log line drops — the difference is made only when
the limit is crossed, that is, in production.

> **Production guard:** the `DATABASE_URL` and `REDIS_URL` defaults are for local
> development only. When `APP_ENV=production` and those two have not been
> overridden the application **fails at startup and stops** — which prevents a
> missing secret injection from silently reaching production with a hard-coded
> credential.

> **`.env` format:** the file is loaded with POSIX shell semantics. Put values
> containing `$` in **single quotes** (`REDIS_URL='redis://:pa$word@…'`), or the
> shell will expand them.

> **Precedence:** a variable given on the command line **overrides** `.env`
> (`PLUGINS=search-pg make run`), not the other way round — the same direction as
> docker compose's rule. Every example written as `VARIABLE=… make run` therefore
> does what it says even if you have created a `.env`. The reverse precedence was
> a **silent** class of fault: the empty `PLUGINS=` line in `.env.example` was
> swallowing the plugin name given on the command line, the application came up
> without an error, and the plugin's endpoints returned nothing but **404**.

### A panel on its own host, and the sign-in quota

An admin or seller panel served from its own host, which keeps its
operator's bearer token in the page, calls `/admin/v1` directly once its
origin is in `ADMIN_CORS_ALLOWED_ORIGINS`
([ADR 0451](adr/0451-a-panel-on-its-own-host-calls-the-admin-api.md)):

```bash
ADMIN_CORS_ALLOWED_ORIGINS=https://admin.example.com,https://seller.example.com
```

Each entry is an origin, `scheme://host[:port]`; `*` and anything with a path
stop the installation. No credentials are allowed, so the panel sends
`Authorization: Bearer` itself. A listed site's script reads every answer its
token opens, so list only sites you serve. Left empty, the admin surface
writes no CORS header and such a panel reaches gobit through a same-origin
reverse proxy, which keeps working either way.

Signing in has a per-client quota
([ADR 0452](adr/0452-a-route-takes-a-quota-and-signing-in-has-one.md)):
`POST /admin/v1/auth/login`, `POST /admin/v1/auth/accept-invitation` and the
panel's form share `ADMIN_SIGN_IN_LIMIT` requests per `ADMIN_SIGN_IN_WINDOW`,
20 per 15 minutes by default; `0` turns it off. It is keyed like
`RATE_LIMIT_PER_MINUTE`: behind a reverse proxy set `TRUSTED_PROXY_HOPS`, or
the whole shop shares one bucket and anybody can keep every operator from
signing in (a shared environment warns at startup). Under `GUARD_BACKEND=redis`
it, and every quota a plugin declares, counts under
`<REDIS_KEY_PREFIX>.quota.<name>`, across instances. A plugin's quotas on other
routes, a core route's included, are declared with `Host.RegisterRouteQuota`
(see `docs/extending.md`); an nginx `limit_req` on those routes is no longer
needed.

## The event bus backends

The event bus backend is chosen with `EVENT_BUS=inmemory|redis`. When `redis` is
chosen and Redis is unreachable, the application stops at startup.

`inmemory` is **not durable**: delivery is asynchronous, and if the process
crashes or shutdown does not finish within `SHUTDOWN_TIMEOUT` the undelivered
events are lost without a trace — an order has been placed and the confirmation
notification never went out. In a shared environment (`APP_ENV != development`)
that risk produces a **warning** at startup; startup does not stop, because in a
single-instance staging setup `inmemory` is still legitimate. The trade is the
same as `GUARD_BACKEND=memory`'s.

When `redis` is chosen, `REDIS_KEY_PREFIX` decides the namespace of the events:
the stream key is `<prefix>:events:<event name>` and the consumer group is
`<prefix>`. **Separating BOTH is essential.** Had only the stream been separated,
two installations would attach to the same group and, by the definition of a
consumer group, only ONE of them would receive a given event — production's
`order.placed` event could be consumed and swallowed by staging.

`EVENT_BUS_CONSUMER` works in the opposite direction: it separates not the
installations but the **processes within the same group**. Left empty,
`<hostname>-<pid>` is used. Giving the same name to two instances leads to double
processing (both read that name's pending list at startup, so each also picks up
the messages the other is still working on) and validation cannot see it — a
single process does not know about the other. That is why the resolved name is
logged at startup; the collision becomes visible only when two startup logs are
put side by side.

## Observability

~~If the address of the OTLP collector (`OTEL_EXPORTER_OTLP_ENDPOINT`) is not
given, observability shuts down **completely** and no outbound connection is
attempted.~~ **Corrected on 2026-09-08 (ADR 0046):** the two signals now have
two switches. `OTEL_EXPORTER_OTLP_ENDPOINT` decides the TRACES alone, and each
provider is built only for the signal that asked for it. With NEITHER that
address nor `METRICS_ADDR` given, observability is off completely and no
outbound connection is attempted — which is still the stock installation,
because both are empty in `.env.example`. The collector being unreachable does
not bring the application down.

**Metrics leave by SCRAPE, not by push.** `METRICS_ADDR` (empty by default;
`METRICS_ADDR=127.0.0.1:9464` is a reasonable local value) opens a listener of
its own, separate from the API server the way `PROFILING_ADDR` is, and it
answers `/metrics` and nothing else, in the Prometheus text format. There is no
export interval and no collector in the path: `curl 127.0.0.1:9464/metrics` is
the whole distance between the running process and
`http_server_active_requests` and `http_server_request_duration_seconds`. The
`_seconds` suffix is the exporter reading the unit the instrument declares, and
it is the part a dashboard written against the OTLP metric names gets wrong.

Unlike the profiling listener this one MAY be bound off loopback, because a
scrape comes from another host by definition. It is unauthenticated, and what it
discloses is the route inventory and the traffic over it — so the address is the
whole guard, and it must not be published by the ingress.

A span is opened for every request; the span name is not the raw path but the
**route pattern**
(`GET /store/v1/sales-channels/{sales_channel_id}/products/{id}`) — had the raw
path been used, every product id **and every sales channel id** would produce a
separate metric series and cardinality would explode. The raw path still sits on the span in the `url.path` attribute, so no
detail is lost; cardinality is limited only in the metrics.

A request rejected in the guard middleware never reaches route matching and its
`http.route` value becomes `unknown`; which endpoint was addressed is read from
that span's `url.path` attribute. (The guards are the stack the composition root
installs in front of the API surfaces — rate limit, then identity, then
idempotency, in `corehttp.APIGuards`; [`security.md`](security.md) — "The order
of the guard stack is deliberate" — and the `corehttp.APIGuards` godoc are where
that order and its justification are written.)

To try it locally:

```bash
make up-tracing        # Postgres + Redis + Jaeger
OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317 OTEL_EXPORTER_OTLP_INSECURE=true make run
# UI: http://localhost:16686
```

> ~~Jaeger accepts **traces only**; the application tries to send metrics to the
> same endpoint as well and a `failed to upload metrics` line drops at every
> interval. It is harmless (an observability failure does not bring the
> application down) but an installation that wants to collect metrics too must
> put an OpenTelemetry Collector in between.~~ **Corrected on 2026-09-08 (ADR
> 0046):** Jaeger still accepts traces only, but nothing offers it metrics any
> more. The push exporter retired with that record, so that line can no longer
> drop and no Collector has to stand in between to stop it. Metrics come from
> `METRICS_ADDR` instead, on a listener that has nothing to do with this
> address.

## Development

```bash
make test              # unit tests (race + coverage)
make test-integration  # integration + end-to-end tests against a real Postgres
make smoke             # starts the real binary, exercises process behaviour
make load-test         # baseline load test (tuned with REQUESTS=… CONCURRENCY=…)
make fuzz              # fuzz targets, one at a time (tuned with FUZZTIME=…)
make lint              # golangci-lint
make vuln              # govulncheck over the root and both example modules
make fmt               # gofmt -s + go mod tidy
make build             # build the distributable binary as bin/gobit
make psql              # connect to the running Postgres with psql
make logs              # follow the logs of the compose services
make down              # stop the infrastructure
```

**Every make lane runs the Go release go.mod names**, the one CI installs, by
exporting `GOTOOLCHAIN` (D138). A newer local Go compiles the same code, but the
allocation budgets are counts taken under one release, and they refuse to be
judged under another: run `go test` directly with `GOTOOLCHAIN` set to the same
release, or through make.

**Property tests** (ADR 0249) run in the ordinary lanes, `make test` and
`make test-integration`, and draw a new seed on every run, so a later run can
find what an earlier one missed. A failing property prints its draws, shrunk to
the smallest it could find, and the command that reproduces them
(`-rapid.seed=…`); it also writes them under `testdata/rapid/`, which git
ignores, for `-rapid.failfile=…`. To search harder than the lanes do, run one
with `-rapid.checks=100000` and, for a sequence of calls, `-rapid.steps=60`.

**Smoke tests** (`internal/smoke`) go one step further: they compile the server
binary and run it **as a process**. The end-to-end tests drive the assembled router
with `httptest`: they open the installation as the server does, configuration and
start-up migrations included (ADR 0398), but they skip `main.go`'s flags, the
listeners and signal handling. In this repository, four faults were found by
running the application by hand while the tests were green: the concurrent
start-up race, misconfigurations halting at start-up, OTLP address formats and
SIGTERM behaviour. All four were hiding in what the end-to-end tests skipped
then, and the smoke tests close that class permanently. Since ADR 0398 the
end-to-end tests run two of those code paths too, the configuration's
validation and the first administrator's seed, but they start one installation,
never two at once, so the race and the last two remain the smoke tests' alone.

The end-to-end tests (`internal/e2e`) open the installation through the assembly
the server runs (`app.Open`, ADR 0398), under the shared profile: the same
container, modules, guard stack, panel and schema. They clear the environment the
configuration reads and set their own: the database, the signing keys, the first
administrator and a rate limit no scenario reaches. A module and two plugins stand
where an embedder's identity and providers would.

~~CI (`.github/workflows/ci.yml`) runs `gofmt`, the `go mod tidy` diff,
`golangci-lint`, `go vet` and the race-enabled tests on every push and PR.~~
**Corrected on 2026-09-06:** CI (`.github/workflows/ci.yml`) runs `gofmt`, the
`go mod tidy` diff, `golangci-lint`, `go vet` and the race-enabled tests on every
push to `main` and on **every** PR. The push trigger is limited to `main`
(`on.push.branches: [main]`), which means a push to a branch with no open PR
starts no workflow at all; that branch's signal arrives when the PR is opened.
This is the only workflow file in the repository (`ls .github/workflows/`), so
there is no second trigger closing the gap.

## Changing the module path

The default module path is `github.com/bdrtr/gobit`. To move it to your own
repository:

```bash
make rename-module MODULE=github.com/user/repo
```

## Version

Current version: **v0.17.3**. For the changes, see
[`CHANGELOG.md`](../CHANGELOG.md). Which roadmap phase covers what is in the
README's phase-status table.

The modules under `contrib/` are versioned with gobit
([ADR 0441](adr/0441-a-contrib-module-is-tagged-with-the-release-it-requires.md)):
each release tags `contrib/identity-session/vX.Y.Z` and
`contrib/identity-passkey/vX.Y.Z` at its own version, and each requires that
gobit release, so `go get github.com/bdrtr/gobit/contrib/identity-session@vX.Y.Z`
lifts a project's gobit to it. Take them at the version of gobit you run; a
commit between releases is not a version of them.

- **v0.1.0** — all of Phases 0–9.
- **v0.2.0** — what was found after the roadmap ended: sales-channel catalog
  filtering, multiple warehouses, domain events and the first real plugin
  (search).
- **v0.3.0** — the API describes itself: 196 endpoints defined in the schema
  together with their bodies, and a working client can be generated from the
  schema.
- **v0.4.0** — Section 10 (the GraphQL storefront surface, the B2B spending
  limit) and the architectural invariants that structurally close three fault
  classes. Actually running the application revealed that the path turning a cart
  into an order was WIRED UP IN NO INSTALLATION; pulling on that thread showed
  that the authority over price and currency lay with the client. **There are
  breaking changes in the store API.**
- **v0.5.0** — warehouse selection gained a POLICY (scope is a constraint,
  preference is an order; [ADR 0010](adr/0010-depo-secim-politikasi.md)) and
  opening a cart was bound to a workflow: the server now derives the region and
  the currency from `country_code`. Two trust boundaries were written down — the
  customer identity is not verified
  ([ADR 0008](adr/0008-musteri-kimligi-guven-siniri.md)), every installation is
  single-tenant ([ADR 0009](adr/0009-cok-kiracililik-kurulum-siniri.md)) — and
  the real hole the same hunt turned up, the sales-channel rule not being
  enforced on the write path, was closed. The documents came under audit too:
  godoc links and markdown references resolve (`TestTheGodocLinksResolve`,
  `TestTheReferencesInTheDocsResolve`), a reference by line number is forbidden
  (`TestTheDocsCarryNoLineNumberReference`) and the money invariant's blind spot
  was closed (`TestMoneyIsAnInteger`). **There are breaking changes in the store
  API.**
- **v0.6.0** — the framework gained a FACE and an EAR. The admin panel arrived as
  a fourth tree ([ADR 0011](adr/0011-yonetim-paneli-dorduncu-agac.md)), first
  reading, then starting to write: a module publishes a primitively typed
  `<module>.admin` surface and the panel resolves it CONDITIONALLY
  ([ADR 0013](adr/0013-panel-write-surface.md)). Writing a price had to be
  lossless, because the module's only writer is destructive and the panel sees
  only a part of the prices. Error reporting became a contract in the core and an
  implementation in a plugin, with the feed going through the existing log path
  ([ADR 0014](adr/0014-error-reporting.md)); what is NEVER to be sent is decided
  by the core, not by the plugin. The repository's working language became
  English and the migration was bound to a ledger that can only shrink
  ([ADR 0012](adr/0012-repository-language-and-solid.md)).
  **Error MESSAGES and error detail keys were translated into English; error
  CODES did not change.**
- **v0.7.0** — the round that faced production: five faults, all of them
  MEASURED. Two hot paths in the storefront were fixed — search was scoring EVERY
  matching document with `ts_rank_cd` (663 ms → 25 ms across 52,000 matches) and
  the price read while building a cart grew with the SQUARE of the line count (a
  100-line cart: 10,300 → 400 queries). Two unbounded resources were bounded: the
  PostgreSQL pool is now a dial (`DB_MAX_CONNS`) and the in-memory idempotency
  store carries a byte budget. `/ready`, meanwhile, stopped counting Redis as a
  GATE; a failover was pulling every replica out of traffic at the same instant,
  which made the protection layer itself the largest source of outage
  ([ADR 0007](adr/0007-sertlestirme-arizada-davranis.md) was extended with that
  section). **There are breaking changes**: `/ready` no longer returns 503 for
  Redis, a cart carries at most 100 lines, and the order of search results
  changed.
- **v0.8.0** — the round of the half-finished saga: v0.7.0 had stopped an
  interrupted payment from being silent, and this round made it VISIBLE and
  REVERSIBLE. `gobit stuck` lists the half-finished executions (read-only;
  [ADR 0016](adr/0016-operator-read-surface-for-half-done-sagas.md)) and the
  compensation of an abandoned saga now runs FROM THE RECORDS
  ([ADR 0017](adr/0017-recovering-abandoned-sagas-from-the-record.md)) — the
  reserved stock is released and the customer can pay for their cart again.
  Recovery deliberately STOPS at the capture step: counting an unrecorded capture
  as "did not run" is a door to double capture.

  Recovery itself gave birth to two faults, and both were found by running the
  path CONCURRENTLY: the engine could return SUCCESS having run no step at all
  (measured: `err=nil`, zero steps) and every caller that found the abandoned
  record was running the compensation chain (four concurrent callers, four
  compensations → one). The second was closed by the engine CLAIMING the record
  before recovering it (`workflow.ClaimingStore`, an optional capability).

  Alongside it: two operator surfaces (`gobit migrate status` / `migrate down`),
  two measured speed-ups (cart line totals in a single statement: lock time
  ~14.2 → ~6.8 ms; the storefront list's counter made optional: 67 → 0.65 ms) and
  four rounds of the language ratchet (the ledger went from 742 to 715 files).
  **There are breaking changes**: the signature of
  `cart/service.Store.SetLineItemTotals`, the English error messages of the
  engine and of pgstore (the CODES did not change), and the `Step` contract now
  saying that `Compensate` can be called concurrently.
- **v0.9.0** — gobit became a library: a project imports it, `core/` is the
  published surface and the composition root is part of it
  ([ADR 0025](adr/0025-gobit-is-a-library-not-a-template.md)), and it is the
  first tag that contains that surface — `gobit new` can pin it, including from
  a binary installed with `go install …/cmd/server@v0.9.0`
  ([ADR 0182](adr/0182-an-installed-binary-starts-a-project.md)). Around that
  turn, 164 decisions: the sales channel moved into the catalog path, the admin
  panel moved its review screen to `/admin/v1` and gained plugin screens, privileges
  and a second factor, events leave through an outbox, the gap inventory closed
  on 2026-09-08, and the commerce surface grew — store credit, exchanges,
  replacements, partial cancellation, carrier tracking, scheduled publication
  and product relations among it. **There are breaking changes**, and the
  CHANGELOG lists them by audience: the catalog and search addresses, the
  shipping method body, a bound identity for the address book, READ COMMITTED
  required of the pool, metrics by scrape, and migrations that refuse data
  v0.8.0 allowed. Drain checkouts before upgrading.
- **v0.10.0** — what happens after the sale: a parcel holds the units it ships
  ([ADR 0409](adr/0409-an-orders-parcel-holds-the-units-it-ships.md)), a
  return gives back at most what its units were sold for
  ([ADR 0433](adr/0433-a-return-gives-back-at-most-what-its-units-sold-for.md)),
  an exchange names its return and is documented as a refund and a sale, an
  amount moved after the sale is a document amending the invoice
  ([ADR 0406](adr/0406-an-amount-moved-after-the-sale-is-a-document.md)), and
  the payment and order modules keep derived books
  ([ADR 0186](adr/0186-the-payment-module-keeps-derived-books.md)). Around
  that, 250 decisions: gift cards, wishlists with price and stock alerts,
  customer segments, typed product attributes and facets, add-ons and
  bundles, product revisions written at the version they read, catalog import
  and export, supplier receipts and backorders, an order that adds to another
  or is corrected before it ships, offline payment methods, and a second
  factor an installation can require. **There are breaking changes**, and the
  CHANGELOG lists them by audience: a return's refund held to what its units
  were sold for, a parcel open naming its units, `cart.` rules that no longer
  price or discount a cart, the second-factor endpoints, a storefront profile
  that no longer takes `email`, a generated client's renamed order types, and
  the cross-module surfaces an installation registers itself. Stop every
  v0.9.0 instance before the first v0.10.0 instance starts: invoice migration
  000007 breaks the old code's invoice reject and cancel, fulfillment
  migration 000009 its open of a parcel that names items, and nine tables are
  rewritten under an exclusive lock. Refunds made before the upgrade name no
  cause, so a return's ceiling does not count them.
- **v0.11.0** — a security release: an admin route demands a privilege
  ([ADR 0434](adr/0434-an-admin-route-demands-a-privilege.md), D270). The
  customer credential route of `contrib/identity-session` moves to
  `PUT /admin/v1/customer-credentials/{customer_id}` under
  `customer-credential:write`, an installation does not start while a route
  under `/admin/v1` or `/admin/ui` is not held to a privilege, and gobit
  answers every unmatched path under both. **There are breaking changes** for
  plugin and module authors and for whatever writes credentials; the paragraph
  below says what to do.

**`contrib/identity-session` before this fix let any admin principal set any
customer's password** ([ADR 0434](adr/0434-an-admin-route-demands-a-privilege.md),
D270). Every tree from `30cf4bb9` on carries it, v0.9.0 and v0.10.0 among
them. On v0.10.0, bumping `contrib/identity-session` alone to the fix's
pseudo-version, `v0.0.0-20261009040226-53aa11ff4288`, closes the route; v0.11.0 brings the gate and
the rest. Upgrade gobit to v0.11.0 and `contrib/identity-session` together,
the latter to that pseudo-version or later: an older
`contrib/identity-session` on v0.11.0 refuses to start with
`admin_route_unscoped`, as intended. Grant `customer-credential:write` over the
API to whatever writes credentials, which now go to
`PUT /admin/v1/customer-credentials/{customer_id}`. To look for abuse, list
`GET /admin/v1/audit-log?path=/admin/v1/customer-credentials` for the actor,
status and time of each write before the fix, and match each 204 to the
credentials whose `updated_at` and `sessions_valid_from` moved then; after it,
the listing's filter is exact and each path names its customer, so query the
table with `path LIKE '/admin/v1/customer-credentials/%'`. The
[CHANGELOG](../CHANGELOG.md) says what to do with one.

- **v0.12.0** — what a receiver and a shopper are promised: a webhook receiver
  builds against a published contract, `core/webhook` and `webhooks` in
  `/openapi.json`
  ([ADR 0435](adr/0435-a-webhook-receiver-builds-against-a-published-contract.md)),
  a delivery goes out when it is due
  ([ADR 0436](adr/0436-a-webhook-goes-out-when-it-is-due.md)), a parcel's
  delivery and a return's moves are on the bus
  ([ADR 0437](adr/0437-a-parcels-delivery-and-a-returns-moves-are-on-the-bus.md)),
  a PayTR shopper's payment is opened before the cart is completed and the
  provider's report completes it on the server
  ([ADR 0438](adr/0438-a-shoppers-payment-is-opened-before-the-cart-is-completed.md)),
  and an id gobit hands out opens nothing at the storefront
  ([ADR 0439](adr/0439-an-id-gobit-hands-out-opens-nothing-at-the-storefront.md)),
  a security fix. **There are breaking changes**, and the CHANGELOG lists them
  by audience: storefront order reads that ask for the order's token, a
  completed cart that answers as an unknown one, the storefront's payment
  routes moved under the cart, `cart_id` withheld from webhook receivers, and a
  webhook redirect followed only when it keeps the POST.

**Every release let an order's id open the order at the storefront**
([ADR 0439](adr/0439-an-id-gobit-hands-out-opens-nothing-at-the-storefront.md),
D280–D283), and from v0.9.0 `webhook-out` sent the ids to its receivers. Stop
every v0.11.0 instance before the first v0.12.0 instance starts: an old one
still answers the order routes to the id, issues no order token and sends
`cart_id`, and one restarted after the migrations refuses to start with
`no migration found for version 17`. Drain the webhook queue and drop `cart_id`
filters from registrations first. A guest order placed before the upgrade has
no token, so its storefront page and its old mail's link no longer open. Order
migration 000044's down deletes every access token, and payment 000017 and
`webhook-out` 000004 build an index without `CONCURRENTLY` as the installation
starts. The [CHANGELOG](../CHANGELOG.md) says how to look for abuse.

- **v0.13.0** — a push device is a push service's and its customer's
  ([ADR 0440](adr/0440-a-push-device-is-a-push-services-and-its-customers.md)),
  a security fix in the `web-push` plugin, and its routes described in
  `/openapi.json` with their answers under `data`. **There are breaking
  changes** for an installation whose `PLUGINS` names `web-push`: a
  subscription naming a customer has to prove it through the installation's
  identity, an endpoint has to be https at a browser's push service or an
  origin `WEBPUSH_PUSH_SERVICES` lists, and a redirect is a failed push.

**A storefront request pointed gobit's push sender at any address, and bound a
device to any customer**
([ADR 0440](adr/0440-a-push-device-is-a-push-services-and-its-customers.md),
D292–D294), in v0.9.0 to v0.12.0 with `web-push` installed. Stop every v0.12.0
instance before the first v0.13.0 instance starts: an old one still stores any
endpoint, binds any named customer and sends wherever it is pointed. List a
push service your shoppers' browsers use beyond Chrome's, Firefox's, Safari's
and Edge's in `WEBPUSH_PUSH_SERVICES` first, or their devices are removed at
their next push. `web-push` migration 000003 unbinds every device and keeps
each old customer id in `unproven_customer_id` with `updated_at` untouched;
post each signed-in shopper's subscription again with the proof. The
[CHANGELOG](../CHANGELOG.md) says how to look for abuse.

- **v0.13.1** — the first release that tags the modules under `contrib/`
  ([ADR 0441](adr/0441-a-contrib-module-is-tagged-with-the-release-it-requires.md)):
  `contrib/identity-session/v0.13.1` and `contrib/identity-passkey/v0.13.1`,
  each requiring gobit v0.13.1. Nothing else changed. A project on a
  pseudo-version of either moves to the tag.
- **v0.13.2** — a security release of `contrib/identity-session`
  ([ADR 0442](adr/0442-an-unknown-address-signs-in-as-slowly-as-a-known-one.md),
  [ADR 0443](adr/0443-a-credential-is-replaced-only-over-the-one-read.md),
  D296–D298): the sign-in and the reset request answer an unknown address in
  a known one's time, a password replacement and the session anchor move in
  one write, a sign-in's session is dated at its read, and
  `Module.ReplaceCredential` writes a credential only over the one read.

**`contrib/identity-session` before v0.13.2 told an account from no account by
its answer's time, and a sign-in could outlive a reset that landed during its
check** (ADR 0442, ADR 0443, D296–D298). Take gobit and both `contrib/`
modules at v0.13.2. A reset request now answers 202 before it records and
sends the link, so a mail transport that fails no longer answers 500: watch
for `identity-session: a reset message could not be sent` in the log. If your
own code checks a password and writes it with `Credentials().Put`, write it
with `ReplaceCredential` over the credential you read and sign the customer in
with `Sessions.IssueAsOf`.

- **v0.14.0** — a plugin declares a header its storefront routes decide access
  on with `Host.RegisterStoreProofHeader`
  ([ADR 0444](adr/0444-a-plugins-storefront-key-is-the-cores-proof.md), D299):
  a browser on a `CORS_ALLOWED_ORIGINS` site may send it, and the store ring
  keys its idempotency records on its value.

**From v0.14.0 the plugins are installed before the guards are built.** A
plugin whose `Setup` resolves `core/plugin.CallbacksName` from the container
finds it missing; register a callback with `Host.RegisterCallback`, which
reaches the registry at `Start`. An
installation whose plugins declare a header the core reads, or a name that is
not a header field name, does not start (`plugin_proof_header_invalid`).

- **v0.15.0** — thirteen records from depremtek, a consumer: a shipping
  quote names the cart it prices
  ([ADR 0445](adr/0445-a-quote-names-the-cart-it-prices.md)), `web-push`
  pushes to chosen customers through `webpush.service`
  ([ADR 0446](adr/0446-a-plugin-pushes-to-a-customers-devices-through-web-push.md)),
  the notification module's one-message surface and
  `wishlist.back_in_stock` are published (ADR 0447, ADR 0448),
  `GET /store/v1/review-summaries`
  ([ADR 0449](adr/0449-a-listing-reads-its-ratings-in-one-request.md)), an
  order changes hands by its address's consent
  ([ADR 0450](adr/0450-an-order-changes-hands-by-its-addresss-consent.md)),
  the admin CORS list, route quotas and the sign-in quota, an invitation's
  withdrawal, `auth/me`'s names and a secret key's scopes revised in place
  (ADR 0451–0455), and the admin order, customer and review lists' `q` and
  the order list's `payment_status`
  ([ADR 0456](adr/0456-an-admin-list-is-searched-in-the-database.md),
  [ADR 0457](adr/0457-an-orders-payment-status-is-read-from-its-summary.md)),
  D300–D312.

**From v0.15.0 signing in to the admin surface has a per-client quota**
(ADR 0452, D307): 20 requests per 15 minutes by default, set with
`ADMIN_SIGN_IN_LIMIT` and `ADMIN_SIGN_IN_WINDOW` (`0` turns it off). Behind a
reverse proxy set `TRUSTED_PROXY_HOPS` first, or every operator shares one
bucket. `ADMIN_CORS_ALLOWED_ORIGINS` (ADR 0451) is empty by default and keeps
the admin surface without CORS; a panel behind a same-origin proxy needs
nothing. A password written for a user now removes their pending invitation
(ADR 0453). The migrations run in this order as the installation starts:
order 000045 adds `order_transfers`, order 000046, customer 000008 and review
000005 build the search indexes without `CONCURRENTLY`, holding off writes to
`orders`, `order_addresses`, `customer` and `reviews` while they build — 3 to
9 seconds a table at 100,000 customers, 300,000 orders and 200,000 reviews
([measurements/0456](measurements/0456-what-a-search-read.md)) — so start the
upgrade at a quiet hour. A shipping provider's `QuoteInput` gains `Cart`
(ADR 0445); every quote now reads the cart's variants and products, and a
provider that prices the goods refuses a nil one, so its option drops out
where no cart is named. In `web-push` a template file's locale is read in
lower case (`order.placed.en-GB.tmpl` serves an `en-gb` device), a device's
language serves a regional locale with no file of its own, the order
confirmation included, and the payload gains `tag` (ADR 0446). Offering
order transfers needs the template `order.transfer_requested` in the
notification provider; without it a request is withdrawn and answered 503
(ADR 0450).

- **v0.16.0** — five records from a review of what v0.15.0 shipped: a path
  no route takes is answered in the error envelope
  ([ADR 0458](adr/0458-a-path-no-route-takes-is-answered-in-the-envelope.md)),
  a shopper asks only for a guest's order
  ([ADR 0459](adr/0459-a-shopper-asks-only-for-a-guests-order.md)), an ASCII
  capital I folds on every cluster
  ([ADR 0460](adr/0460-an-ascii-capital-i-folds-on-every-cluster.md)), a panel
  may send a product write's `If-Match`
  ([ADR 0461](adr/0461-a-panel-may-name-the-version-it-read.md)), and the
  admin surface counts an IPv6 client by its /64 and refuses an origin no
  browser sends
  ([ADR 0462](adr/0462-the-admin-surface-counts-a-network-and-names-an-origin-a-browser-sends.md)),
  D313–D319.

- **v0.17.0** — a plugin spells the bus's topics and fields with
  `core/events`
  ([ADR 0463](adr/0463-an-in-process-subscriber-spells-a-topic-as-gobit-publishes-it.md)),
  a transfer moves stock between two locations in one write
  ([ADR 0464](adr/0464-a-transfer-moves-both-sides-in-one-write.md)), and the
  faults found by walking the documented first run to a shipped parcel and
  by reading every write route against its read, D322–D327.

- **v0.17.1** — a browser can sign in to the panel and post its forms
  ([ADR 0465](adr/0465-the-panel-sends-its-referrer-to-itself.md), D328).

- **v0.17.2** — the panel's telephone order says when the installation
  names no offline payment method, and a return's row says what its refunds
  gave back (D329, D330).

- **v0.17.3** — the panel's forms that take a stock location offer the open
  ones by name (D332), and `docs/extending.md` names the route that answers
  a key's channels (D331).

**From v0.16.0 Go 1.26.11 is required**, and an `ADMIN_CORS_ALLOWED_ORIGINS`
entry with its scheme's default port or a host outside ASCII stops the
installation at startup (ADR 0462): write `https://panel.example.com`, not
`https://panel.example.com:443`, and an internationalised host as its `xn--`
name. A route quota, the sign-in quota's included, counts an IPv6 client by
its /64, so hosts sharing one /64 share one bucket. Order migration 000047,
customer 000009 and review 000006 replace each module's search document and
rebuild its index without `CONCURRENTLY`, holding off writes to `orders`,
`order_addresses`, `customer` and `reviews` while they build, as v0.15.0's
first build did, so start the upgrade at a quiet hour. A shopper's transfer
request on an order that has a customer, one written before the upgrade
included, is now refused with 409 `order_not_transferable`; an operator moves
such an order at `POST /admin/v1/orders/{id}/transfers` (ADR 0459).

**From v0.17.0 Go 1.26.12 is required.** Inventory migration 000010 widens
the reasons a stock movement may carry with `transfer` as the installation
starts; rolling it back rewrites `transfer` movements as adjustments naming
nothing (ADR 0464). Shipping, delivering and returning a parcel, moving an
invoice's status, updating a shipping option and withdrawing a replacement
now answer the record with the rows `GET` on it answers; a client that read
`items`, `lines` or `rules` as empty from those answers reads them filled.

**From v0.17.1 the panel answers a browser's forms.** Releases from v0.9.0
served the panel with `Referrer-Policy: no-referrer`, under which a browser
posts `Origin: null`, and refused the sign-in with "This request appears to
come from another site". Nothing is to be done but upgrade; a reverse proxy
that rewrites the panel's `Referrer-Policy` back to `no-referrer` brings the
refusal back.

Throughout `0.x`, **breaking changes may arrive in minor versions**: the API
surface is not frozen yet. It freezes with `1.0.0`.
