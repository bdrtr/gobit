# ADR 0464 — A transfer moves both sides in one write

**Summary:** `POST /admin/v1/inventory-items/{id}/transfers` moves units from one location's level to another's in one transaction, and the ledger records it as two `transfer` rows naming one transfer id.
It costs an eighth movement reason and a migration, and buys an operator a move that cannot be left half done.

- **Status:** Accepted
- **Date:** 2026-11-14

## Context

depremtek's marketplace plugin moves stock between two stock locations as
two calls to `POST /admin/v1/inventory-items/{id}/levels/{location_id}/adjust`,
out of one and into the other, because gobit has no move that is both.
Between the two calls the units are counted nowhere or twice, and when the
second call fails and the first cannot be put back, the plugin leaves its
record "stranded" for an operator to correct by hand. One physical move is
two independent writes, and the ledger reads it as two corrections.

## Decision

`Service.TransferInventory` moves a positive quantity of an item between two
open locations whose levels both exist, writing both levels through
`writeQuantities` in one transaction, after locking the locations, the item
(shared) and the two levels, each pair in location id order. Each half
appends a `transfer` movement whose `reference` is one `invtrf_` id, and
the route `POST /admin/v1/inventory-items/{id}/transfers` answers that id
and both levels under the scope an adjustment asks for.

## Consequences

- The source keeps stocked >= reserved, as an adjustment does, and a move it cannot cover answers 409 `inventory_insufficient_stock` with neither level changed.
- The destination's raise is an ordinary raise: a claim waiting there is filled in the same write (ADR 0392), and the level answered is the one after the fill.
- Two transfers in opposite directions over one pair lock in one order and both finish; locking in argument order deadlocks them, which the integration test forces.
- Both levels have to exist, the rule the adjust route keeps, so the item lock stays shared; a location that never held the item takes a count of zero first.
- `transfer` is the fourth reason with an admin request behind it and the fourth that carries a reference; migration 000010 widens `inventory_movements_reason_valid` and requires the reference.
- Rolling 000010 back rewrites each `transfer` row as an `adjustment` naming nothing, as 000009's reverse does with a supplier receipt: each row's arithmetic survives and the pairing is lost.
- A transfer has no table, status or undo; reversing one is a second transfer the other way.
- depremtek replaces its two adjustments with one call once it takes the release that carries the route.

## Rejected

- Opening a missing destination level, as a supplier receipt does: it needs the item locked exclusively, which serializes every transfer of the item behind its reservations.
- A `transfers` table with its own status: the two ledger rows and their shared reference already say everything the move did.
- One ledger row naming both locations: every reader and index of the ledger is per location, and the row would explain two counts at once.
- Locking the levels in argument order: two opposite transfers would each hold the level the other waits for.
- Two reasons, `transfer_out` and `transfer_in`: the sign of the delta already says which side a row is.
