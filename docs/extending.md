# Extending gobit: plugins, the file provider, the domain events and the customer identity

This document covers the four places where an installation adds behaviour
without changing the core or a module: **plugins**, the **file upload** surface
and its provider, the **domain events** a subscriber can listen to, and the
**customer identity** eight storefront routes now require. It is
for the person who is adding something to gobit rather than operating it — a
payment provider, a search backend, an error reporter, an integration that
reacts to an order.

Three of the four are optional. The fourth is not: an installation that binds no
customer identity loses its address book, so if you are upgrading, read that
section first.

For what the framework does and how it is configured, see the
[README](../README.md); for why the architecture is shaped this way, see
[`docs/mimari.md`](mimari.md).

Two things the README establishes are assumed here. The shell examples reuse
`$TOKEN` (an admin session token) and `$PK` (a publishable key) exactly as the
README's authorization walkthrough produces them, and a variable given on the
command line **overrides** `.env`, which is what makes `PLUGINS=… make run`
work whether or not you have an `.env` file.

This file is in English because ADR 0012 makes language a property of the file
and every new file is English.

---

## Plugins

A plugin is an ordinary Go package; it lives under `plugins/` and imports no
commerce module. It takes its contract from `core/provider` and its
registration point from `core/plugin.Host`. Adding a plugin **changes** neither
the core nor a module: a line is added to the catalog map in `internal/app` and
an installation selects it with `PLUGINS`.

```bash
PLUGINS=payment-stripe STRIPE_API_KEY=sk_test_… make run
```

Installation has two phases: `Install` runs **before** the modules (so that a
module a plugin brings can go through the lifecycle too), and `Start` runs
**after** them (a provider registration only exists once the payment module is
up). An unknown plugin name or a missing setting fails at startup.

A plugin that lives in a module of its own can name the gobit releases it works
with by implementing `core/plugin.CoreRequirement`
([ADR 0224](adr/0224-a-plugin-names-the-releases-it-works-with.md)):

```go
func (p *Plugin) RequiresCore() string { return ">=v0.17.0 <v0.18.0" }
```

`Install` refuses it, before any plugin is set up, when the binary was built
with a release outside the range, and refuses a range it cannot read. Go's
`require` already sets the lowest release; the range adds the highest, which a
release before 1.0.0 may need, since a minor version may break a plugin. A build
that does not stamp its release — `go run`, `go test`, a `replace`, a tree with
uncommitted changes — installs the plugin and logs that the range was not
checked; `core/version.Library` says what a build was stamped with.

The plugins show four different ways of extending:

| Plugin | What it does | Which extension points |
|---|---|---|
| `payment-stripe` | **skeleton** — registration and lifecycle work in full, no Stripe API calls have been made, and every money-moving method returns an explicit "not implemented" error | a MODULE's provider registration |
| `payment-paytr` | **real feature** — takes payments through PayTR's iframe: the storefront opens the payment before the completion and shows the iframe, and PayTR's signed callback records the outcome and reports a payment through `core/plugin`'s `Host.PaymentReports`, which completes the cart on the server (ADR 0438) | a MODULE's provider registration, a module and a migration of its own, a guarded inbound callback, a scheduled job |
| `search-pg` | **real feature** — listens to the product events, keeps a PostgreSQL full-text index fresh, opens the `GET /store/v1/sales-channels/{sales_channel_id}/search` and `POST /admin/v1/search/reindex` endpoints | a module and a migration of its own, an event subscription, routes of its own |
| `error-sentry` | **real feature** — reports server faults to Sentry (or to a Sentry-compatible collector) | a slot the CORE owns; it needs no module at all |
| `error-otlp` | **real feature** — reports the same faults to an OpenTelemetry collector as a LOG RECORD | the same slot, a SECOND implementation |
| `ai-anthropic` | **real feature** — answers a closed question about a piece of text with Anthropic's Messages API | a core-owned slot whose CONSUMER is optional too: installing the plugin is what turns the feature on |

A plugin or a module that binds a route under `/admin/v1` wraps it in
`corehttp.RequireScope` with the privilege its power needs, on the route or on
the group, sub-router or mounted router it is bound in
([ADR 0434](adr/0434-an-admin-route-demands-a-privilege.md)):

```go
h.AddRoutes(func(r chi.Router) {
	r.With(corehttp.RequireScope("loyalty:write")).Post("/admin/v1/loyalty/adjust", adjust)
})
```

The admin ring proves who is calling and nothing more, so an installation does
not start while a route bound under `/admin/v1` demands no privilege; the
refusal, `admin_route_unscoped`, names each such route and the function serving
it. A privilege checked inside the handler does not count. Name it
`<resource>:read` or `<resource>:write`; `admin` covers every one. Nothing
binds under `/admin/ui` but the panel: a screen goes through
`RegisterAdminPage`.

A storefront route that opens to a key its shopper holds in a header, as an
order's routes open to `X-Order-Token`, declares that header in `Setup`
([ADR 0444](adr/0444-a-plugins-storefront-key-is-the-cores-proof.md)):

```go
h.RegisterStoreProofHeader("X-Service-Request-Key")
```

A browser on a `CORS_ALLOWED_ORIGINS` site may then send it, and the store
ring keys its idempotency records on its value, so a recorded answer is
replayed only to a caller presenting the same key. The header keys every
store write that carries it, so a name that is not a header field name, or one
the core reads (`X-Request-Id`, `X-Order-Token`, the trace context and the
like), stops the installation with the plugin's name.

A plugin puts a per-client quota on routes, its own or the core's, by
declaring it in `Setup`
([ADR 0452](adr/0452-a-route-takes-a-quota-and-signing-in-has-one.md)):

```go
h.RegisterRouteQuota(coreplugin.RouteQuota{
	Name:   "acme.returns",
	Routes: []string{"POST /store/v1/orders/{id}/returns"},
	Limit:  5,
	Window: time.Minute,
})
```

Each route is its method and its pattern as `/openapi.json` prints it, and the
routes of one quota share one count. The guard stack counts it after the
whole-API limit and before identity, keyed by the client as that limit is and
on the same backend, and answers a spent one 429 `rate_limited` with
`Retry-After`. Two quotas on a route are both spent. Prefix the name with the
plugin's: a name another quota has, `admin-sign-in` among them, a catch-all, a
limit or window that is not positive, and a route nothing binds once every
route is bound stop the installation (`route_quota_invalid`), so a route
renamed under the quota cannot leave it counting nothing.

gobit binds `/admin/v1`, `/admin/ui` and their catch-alls itself, so routes at
the root, a page router like `/{category}/{product}` or a single-page app on
`/*`, keep their own paths and answer none under those prefixes; neither does
a router's not-found handler. Mount a router at its own path, not on a prefix
or above one with routes under it, and spell a pattern without
percent-encoding: the installation refuses those.

There is no slot for an outside analytics product (ADR 0390): no module or core
function would call one. A plugin reaches such a product by subscribing to the
topics it reports, with a record keyed on the event id, or an operator registers
a `webhook-out` receiver.

### Error reporting (`error-sentry`, `error-otlp`)

```bash
PLUGINS=error-sentry SENTRY_DSN=https://abc123@sentry.example.com/42 make run

# or the second implementation of the same slot:
PLUGINS=error-otlp OTLP_LOGS_ENDPOINT=http://localhost:4318/v1/logs make run
```

The two fill the **SAME slot** (the core holds one reporter), so one of them is
chosen. The reason the second implementation exists is an experiment:
[ADR 0014](adr/0014-error-reporting.md) said "only a second implementation can
show whether the contract has the right shape", and `error-otlp` tested that by
picking the model furthest from Sentry's — the OpenTelemetry log model has no
"issue", no grouping key, everything is an attribute.

The outcome is written down in the ADR; two of its sentences land here as well:
NO field was added to `ErrorEvent`, and the fingerprint, which is a FIELD in
Sentry, became a CONVENTION here — the error code goes into the
`exception.type` attribute and a collector that has never heard of gobit still
groups the faults correctly. **The code is enough for a collector that groups
by type; no stack trace is needed.**

What feeds the report is the **log**: `corehttp.WriteError` already writes an
ERROR line for every server fault and `Recoverer` does the same for every panic,
so wrapping the log handler closes all three doors at once and adds no
obligation to the code that produces the fault. A call that can be forgotten is
a fault nobody hears about.

**The core decides what goes into a report**
([ADR 0014](adr/0014-error-reporting.md)), not the plugin:

- The reporter **never sees the error itself**. `provider.ErrorEvent` carries
  only strings. A reporter that was handed the real error could walk the chain
  and send everything it found there — a connection string, a bound query
  parameter; what it cannot get it cannot send.
- Attributes pass through an **allowlist**, and the **names** of the dropped
  keys are still carried. The default list holds **no business identifier at
  all** (`user_id`, `cart_id`, `order_id`…): a report is a copy that leaves the
  building.
- Only two things come out of free text and both have a written guarantee: the
  log message (an invariant in gobit's own source) and `errors.Error.Message`
  (whose godoc says it "must contain no sensitive data"). The wrapped chain
  underneath stays in the process.
- The grouping key is the **error code**, not the stack trace: a stack shifts
  when a function is renamed and the same fault then looks like a brand-new
  record.
- At most three reports per code per minute; the suppressed count is carried on
  the next report. An outage does not produce one fault, it produces all of them
  at once.
- The log is written **first**: a collector in another data centre must not be
  able to cost the operator a log line.

### Answering a closed question about text (`ai-anthropic`)

```bash
PLUGINS=ai-anthropic \
  ANTHROPIC_API_KEY=sk-ant-... \
  ANTHROPIC_MODEL=claude-haiku-4-5-20251001 make run
```

The contract is `provider.Classifier`: a caller supplies a question, a text and a
CLOSED set of labels, and gets back one of those labels, a reason and the model
that answered. A free-text contract was refused — every caller would invent its
own parsing and each parser would break separately the day a model phrased
itself differently (ADR 0072).

**Installing the plugin is what turns the feature on, and that is the fourth
extension shape.** The other core-owned slot, the error reporter, is asked for by
the core on every request; this one is asked for by a scheduled job that
registers itself ONLY when the slot is filled. So an installation that does not
name this plugin runs a tree in which no model is called and no job appears in
`gobit jobs` — and one that names it without the review module fails at startup
rather than running a model with nothing to ask about.

The one consumer in the box is `internal/jobs/reviewsuggest`: every quarter of an
hour it asks about the reviews waiting for a moderator and stores what the model
said as a PROPOSAL beside each one (ADR 0071). It approves nothing. The operator
still decides, and the panel's moderation queue can be narrowed by what the model
proposed (ADR 0073).

> **What leaves the installation:** the text of a customer's review. Not their
> name — the job does not send it — but a review is free text a member of the
> public wrote. Naming this plugin makes whoever runs the installation
> responsible for a SUB-PROCESSOR they did not have before, and gobit cannot make
> that decision for a data controller (ADR 0029).

gobit claims no accuracy for any model and ships no threshold: measuring one
needs a corpus of reviews an operator has already decided about. That corpus
accumulates on its own — a proposal is not cleared when the decision is made —
and `GET /admin/v1/reviews/suggestion-agreement` reads it back as two counts per
model, never as a percentage (ADR 0074).

### Search (`search-pg`)

```bash
PLUGINS=search-pg make run

# The catalog that existed BEFORE the plugin was installed is not in the index:
# a one-off reindex. (From then on the events keep it fresh by themselves.)
curl -s -X POST localhost:9000/admin/v1/search/reindex -H "Authorization: Bearer $TOKEN"
# {"data":{"indexed":1,"removed":0,"pages":1}}

# The sales channel is a PATH SEGMENT (ADR 0044): search is scoped to the ONE
# channel the URL names, and that channel has to be one the publishable key is
# bound to -- a key naming a channel it does not hold gets a 403, not an empty
# page. $SC is the channel id; the key's channels come back from
# GET /admin/v1/api-keys/{id}/sales-channels.
curl -s "localhost:9000/store/v1/sales-channels/$SC/search?q=t-shirt" -H "x-publishable-api-key: $PK"
```

The index is refreshed **by events** (`product.created` / `product.updated` /
`product.deleted`), so a product added while the plugin is running enters search
by itself. Reindexing is only needed for the period the plugin **did not see**:
products created in an installation that was started without the plugin
otherwise never appear in search at all, and the endpoint reports that not with
an error but with an **empty result**.

The search engine is deliberately **not an external service**: PostgreSQL
full-text search gives a real feature without bringing in a new dependency and a
new compose service; thanks to the plugin boundary, moving to
Meilisearch/OpenSearch later changes nothing anywhere else.

> **Search is not a bypass of the channel filter.** The catalog rule in
> [`docs/security.md`](security.md) — a product with no sales-channel assignment
> is visible in every channel, one with an assignment only in the channels it is
> assigned to — is authorization, not a display preference, and it lives in one
> place. The plugin indexes product *identifiers* only; the records are fetched
> by `product.interop` and the visibility rule stays in that one place. Repeating
> the rule inside the plugin would mean the storefront and search silently
> diverging the day one of them changed.

---

### A shipping carrier

A carrier plugin implements `provider.FulfillmentProvider`. It is handed the
order's shipping address in `CreateFulfillmentInput.Destination` for the label
([ADR 0194](adr/0194-a-carrier-is-told-where-a-parcel-goes.md)), and must not
return it in `Fulfillment.Data`: the parcel stores that data and is not erased
with the person. Check it with `core/providertest`, against a stub of the
carrier's API or its sandbox, since the rules are read off a shipment it opens
([ADR 0202](adr/0202-the-kit-checks-a-shipping-provider.md)):

```go
func TestCompliance(t *testing.T) {
	providertest.Fulfillment(t, newCarrier(stub.URL),
		provider.CreateFulfillmentInput{Reference: "ful_1", OptionID: "so_1"})
}
```

It reports the destination found in the returned data, a second shipment for a
repeated idempotency key, and a second cancel that fails.

A provider that prices the goods reads `QuoteInput.Cart`
([ADR 0445](adr/0445-a-quote-names-the-cart-it-prices.md)): the cart's id,
currency and traveling lines, each with its variant, product, quantity, unit
price, subtotal after discount, the variant's weight and the product's weight
and box as the catalog records them, zero where it records none. gobit picks
no measure for another and derives no desi. The cart is nil on the
eligibility lists, which take their facts from the caller, on an order's
delivery change and when the cart's goods could not be read; refuse it there,
and the option drops out of that list while the flat ones stay. The cart's id
is its access (ADR 0439): keep it out of what the provider logs and returns.

### Pushing to a customer's devices (`web-push`)

A module or a plugin installed beside `web-push` pushes through the plugin
rather than its table ([ADR 0446](adr/0446-a-plugin-pushes-to-a-customers-devices-through-web-push.md)):

```go
pusher, err := container.Resolve[*webpush.Pusher](c, webpush.ServiceName)
result, err := pusher.PushToCustomers(ctx, customerIDs, webpush.Push{
	Template: "order.shipped", Data: map[string]string{"order_id": id}, Tag: "order-" + id,
})
```

A `Template` names a file in `WEBPUSH_TEMPLATE_DIR`, rendered in each device's
locale, then its language, then the default; without one, `Title` and `Body`
are the message. The plugin's key, endpoint rule (ADR 0440) and removal of
devices that can never be reached apply, and only devices bound to a named
customer are pushed to. A push it cannot render is an error before a device is
read; the rest is counts. Resolve it on first use, and ask `Has` first where
the plugin may not be installed.

### Sending one message (`NotificationSender`)

A message carrying a secret, or meant for one person, does not go on the bus.
A module or a plugin sends it through the notification module's one-message
surface ([ADR 0447](adr/0447-a-module-sends-one-message-through-a-published-name.md)):

```go
sender, err := container.Resolve[plugin.NotificationSender](c, plugin.NotificationSenderName)
err = sender.Send(ctx, "shop.password_reset", provider.ChannelEmail, resetID, email, data)
```

`(template, reference)` is the idempotency key, so the reference names the
caller's own record; the provider needs a copy for the template.

## File upload

`POST /admin/v1/uploads` (multipart) takes an image and returns an address that
can be fetched; that address plugs straight into the existing product-image
flow.

This is the only place where **arbitrary bytes** are accepted from the client,
and the rules are structural:

- **The storage key is generated.** The client's file name enters no path
  expression, which means path traversal (`../`) is *impossible* — solving it by
  "sanitizing" would have meant deciding again on every new encoding trick.
- **The content type is not asked of the client**, it is detected from the
  content. The client's `Content-Type` is a claim; an allowlist that trusts it
  filters nothing.
- **An allowlist, not a denylist.** The default is the common image types only,
  and SVG is **absent**: an SVG is a document, it carries script, and served
  from the same origin it becomes stored XSS. Writing a type that runs in the
  browser, such as `text/html`, into the configuration is **rejected** as well —
  `nosniff` does not stop it, because the response really is of that type.
- On serving, `Content-Type` is written from the **stored** type and `nosniff`
  is present on every response.

The serving endpoint has no identity (an `<img>` in a storefront cannot send a
header) but it is **not without a quota**: identity and quota are separate
decisions, and the surface table in [`docs/security.md`](security.md) — the one
this endpoint's own row sits in — is where that split is drawn for every surface.

> The default `local` provider writes to disk and the root directory must be
> **durable**. A relative root is right for local development; in a shared
> environment it lands on the container's non-durable layer and the images are
> gone on the next deployment — the address on the product record stays where it
> is, so with no error in sight every image returns 404. A warning is logged at
> startup.
>
> **Being absolute is not enough.** `FILE_ROOT=/tmp/gobit-uploads` is absolute,
> it passes the "do not give a relative path" advice, and it still disappears:
> `/tmp`, `/var/tmp`, `/dev/shm` and whatever `TMPDIR` points at are cleaned by
> the operating system, and on most distributions they are tmpfs, so they do not
> even wait for a restart. The warning counts these roots too; the criterion is
> not "is it independent of the working directory" but **"is it still there when
> the process restarts"**.

---

## Domain events

Modules publish their own domain events to the event bus; subscribers (plugins,
integrations) listen to them. Which backend carries them is chosen by
`EVENT_BUS=inmemory|redis`, and the difference between the two is what the
second rule below is about.

Today there are ten subscribers: the search plugin `search-pg` (`product.*`),
the notification module (`order.placed` and `order.completed`, ADR 0386), the
browser push plugin `web-push`
(`order.placed`), the **order module** itself (`payment.captured`,
`payment.refunded`), the **payment module** (`order.canceled`, ADR 0288), the
**gift card sale flow** (`payment.captured`, ADR 0210), the **cancellation
flow** (`order.line_canceled`, `fulfillment.canceled`, `fulfillment.returned`,
ADR 0134, 0139 and 0423), the
**return flow** (`fulfillment.canceled`, ADR 0239), the analytics plugin
`analytics` (`cart.created`, `cart.completed`, `order.placed`, ADR 0153) and the
outbound webhook plugin `webhook-out` (every topic below; a receiver narrows
them by topic, filter and field, ADR 0218).

The order and payment modules subscribe to each other for the reason a plugin
would not do. Money moved by the payment module's own routes has no flow on its
path, so nothing else could tell the order (ADR 0121); an order canceled by the
shop or by the checkout's compensation has no flow on its path that holds its
payment (ADR 0288).

Archiving an order publishes nothing, and neither do a parcel's collection, a
return's receipt, or the claim, exchange and replacement transitions: a topic
arrives with the first subscriber inside gobit that acts on it, or with an
outside consumer's report decided in a record, which the arch gate's
`subscriberlessPublications` names (ADR 0063, ADR 0386, ADR 0437). A parcel's
delivery, a return's opening and withdrawal, a back-in-stock alert
(ADR 0448) and an order's transfer (ADR 0450) are of the second kind: nothing
inside gobit subscribes to them, `webhook-out` carries them, and a plugin hears
them with `Host.Subscribe`.
A plugin spells every topic and field below with `core/events`
([ADR 0463](adr/0463-an-in-process-subscriber-spells-a-topic-as-gobit-publishes-it.md)),
`events.OrderPlaced` and `events.FieldOrderID`, so a rename is a compile
error rather than a subscription that stops hearing.
`fulfillment.returned` is the carrier bringing a parcel back undelivered;
`order.return_*` is the customer's return record. There is no transition hook
beside the bus.

| Event | Payload |
|---|---|
| `order.placed` | `order_id`, `display_id`, `status`, `region_id`, `customer_id`, `currency_code`, `total`, `item_count`, `placed_at` |
| `order.line_canceled` | `order_id`, `order_line_item_id`, `variant_id`, `cancellation_id`, `canceled_quantity`, `canceled_before`, `bought_quantity`, `canceled_at` |
| `order.canceled` | `order_id`, `canceled_at` |
| `order.completed` | `order_id`, `completed_at` |
| `product.created` / `product.updated` | `product_id`, `status` |
| `product.deleted` | `product_id` |
| `payment.captured` / `payment.refunded` | `payment_collection_id`, `occurred_at` |
| `fulfillment.canceled` | `fulfillment_id`, `reference`, `return_id` (empty for a parcel that went out), `canceled_at` |
| `fulfillment.returned` | `fulfillment_id`, `reference`, `return_id` (empty for a parcel that went out), `returned_at` |
| `fulfillment.delivered` | `fulfillment_id`, `reference`, `return_id` (empty for a parcel that went out), `delivered_at` |
| `order.return_opened` | `order_id`, `return_id`, `opened_at` |
| `order.return_canceled` | `order_id`, `return_id`, `canceled_at` |
| `order.transferred` | `order_id`, `transfer_id`, `transferred_at` |
| `cart.created` / `cart.completed` | `cart_id`, `region_id`, `currency_code`, `occurred_at` |
| `wishlist.back_in_stock` | `customer_id`, `variant_id`, `product_id`, `armed_at` |

`plugins/webhookout` lists the same fields, `customer_id` and `cart_id`
withheld, as `TopicFields`; a cart event's id names its cart by a digest rather
than by the id, which is the cart's access ([ADR 0439](adr/0439-an-id-gobit-hands-out-opens-nothing-at-the-storefront.md)). Its census reads
the fields out of the publishers, so a receiver's
filter or field list can name only a field the topic carries. This table is
held to the same census (`TestTheEventTableIsThePublishedPayloads`), so a field
a publisher gains without a row saying so fails the build.

**Receiving a webhook.** Where `webhook-out` is installed, the served
`/openapi.json` describes each forwarded topic under `webhooks` — its five
`X-Gobit-*` headers, the envelope and the fields its `data` may carry — and
asks for no key. A receiver in Go verifies a delivery with
`webhook.VerifySignature` and decodes it into `webhook.Delivery`, both in the
published `core/webhook`, whose package documentation is the signing rule for a
receiver written in any other language (ADR 0435).

`placed_at` is a timestamp, but it too is a string: the moment the order was
placed, converted to UTC and formatted with `time.RFC3339Nano`
(`EventFieldPlacedAt`). `occurred_at`, `canceled_at`, `completed_at`,
`returned_at`, `delivered_at`, `opened_at` and `transferred_at` are the same
shape. Every
moment is the one its record stores, so it equals what the record's read
returns, to the microsecond.

The payment events carry **no amount**, and it is worth saying why the narrow
rule below is not the whole reason. A refund is deliberately not idempotent, so
a figure in the payload would be an INCREMENT; delivery is at least once, and a
redelivered increment reports a total that never happened. What a subscriber
wants is the cumulative figure, and the only place that is always current is the
collection.

Two rules are binding:

- **The payload is NARROW.** Putting every field a subscriber might need into
  the event turns the event into a second copy of the record, and the two
  representations diverge. The subscriber holds an identifier; it can read the
  record.
- **All values are strings**, the numeric ones too. The Redis backend writes
  `Data` as JSON; since JSON has a single number type, a field put in as an
  `int64` reaches the subscriber as a `float64` — the same subscriber would work
  in development and **fall over in production**, and money would travel over a
  float on top of that. The type is `string` itself, not one declared over it,
  which the in-memory bus hands a subscriber's `.(string)` as it is.
  `TestEveryPayloadValueIsAString` holds the publisher of every topic in the
  table above to it, by type.

The gift card sale flow issues the cards an order sold once its collection is
fully captured, and mails each code through the notification module with the
template `gift_card.issued`, whose data is `code`, `amount` (minor units),
`currency_code`, `order_id` and `expires_at` (RFC 3339, empty for a card that
never expires; ADR 0214). A notification provider has to know that
template to deliver the code; the code is in no other record. The capture's
delivery is not the only way in: the `gift-card-sweep` job issues, every five
minutes, the cards that the paid orders of the last week sold and no delivery
issued, and mails them the same way (ADR 0212).

The stock alert flow mails a customer once, at the address on their own record,
when a variant they marked on their wishlist is back in stock, with the template
`wishlist.back_in_stock`, whose data is `variant_id`, `variant_title`,
`product_id`, `product_title` and `product_handle` (ADR 0215), and publishes
the event of the same name once the mail is handed over, before it clears the
mark; a pass that stops between the two publishes it again under the same id
(ADR 0448). It mails once
more, with the template `wishlist.price_drop`, when a variant whose price the
customer marked in a region is quoted below the price recorded at the mark; the
data adds `currency_code`, `previous_amount` and `amount`, both amounts in
minor units (ADR 0216). The `stock-alert` job runs it every five minutes.

An order changes hands (ADR 0450). `order.transferred` is published once per
order that moved — the order and every order that adds to it — and carries
no customer: a subscriber that keeps a copy of an order's customer reads the
order again, which is the truth when two transfers arrive out of order. A
shopper asks only for a guest's order, at most three times in seven days, and
an operator moves a customer's (ADR 0459). A
shopper's request is mailed through the notification module, not the bus,
because the mail carries a secret: the template `order.transfer_requested`
goes to the order's own address, and its data is `order_id`, `display_id`,
`transfer_id`, `transfer_token` (the only copy of the token that answers the
request; the storefront sends it back in the body of
`POST /store/v1/order-transfers/{transferId}/accept` or `/decline`) and
`expires_at` (RFC 3339, seven days after the request). A provider without
the template fails the send, and the request is withdrawn and answered 503,
so an installation that offers transfers writes the template first.

**Notification** listens to `order.placed` and sends the order confirmation, and
to `order.completed` and sends the completion notice (ADR 0386), through the
selected `NotificationProvider`. The recipient address is read **from the order
record, not from the event** (`order.interop`), because personal data is not put
into a durable stream. The default provider is `log` and it really does not
send — it says so plainly at WARN level; real delivery is a plugin's job
(`Host.RegisterNotificationProvider`). A provider that refuses a template it has
no copy for should also implement the optional `provider.TemplateHolder`
(`HoldsTemplate(name string) bool`): the completion notice is not asked of a
provider that answers false, and a provider without the method is asked for
every template, so a refusing one turns each completed order into a failed
delivery and two retries. The confirmation is asked of every provider.

> If a handler returns an error the bus calls it **twice more** within a second
> and a quarter, and then logs the error and considers the event **handled**
> ([ADR 0240](adr/0240-a-failing-handler-is-called-again.md)). Return an error
> for a fault that may pass and nil for one that never will; a handler must be
> idempotent, since the second call may follow a first that did part of the work.
> An outbox event reaches every handler twice under one id, once from the publish
> after the commit and once from the relay; a handler that acts on the outside
> world keeps a record keyed on that id or on the record the event names, as
> `analytics`, `webhook-out`, `web-push` and the notification module do.

---

## The customer identity

This is the one entry in this document that is **not optional**. Since
[ADR 0043](adr/0043-gobit-requires-an-identity-it-still-does-not-issue.md) and
[ADR 0057](adr/0057-one-comparison-holds-the-storefront-customer-claim.md),
fifteen storefront routes ask whether the caller is the customer the request
names:

| Route | |
|---|---|
| `GET` / `PUT /store/v1/customers/{id}` | the profile |
| `GET` / `POST /store/v1/customers/{id}/addresses` | the address book |
| `PUT` / `DELETE /store/v1/customers/{id}/addresses/{address_id}` | |
| `POST /store/v1/customers/{id}/addresses/{address_id}/default-shipping` | |
| `POST /store/v1/customers/{id}/addresses/{address_id}/default-billing` | |
| `GET /store/v1/customers/{id}/wishlist` | the wishlist |
| `PUT` / `DELETE /store/v1/customers/{id}/wishlist/{variant_id}` | |
| `GET /store/v1/b2b/customers/{customer_id}/company` | the employer |
| `GET /store/v1/b2b/customers/{customer_id}/employee` | the spending limit |
| `POST /store/v1/carts` | only when the body carries a `customer_id` |
| `POST /store/v1/carts/{id}` | only when the body carries a `customer_id` |

The last two are the difference between a surface and a claim. A cart body that
names nobody opens a **guest** cart and is never asked for a proof, in an
installation that has bound an identity or one that has not — the guest path is
what the storefront is for. Naming a customer is what puts the burden of proof
on the claim.

A plugin's route asks the same question through the same comparison: the
`web-push` plugin's `POST /store/v1/webpush/subscribe`, when its body carries a
`customer_id`, binds the device only to the customer your identity proves
([ADR 0440](adr/0440-a-push-device-is-a-push-services-and-its-customers.md)).

All fifteen refuse when you have bound nothing, and four of them did not until
ADR 0125: b2b's two reads and the two cart bodies served the claim unchecked, so
an installation that bound no verifier kept them working with the claim in them
BELIEVED. That is a setting now rather than a default —
`STOREFRONT_TRUST_UNVERIFIED_CUSTOMER_CLAIM=true` brings the old answer back for
an installation that wants it. Either way, a body naming nobody opens a guest
cart and is never asked.

**gobit does not answer that question and will not.** It holds no proof about
the person behind a storefront request: no customer session, no cookie, no
signing key, no rotation policy for a storefront it does not serve
([ADR 0008](adr/0008-musteri-kimligi-guven-siniri.md), which stands). What it
publishes is the shape of your answer — `corehttp.Identity`, one method, every
type in the signature from the standard library so that a type declared in
**your** module can implement it:

```go
// CustomerID returns the customer identifier the request PROVES.
CustomerID(r *http.Request) (string, error)
```

Write it against `core/identitytest` (ADR 0126). One call from an ordinary test
holds the four rules that need no key, no store and no upstream:

```go
func TestCompliance(t *testing.T) { identitytest.Contract(t, mySessions) }
```

It refuses the implementation a first attempt reaches for — read the claim, hand
it back — and if your proof really does arrive in a header your gateway strips,
implement `identitytest.UpstreamTrust` and name it. It opens no signature: a
green run says the shape is not wrong, not that the scheme is sound.

You bind it from an ordinary module, in the container, under the core's own
name. There is no ordering requirement: the customer module resolves the name on
the FIRST storefront request, so your module may be added last.

```go
func (m *SessionModule) Register(ctx context.Context, c *container.Container) error {
	return c.Provide(corehttp.IdentityName, mySessions{})
}
```

Use the constant rather than the literal `"core.identity"`. It is published for
the same reason `core/plugin`'s `CallbacksName` is: the two sides of the name are
two string literals that no compiler compares, and a constant turns a rename into
a build failure instead of a storefront that refuses everything for no stated
reason.

What the routes answer:

| Situation | Answer |
|---|---|
| nothing registered under `corehttp.IdentityName` | `401 identity_not_bound` on the **eight customer routes**, until you bind one. The b2b and cart rows answer as they did before ADR 0057 — the claim is believed — and each module logs a WARN saying so. A guest cart still opens either way |
| your implementation returns an error | **your** error, unwrapped: an expired session `401`, a suspended account `403`, an unreachable provider `503`, an untyped error `500`. You choose the status by choosing the error's kind |
| your implementation returns `"", nil` | `500 identity_unproven` — that pair cannot be told apart from a proof of the empty customer, so it is refused rather than believed |
| what it proves ≠ what the request names | `403 identity_mismatch`. Not a `404`: the caller supplied the identifier, so there is no existence to hide |
| they agree | the request is served, for the PROVEN identifier |

One comparison produces all of them — `corehttp.ProvenCustomer` — and the three
modules call it rather than each holding a copy. A copied authorization rule
keeps answering after one copy drifts.

On the customer and b2b routes the check runs **before the body is decoded**, so
a refused request whose JSON is also malformed still answers the refusal rather
than `422`. On the cart it runs immediately after, because the claim it is about
is a field IN that body.

**Your implementation may not read the body.** The request is handed over whole
so you can read a cookie, a header or the context; consuming the body would take
it away from the handler that is about to decode it — and on the cart it would
take away the very field being checked.

**gobit still verifies nothing.** An implementation that hands the claimed
identifier straight back satisfies the interface, proves nothing, and the
framework cannot tell. What it refuses everywhere is to proceed when your
verifier CONTRADICTS the request. What is still open is written in
[`docs/known-limits.md`](known-limits.md): a shopper can always decline to name
a customer at all, and until you bind a verifier the b2b storefront and the
cart believe whoever they are told.
