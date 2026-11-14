package models

// This file is English because ADR 0012 makes language a property of the FILE
// and every new file is English; models.go next to it is already English too.

import (
	"errors"
	"time"

	"github.com/bdrtr/gobit/internal/core/page"
)

// MovementReason is why the physical count changed.
//
// # It is also the answer to "who"
//
// The ledger carries no actor column, and this is the field that stands in its
// place. Four of the reasons come from an admin request, which `audit_log`
// already records together with the caller; the rest come from a flow with no
// person behind it. So a reader who wants a name knows from the reason
// whether there is one to look for and where — which is more than a nullable
// actor column could say, because half its rows would hold an identifier nobody
// issued (ADR 0056) and the other half nothing at all.
//
// The set is CLOSED, in this type and in the schema's CHECK. An open string
// would let a caller write its own vocabulary into the one column an operator
// reads the table by.
type MovementReason string

// The reasons a physical count changes. Each names both what happened to the
// goods and, by that, the surface it came from.
const (
	// MovementStockCount is an operator writing the count they measured, which
	// the service does in SetInventoryLevel. The delta is the difference their
	// number made, in either direction.
	MovementStockCount MovementReason = "stock_count"
	// MovementAdjustment is an operator moving the count by a delta they chose,
	// which is AdjustInventory reached from the admin API: breakage or a
	// correction. A move between locations is a MovementTransfer (ADR 0464).
	MovementAdjustment MovementReason = "adjustment"
	// MovementSale is a confirmed reservation, either ConfirmReservation called
	// by the checkout saga or the fill of a backordered line's claim (ADR 0392):
	// the promised units left the count for good. It names a reservation, as a
	// replacement does, and its delta is always negative.
	MovementSale MovementReason = "sale"
	// MovementReturnRestock is goods arriving back at a location, which the
	// cross-module surface calls Restock. It is an addition rather than the
	// undoing of a hold — a confirmed reservation cannot be released — and its
	// delta is always positive.
	MovementReturnRestock MovementReason = "return_restock"
	// MovementReplacement is a confirmed reservation whose goods were sent to
	// settle a claim: the units left the count and nobody paid for them. It
	// names a reservation and deducts, exactly like a sale, and it is a reason
	// of its own because an operator reading the ledger to explain a month's
	// stock is asking which of the two it was.
	MovementReplacement MovementReason = "replacement"
	// MovementCancellation is stock coming back from units that were deducted
	// and will never leave: a line canceled after the checkout confirmed its
	// reservation. It names no reservation — that one was consumed — and its
	// delta is always positive.
	//
	// It is a reason of its own rather than a positive adjustment because the
	// ledger's whole point is that the arithmetic and the FACT are different
	// things: an operator reading 'adjustment' sees a warehouse correction and
	// one reading 'return_restock' sees goods a customer sent back, and neither
	// happened here — nobody counted anything and nothing arrived.
	MovementCancellation MovementReason = "cancellation"
	// MovementSupplierReceipt is goods a supplier delivered, received through
	// the expected supplier receipt they close (ADR 0399); it names that
	// receipt, and its delta is always positive.
	MovementSupplierReceipt MovementReason = "supplier_receipt"
	// MovementTransfer is units an operator moved from one of the shop's
	// locations to another, which the service's TransferInventory writes as TWO rows
	// in one transaction: the source's negative delta and the destination's
	// positive one, both naming the same transfer id as their reference
	// (ADR 0464). Neither row is an arrival or a correction; the pair is one
	// physical move, and the reference is how a reader puts it back together.
	MovementTransfer MovementReason = "transfer"
)

// ErrMovementAlreadyRecorded says the units an act puts back are already back.
//
// It is not a failure: a cancellation arrives on the event bus, which delivers
// at least once, and a replacement can be recalled twice; adding stock is not
// idempotent, so the second act writes nothing and says so. No index answers
// it (migration 000007): a line's write-off reads the sum it put back under the
// level lock (ADR 0142), and a replacement recall asks for its cancellation
// under the reservation's lock (ADR 0239).
var ErrMovementAlreadyRecorded = errors.New(
	"inventory: that movement is already in the ledger")

// Valid reports whether the reason is a defined value.
func (r MovementReason) Valid() bool {
	switch r {
	case MovementStockCount, MovementAdjustment, MovementSale, MovementReturnRestock,
		MovementReplacement, MovementCancellation, MovementSupplierReceipt, MovementTransfer:
		return true
	default:
		return false
	}
}

// CarriesAReference reports whether the reason names what the movement was FOR.
//
// A sale points at the order whose checkout deducted the units; a
// cancellation at the act that put them back -- the order's cancellation or the
// canceled parcel for a written-off line, and the replacement's reservation for
// a recalled replacement (ADR 0239); and a supplier receipt at the expected
// receipt it closes; and a transfer at the transfer whose other half is the
// second row naming it (ADR 0464). The other four point at nothing:
// an operator's count, an operator's correction, goods arriving back, and a
// replacement leaving are all facts about the warehouse rather than about a
// record somewhere else.
//
// The pairing is checked when a movement is written, the way the reservation's is,
// because a reference on the wrong reason is a column an operator would read as
// meaning something.
func (r MovementReason) CarriesAReference() bool {
	return r == MovementSale || r == MovementCancellation || r == MovementSupplierReceipt ||
		r == MovementTransfer
}

// String returns the text representation of the reason.
func (r MovementReason) String() string { return string(r) }

// LeavesAgainstAPromise reports whether units of this reason left the warehouse
// against a reservation, which is to say whether the movement NAMES one.
//
// The schema states the same thing as an equivalence, and this is the Go side
// of it. It is a method rather than a comparison written twice: the set grew
// once already — a replacement leaves against a promise exactly as a sale does
// — and the next reason that joins it would otherwise have to be remembered in
// two places.
func (r MovementReason) LeavesAgainstAPromise() bool {
	return r == MovementSale || r == MovementReplacement
}

// FromAdminRequest reports whether a movement of this reason was produced by an
// admin request, which is to say whether `audit_log` holds a caller for it.
//
// It exists so the mapping is written ONCE. The reader publishes it as a field,
// and an operator reading a movement should not have to remember which of eight
// reasons has a person behind it.
func (r MovementReason) FromAdminRequest() bool {
	return r == MovementStockCount || r == MovementAdjustment || r == MovementSupplierReceipt ||
		r == MovementTransfer
}

// Movement is one change to the physical count of an item at a location.
//
// # What it explains, and what it does not
//
// It explains [InventoryLevel.StockedQuantity] and nothing else. A RESERVATION
// IS NOT A MOVEMENT: reserving and releasing change what is AVAILABLE, not what
// is present, and [Reservation] is already that record with its own lifecycle.
// Only the confirm produces a Movement, because only the confirm takes units
// out of the physical count.
//
// # The ledger does not begin where the stock did
//
// It begins where the table did. No opening balance was written for the stock
// that existed before the ledger, so the deltas DO NOT SUM to
// [InventoryLevel.StockedQuantity] — [Movement.StockedAfter] is what makes that
// harmless, since the oldest movement of an item names the balance the ledger
// inherited as StockedAfter minus Delta.
type Movement struct {
	// ID is the "invmov_" prefixed, time-sortable id.
	ID string
	// InventoryItemID and LocationID are the item and the place whose count
	// changed.
	InventoryItemID string
	LocationID      string
	// ReservationID is the promise the units left against. It is set on a
	// [MovementSale] and a [MovementReplacement] and empty on every other
	// reason, which the schema states as an equivalence rather than as an
	// option: units that leave against a promise NAME the promise.
	ReservationID string
	// Reason is why the count changed.
	Reason MovementReason
	// Reference is what the movement was FOR, when its reason has something to
	// point at: the order for a sale; for a cancellation, the act that put the
	// units back -- the order's cancellation or the canceled parcel of a
	// written-off line, or the reservation of a recalled replacement (ADR 0239);
	// the supplier receipt for a supplier receipt; for a transfer, the transfer
	// id its two rows share (ADR 0464).
	//
	// Empty for every other reason. Two things rest on it — a sale's reference is
	// how a later cancellation finds the LOCATION its units were taken from, and a
	// cancellation's names the act that wrote it, which is what an operator reads
	// the ledger for.
	//
	// It used to be the idempotency mechanism as well — one cancellation, one
	// row, held by a unique index. A cancellation's is not any more (migration
	// 000007, ADR 0142): two acts can put a line's units back and the same act
	// can write twice as its target grows, so the guard moved to the SUM below.
	// A supplier receipt's is held unique by an index again (migration 000009),
	// as a backstop only: a repeated receive is answered by the receipt's status
	// under its lock, and a write that hit the index would fail rather than
	// answer [ErrMovementAlreadyRecorded].
	Reference string
	// LineItemID is the order line a cancellation put units back for.
	//
	// Set on a [MovementCancellation] and on nothing else. It is the column that
	// makes "how much of this line is already back" a question the ledger can
	// answer, and that question is what lets two acts — a write-off and a
	// canceled parcel — bring the total to the same target in either order
	// without either of them counting the other's work twice.
	LineItemID string
	// Delta is the signed change; it is never zero.
	Delta int64
	// StockedAfter is the physical count the change produced.
	//
	// It is stored rather than derived, and it is what makes a drift between the
	// ledger and the column visible from ONE row: the newest movement of a
	// (item, location) pair carries what stocked_quantity should read.
	StockedAfter int64
	// CreatedAt is when it happened, from the DATABASE clock — the same moment
	// as the updated_at of the level it explains (ADR 0053). It is the moment of
	// the level's write under its lock rather than the transaction's start, so a
	// write that waited for the lock reads after the one that held it (ADR 0241).
	CreatedAt time.Time
}

// MovementFilter narrows and positions a movement listing.
//
// The type is in models for the reason [InventoryItemFilter] is: the service's
// own store interface can carry the criteria without importing the repository.
type MovementFilter struct {
	// InventoryItemID is the item whose movements are wanted; it is required,
	// and it is what the listing's index leads on.
	InventoryItemID string
	// LocationID narrows the listing to one place. Empty means every place.
	//
	// The filter has NO index of its own on purpose: it runs inside the rows the
	// item has already narrowed to, and an item has as many levels as the shop
	// has warehouses.
	LocationID string
	// After is the keyset position the page starts BELOW, in the listing's own
	// order (newest first). The zero value is the first page.
	//
	// Both halves of it carry weight: created_at alone is not unique — two
	// movements committed in one transaction share it exactly — which is why
	// the index carries the id as its last column.
	After page.Cursor
	// Limit is how many rows to return.
	Limit int64
}

// Transfer is one move of units between two of the shop's locations, as the
// service wrote it (ADR 0464).
//
// It has no table of its own. The ledger holds it as two [MovementTransfer]
// rows whose Reference is ID, and the levels hold what it left behind.
type Transfer struct {
	// ID is the "invtrf_" prefixed id both ledger rows name as their reference.
	ID string
	// From is the source level after the units left it.
	From InventoryLevel
	// To is the destination level after the units arrived and any claim waiting
	// there was filled (ADR 0392).
	To InventoryLevel
}
