package service

import (
	"context"

	"github.com/bdrtr/gobit/internal/modules/inventory/models"
)

// Store is the persistence surface the service needs.
//
// The interface is declared on the CONSUMING side, which is here (ADR 0001's
// pattern). The service does NOT import the repository package; the concrete
// store satisfies these signatures structurally and the binding is made in
// module.go. That is what lets a unit test be written against a few lines of
// fake store rather than a real database.
//
// # The transaction boundary
//
// [Store.WithTx] runs the given function inside a single database transaction
// and carries the transaction on the context the function receives. Every call
// inside the transaction must therefore use THE ctx THE FUNCTION WAS GIVEN;
// with the outer ctx the call falls outside the transaction and atomicity is
// silently lost.
//
// The methods beginning with Lock hold the row until the end of the
// transaction and may only be called inside [Store.WithTx]. Every flow that
// changes a quantity reads through them: a quantity read without the lock can
// be stale by the time of the write, and two concurrent reservations could take
// the same last unit.
//
// # Lock order
//
// The order is LOCATION, then ITEM, then LEVEL — [Store.LockStockLocation] or
// [Store.LockStockLocationShared], then [Store.LockInventoryItem] or
// [Store.LockInventoryItemShared], then [Store.LockInventoryLevel]. A flow that
// took two of them in the reverse order would wait on a flow waiting on it, and
// the database would detect the deadlock and kill one transaction. The item
// lock is not merely an "does the item exist" check; it IS the order, and it
// takes in advance, in the right place, the implicit item lock that the
// reservation INSERT is going to ask for through its foreign key anyway.
//
// WHICH FLOWS TAKE WHICH. [Service.SetInventoryLevel],
// [Service.AdjustInventory] and [Service.ReceiveSupplierReceipt] take all three;
// [Service.TransferInventory] takes all three for TWO locations, each step's
// two rows in location id order;
// [Service.RecordSupplierReceipt] takes the location and the item, shared.
// [Service.CloseStockLocation] takes the location alone, exclusively. [Service.Reserve],
// [Service.ReleaseReservation] and [Service.ConfirmReservation] take the item
// and the level and NOT the location.
//
// That last omission is safe, and it is not the same thing as taking the three
// out of order. A reservation cannot put stock into a location, so it has
// nothing to keep out of a close. It does touch the location row — the
// reservation INSERT fires the foreign key, which asks for FOR KEY SHARE, and
// asks LAST. Nothing can deadlock on it: FOR KEY SHARE does not conflict with
// the FOR SHARE the stock writes hold, and the close, which does conflict with
// it, holds no item or level lock for a reservation to be waiting on. Only one
// of the two ever holds something the other wants.
//
// The location joined the order on 2026-09-08, with the close (ADR 0055), and
// it is the same kind of step rather than a new idea: a closed location is one
// that holds nothing and takes nothing, and the ONLY way to keep that true is
// for the flows that put stock in to meet the close on one row. They take it
// SHARED and the close takes it EXCLUSIVELY, so stocking two items at the same
// warehouse does not serialize while a close waits for both.
//
// A claim (`inventory_backorders`, ADR 0392) comes AFTER the level: a fill holds
// the level and locks the claims waiting there that fit, in queue order; a
// settlement locks one line's claims, commits, and only then drains, so neither
// holds what the other waits for.
//
// A SUPPLIER RECEIPT (`inventory_supplier_receipts`, ADR 0399) comes after the
// level too. A receipt holds the location, the item (exclusively, since it may
// open the level) and the level, then locks the receipt. A cancel locks the
// receipt alone and writes no stock. The close and the item delete only COUNT
// receipts, under their own exclusive locks, which recording waits on.
type Store interface {
	// WithTx runs fn in a single transaction; the transaction is rolled back if
	// fn returns an error.
	WithTx(ctx context.Context, fn func(ctx context.Context) error) error

	// CreateStockLocation records a new stock location.
	CreateStockLocation(ctx context.Context, loc models.StockLocation) (models.StockLocation, error)
	// GetStockLocation returns the location by its id; NotFound when there is
	// none. A CLOSED location is returned too: the levels and reservations that
	// name it are still read (ADR 0055).
	GetStockLocation(ctx context.Context, id string) (models.StockLocation, error)
	// ListStockLocations pages the locations; the second value is the total
	// number of matching rows. With includeClosed false only the open ones are
	// returned.
	ListStockLocations(ctx context.Context, limit, offset int64, includeClosed bool) ([]models.StockLocation, int64, error)
	// LockStockLocation locks the location EXCLUSIVELY for the transaction and
	// returns it; NotFound when there is none. The close takes it.
	LockStockLocation(ctx context.Context, id string) (models.StockLocation, error)
	// LockStockLocationShared locks the location in SHARED mode and returns it;
	// NotFound when there is none. Every flow that writes stock takes it first.
	LockStockLocationShared(ctx context.Context, id string) (models.StockLocation, error)
	// CloseStockLocation stamps the location closed and returns it.
	CloseStockLocation(ctx context.Context, id string) (models.StockLocation, error)
	// StockHeldAtLocation returns what the location's living levels hold: the
	// physical total and the promised part of it.
	StockHeldAtLocation(ctx context.Context, locationID string) (stocked, reserved int64, err error)
	// CountActiveReservationsAtLocation returns how many promises still stand
	// at the location.
	CountActiveReservationsAtLocation(ctx context.Context, locationID string) (int64, error)

	// CreateInventoryItem records a new inventory item.
	CreateInventoryItem(ctx context.Context, item models.InventoryItem) (models.InventoryItem, error)
	// GetInventoryItem returns the item by its id, or NotFound.
	GetInventoryItem(ctx context.Context, id string) (models.InventoryItem, error)
	// LockInventoryItem takes an EXCLUSIVE lock on the item for the transaction
	// and proves it exists. The flows that change the item's structure (opening
	// a level, deleting) use it.
	LockInventoryItem(ctx context.Context, id string) error
	// LockInventoryItemShared takes a SHARED lock on the item for the
	// transaction and proves it exists. The flows that touch only quantities use
	// it: they do not wait on each other, but they do conflict with the
	// exclusive lock.
	LockInventoryItemShared(ctx context.Context, id string) error
	// ListInventoryItems filters and pages the items; the second value is the
	// total count.
	ListInventoryItems(ctx context.Context, filter models.InventoryItemFilter) ([]models.InventoryItem, int64, error)
	// InventoryItemsByIDs fetches a set of ids in ONE query (no N+1).
	InventoryItemsByIDs(ctx context.Context, ids []string) ([]models.InventoryItem, error)
	// SoftDeleteInventoryItem soft-deletes the item.
	SoftDeleteInventoryItem(ctx context.Context, id string) error
	// SoftDeleteInventoryLevelsByItem soft-deletes every level of the item.
	SoftDeleteInventoryLevelsByItem(ctx context.Context, itemID string) error

	// LockInventoryLevel locks the level and returns its current state, or
	// NotFound.
	LockInventoryLevel(ctx context.Context, itemID, locationID string) (models.InventoryLevel, error)
	// CreateInventoryLevel records a new level.
	CreateInventoryLevel(ctx context.Context, level models.InventoryLevel) (models.InventoryLevel, error)
	// UpdateInventoryLevelQuantities writes the quantities as ABSOLUTE values.
	UpdateInventoryLevelQuantities(ctx context.Context, levelID string, stocked, reserved int64) (models.InventoryLevel, error)
	// ListInventoryLevels returns the item's levels across every location.
	ListInventoryLevels(ctx context.Context, itemID string) ([]models.InventoryLevel, error)
	// AvailableByItemIDs returns the sellable total per item in ONE query.
	// An item with no level at all is absent from the result.
	AvailableByItemIDs(ctx context.Context, ids []string) (map[string]int64, error)
	// AvailableByItemLocation returns the sellable quantity broken down by item
	// and LOCATION in a single query. A location left empty is absent from the
	// map.
	AvailableByItemLocation(
		ctx context.Context, ids []string,
	) (map[string]map[string]int64, error)

	// CreateReservation records a new reservation.
	CreateReservation(ctx context.Context, res models.Reservation) (models.Reservation, error)
	// LockReservation locks the reservation and returns its current state, or
	// NotFound.
	LockReservation(ctx context.Context, id string) (models.Reservation, error)
	// GetReservation returns the reservation without locking it, or NotFound.
	GetReservation(ctx context.Context, id string) (models.Reservation, error)
	// SetReservationStatus writes the reservation's status.
	SetReservationStatus(ctx context.Context, id string, status models.ReservationStatus) error
	// CountActiveReservations returns how many active reservations the item has.
	CountActiveReservations(ctx context.Context, itemID string) (int64, error)

	// AppendMovement records one change to the physical count and returns the
	// stored row.
	//
	// It may ONLY be called inside [Store.WithTx] and the implementation
	// refuses it outside one, for the reason the Lock methods do. The ledger
	// explains stocked_quantity while the column stays authoritative, so the
	// two can only be kept together by committing them together: a movement
	// written on the pool would survive a rolled-back level, and the ledger
	// would claim units moved that never did (ADR 0068).
	AppendMovement(ctx context.Context, mv models.Movement) (models.Movement, error)

	// ReturnedForLine sums the units a line's write-offs have already put back.
	// It is read inside the transaction that holds the level's lock, which is
	// what makes bringing the total up to a target safe against two acts arriving
	// at once.
	ReturnedForLine(ctx context.Context, itemID, lineItemID string) (int64, error)
	// CancellationRecorded reports whether a cancellation naming the reference
	// is already in the ledger; read under the reservation's lock (ADR 0239).
	CancellationRecorded(ctx context.Context, reference string) (bool, error)
	// SaleLocations answers where an order's units were deducted from, as
	// inventory item to location.
	//
	// It reads the ledger rather than the reservations, because a reservation is
	// keyed to the CART's line item and an order does not carry one. The sale
	// movement is the row that knows both.
	SaleLocations(ctx context.Context, reference string) (map[string]string, error)
	// ListMovements pages one item's movements, newest first. A page shorter
	// than the filter's limit is the last page.
	ListMovements(ctx context.Context, filter models.MovementFilter) ([]models.Movement, error)

	// CreateBackorder records a claim and reports true, or writes nothing and
	// reports false when the line already has one for the item.
	CreateBackorder(ctx context.Context, b models.Backorder) (models.Backorder, bool, error)
	// GetBackorderOfLine returns the line's claim on the item, or NotFound.
	GetBackorderOfLine(ctx context.Context, orderLineItemID, itemID string) (models.Backorder, error)
	// LockBackordersOfLine locks the line's claims, in queue order.
	LockBackordersOfLine(ctx context.Context, orderLineItemID string) ([]models.Backorder, error)
	// LockWaitingBackordersAt locks, in queue order, the item's waiting claims
	// that name the location and owe no more than available.
	LockWaitingBackordersAt(
		ctx context.Context, itemID, locationID string, available int64,
	) ([]models.Backorder, error)
	// FillBackorder marks a waiting claim filled by the reservation at the
	// location and returns how many rows it changed.
	FillBackorder(ctx context.Context, id, reservationID, locationID string) (int64, error)
	// WithdrawBackorder writes a claim's withdrawn units and status.
	WithdrawBackorder(
		ctx context.Context, id string, withdrawn int64, status models.BackorderStatus,
	) (models.Backorder, error)
	// CountWaitingBackorders returns how many of the item's claims still wait.
	CountWaitingBackorders(ctx context.Context, itemID string) (int64, error)
	// ListBackorders pages an item's claims in queue order; the second value is
	// the total.
	ListBackorders(ctx context.Context, filter models.BackorderFilter) ([]models.Backorder, int64, error)
	// OpenStockLocationIDs lists every open location.
	OpenStockLocationIDs(ctx context.Context) ([]string, error)

	// CreateSupplierReceipt records an expected supplier receipt.
	CreateSupplierReceipt(ctx context.Context, r models.SupplierReceipt) (models.SupplierReceipt, error)
	// GetSupplierReceipt returns the receipt without locking it, or NotFound.
	GetSupplierReceipt(ctx context.Context, id string) (models.SupplierReceipt, error)
	// LockSupplierReceipt locks the receipt and returns its current state, or
	// NotFound.
	LockSupplierReceipt(ctx context.Context, id string) (models.SupplierReceipt, error)
	// ReceiveSupplierReceipt closes an expected receipt with the count and the
	// moment of the supplier_receipt movement naming it, and returns how many
	// rows it changed.
	ReceiveSupplierReceipt(ctx context.Context, id string) (int64, error)
	// CancelSupplierReceipt closes an expected receipt as canceled and returns
	// how many rows it changed.
	CancelSupplierReceipt(ctx context.Context, id string) (int64, error)
	// ListSupplierReceipts pages an item's receipts by expected moment; the
	// second value is the total.
	ListSupplierReceipts(ctx context.Context, filter models.SupplierReceiptFilter) ([]models.SupplierReceipt, int64, error)
	// CountExpectedSupplierReceipts returns how many of the item's receipts are
	// still expected.
	CountExpectedSupplierReceipts(ctx context.Context, itemID string) (int64, error)
	// CountExpectedSupplierReceiptsAtLocation returns how many receipts the
	// location still expects.
	CountExpectedSupplierReceiptsAtLocation(ctx context.Context, locationID string) (int64, error)
	// ExpectedSupplierReceiptsOfItems returns the items' receipts still expected
	// and not yet due, unlocked; the forecast puts them in its own order.
	ExpectedSupplierReceiptsOfItems(ctx context.Context, itemIDs []string) ([]models.SupplierReceipt, error)
	// WaitingBackordersOfItems returns the items' waiting claims, unlocked; the
	// forecast puts them in queue order itself.
	WaitingBackordersOfItems(ctx context.Context, itemIDs []string) ([]models.Backorder, error)
}
