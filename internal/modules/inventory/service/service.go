// Package service is the business logic of the inventory module.
//
// The responsibility of the module in a single sentence: to know how many units
// of an item are at which location and how much of that is promised (reserved).
// The sellable quantity (available) IS NOT STORED, it is derived as
// stocked - reserved.
//
// # Concurrency
//
// Every flow that changes a stock quantity runs inside a single database
// transaction and does its read under a row lock (SELECT ... FOR UPDATE). That
// makes the "read first, write later" race structurally impossible: two
// concurrent reservations have to lock the same level row, the second one waits
// until the first one's transaction is over and under READ COMMITTED reads the
// CURRENT version of the row. Of two calls racing for the last unit exactly one
// wins, the other gets errors.Conflict. A check made in the application layer
// could not provide this; the boundary is in the database.
//
// The locks a flow takes, it takes in one order — the location, then the item,
// then the level (see the lock order section on [Store]). Had the order changed
// from flow to flow, two different flows would ask for the same two rows in the
// reverse order, lock each other out and the database would kill one of the
// transactions: when a reservation collided with a stock update, the request
// would get an unexpected error instead of a conflict it can retry.
//
// The location is the first of the three because a closed location has to hold
// nothing (ADR 0055): the close locks that row exclusively while it counts, and
// the two flows that put stock in — [Service.SetInventoryLevel] and
// [Service.AdjustInventory] — hold it shared, so a stock write cannot commit
// between the count and the closing stamp. [Service.Reserve],
// [Service.ReleaseReservation] and [Service.ConfirmReservation] do NOT take it
// and do not need to; the Store's lock order section says why that omission
// cannot deadlock.
//
// # Module isolation
//
// This module knows no other module. The information about which product variant
// a stock item belongs to IS NOT HERE; the tie is established with the
// "product_variant_inventory" link that the product module declares (Principle
// 2.2, ADR 0001). The line_item_id the reservation carries is likewise an id
// belonging to the cart module and IS NOT a foreign key.
package service

import (
	"context"
	"log/slog"
	"strings"

	"github.com/bdrtr/gobit/core/errors"
	"github.com/bdrtr/gobit/internal/modules/inventory/models"
)

// EntityName is the entity name the module offers to the Query layer. The
// provider is registered in the container under the name "<EntityName>.query"
// (ADR 0004).
const EntityName = "inventory_item"

// Error codes. Clients may branch on these; the messages can change, the codes
// do not.
const (
	// CodeInvalidInput reports that the input did not pass validation.
	CodeInvalidInput = "inventory_invalid_input"
	// CodeInsufficientStock reports that the requested quantity is more than the
	// sellable stock. The call that loses a reservation race gets this one too.
	CodeInsufficientStock = "inventory_insufficient_stock"
	// CodeStockMoved refuses a physical count written over a quantity the
	// writer was not shown (ADR 0280).
	CodeStockMoved = "inventory_stock_moved"
	// CodeReservationNotActive reports that an invalid transition was attempted
	// on a finished reservation.
	CodeReservationNotActive = "inventory_reservation_not_active"
	// CodeItemHasReservations reports that an item with an active reservation was
	// asked to be deleted.
	CodeItemHasReservations = "inventory_item_has_reservations"
	// CodeLocationNotEmpty reports that a location still holding stock, a live
	// promise or an expected supplier receipt was asked to close (ADR 0055,
	// ADR 0399).
	CodeLocationNotEmpty = "inventory_location_not_empty"
	// CodeLocationClosed reports that stock was written at a closed location.
	CodeLocationClosed = "inventory_location_closed"
	// CodeItemOwesOrders reports that an item an order still waits for was
	// asked to be deleted (ADR 0392).
	CodeItemOwesOrders = "inventory_item_owes_orders"
	// CodeBackorderMismatch reports a second claim for a line naming another
	// quantity than the first (ADR 0392).
	CodeBackorderMismatch = "inventory_backorder_mismatch"
	// CodeItemExpectsUnits reports that an item a supplier receipt is still
	// expected for was asked to be deleted (ADR 0399).
	CodeItemExpectsUnits = "inventory_item_expects_units"
	// CodeSupplierReceiptNotExpected reports a receive or a cancel of a receipt
	// that is no longer expected and that the repeat does not match (ADR 0399).
	CodeSupplierReceiptNotExpected = "inventory_supplier_receipt_not_expected"
	// CodeInconsistentState reports that the reserved quantity and the
	// reservation records do not match each other; it does not occur in normal
	// operation.
	CodeInconsistentState = "inventory_inconsistent_state"
)

// Pagination limits (plan Section 8: limit/offset).
const (
	// DefaultLimit is the page size applied when no limit is given.
	DefaultLimit int64 = 50
	// MaxLimit is the largest page size that can be asked for in one request.
	MaxLimit int64 = 100
)

// maxTextLen is the upper bound for free-text fields. The bound keeps a single
// request from writing text of unlimited size into the database.
const maxTextLen = 512

// Service is the outward-facing service of the inventory module.
// It is safe for concurrent use.
type Service struct {
	store Store
	log   *slog.Logger
}

// New produces a service running on the given store.
// If log is given as nil, the logs are dropped.
func New(store Store, log *slog.Logger) *Service {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Service{store: store, log: log}
}

// Page holds the pagination parameters of list requests.
type Page struct {
	// Limit is the maximum number of rows to return; if 0, [DefaultLimit] applies.
	Limit int64
	// Offset is the number of rows to skip.
	Offset int64
}

// normalize validates the pagination parameters and applies the defaults.
func (p Page) normalize() (Page, error) {
	if p.Limit < 0 {
		return Page{}, errors.Invalid(CodeInvalidInput, "the limit cannot be negative: %d", p.Limit)
	}
	if p.Offset < 0 {
		return Page{}, errors.Invalid(CodeInvalidInput, "the offset cannot be negative: %d", p.Offset)
	}
	if p.Limit > MaxLimit {
		return Page{}, errors.Invalid(CodeInvalidInput,
			"the limit can be at most %d: %d", MaxLimit, p.Limit)
	}
	if p.Limit == 0 {
		p.Limit = DefaultLimit
	}
	return p, nil
}

// CreateStockLocationInput holds the fields of a new stock location.
type CreateStockLocationInput struct {
	// Name is the display name of the location; it is required.
	Name string
	// Address1, Address2, City, Province and PostalCode are location details.
	Address1   string
	Address2   string
	City       string
	Province   string
	PostalCode string
	// CountryCode is the ISO 3166-1 alpha-2 country code; if it is given it has to
	// be two letters.
	CountryCode string
}

// CreateStockLocation creates a new stock location.
func (s *Service) CreateStockLocation(ctx context.Context, in CreateStockLocationInput) (models.StockLocation, error) {
	name := strings.TrimSpace(in.Name)
	if err := requireText("name", name); err != nil {
		return models.StockLocation{}, err
	}
	country := strings.ToUpper(strings.TrimSpace(in.CountryCode))
	if country != "" && len(country) != 2 {
		return models.StockLocation{}, errors.Invalid(CodeInvalidInput,
			"country_code has to be a two-letter ISO 3166-1 alpha-2 code: %q", in.CountryCode)
	}
	// The order is deliberately fixed: ranging over a map would leave which error
	// is returned up to chance when more than one field is too long at once.
	for _, field := range []struct{ label, value string }{
		{"address_1", in.Address1},
		{"address_2", in.Address2},
		{"city", in.City},
		{"province", in.Province},
		{"postal_code", in.PostalCode},
	} {
		if err := checkTextLen(field.label, field.value); err != nil {
			return models.StockLocation{}, err
		}
	}

	return s.store.CreateStockLocation(ctx, models.StockLocation{
		ID:          models.NewStockLocationID(),
		Name:        name,
		Address1:    strings.TrimSpace(in.Address1),
		Address2:    strings.TrimSpace(in.Address2),
		City:        strings.TrimSpace(in.City),
		Province:    strings.TrimSpace(in.Province),
		PostalCode:  strings.TrimSpace(in.PostalCode),
		CountryCode: country,
	})
}

// ListStockLocationsInput is the input of the location listing.
type ListStockLocationsInput struct {
	// IncludeClosed also returns the retired locations. It defaults to false
	// because the list is what a warehouse is PICKED from and a closed one
	// cannot be picked; the flag is for finding a location, not for stocking
	// one.
	IncludeClosed bool
	// Page holds the pagination parameters.
	Page Page
}

// ListStockLocations returns the stock locations page by page.
// The second return value belongs not to the page but to ALL the matching rows.
func (s *Service) ListStockLocations(ctx context.Context, in ListStockLocationsInput) ([]models.StockLocation, int64, error) {
	page, err := in.Page.normalize()
	if err != nil {
		return nil, 0, err
	}
	return s.store.ListStockLocations(ctx, page.Limit, page.Offset, in.IncludeClosed)
}

// GetStockLocation returns the location by its id, open or CLOSED.
//
// A closed location is still answered for. Its levels and its reservations name
// it, reservation rows are never deleted, and a read that refused would leave
// that history pointing at a warehouse nobody can name (ADR 0055).
func (s *Service) GetStockLocation(ctx context.Context, id string) (models.StockLocation, error) {
	if err := requireText("id", id); err != nil {
		return models.StockLocation{}, err
	}
	return s.store.GetStockLocation(ctx, id)
}

// CloseStockLocation retires a location that holds nothing.
//
// # What a closed location owes
//
// Its levels DO NOT move and are NOT zeroed. Moving stock between warehouses is
// a transfer, which the operator chooses the destination of
// ([Service.TransferInventory], ADR 0464) and a close cannot choose for them;
// zeroing it would destroy a physical count silently, which
// [Service.SetInventoryLevel] already refuses to do for promised stock. So the
// close does not empty the location — it REFUSES until the operator has, with
// the transfer or the adjustment they use every day. What it costs is that closing a
// warehouse is a sequence rather than a button, and what it buys is that the
// availability reads keep summing inventory_levels with no join to this table:
// a closed location adds nothing to those sums because it holds nothing.
//
// An ACTIVE RESERVATION refuses the close in the same way, and for the reason
// [Service.DeleteInventoryItem] gives: closing over a promise would strand a
// quantity a sale is still waiting for. Release or confirm them first. And so
// does a supplier receipt the location still expects (ADR 0399): receive or
// cancel it first.
//
// Closing an already closed location is not an error and does not move the
// first closing moment: a decommission retried after a network failure has to
// be able to finish.
//
// A close is FINAL. There is no reopen verb, because nothing about keeping a
// closed location empty needs one; whether a mis-close should be undoable is a
// product question standing open as D18 in docs/gaps.md.
func (s *Service) CloseStockLocation(ctx context.Context, id string) (models.StockLocation, error) {
	if err := requireText("id", id); err != nil {
		return models.StockLocation{}, err
	}

	var out models.StockLocation
	err := s.store.WithTx(ctx, func(ctx context.Context) error {
		// The EXCLUSIVE lock is what makes the three counts below mean anything:
		// every flow that writes stock holds this row shared first, so none of
		// them can commit between the counting and the stamp.
		location, err := s.store.LockStockLocation(ctx, id)
		if err != nil {
			return err
		}
		if location.Closed() {
			out = location
			return nil
		}

		stocked, reserved, err := s.store.StockHeldAtLocation(ctx, id)
		if err != nil {
			return err
		}
		if stocked > 0 {
			return errors.Conflict(CodeLocationNotEmpty,
				"the location still holds %d units, %d of them promised to a sale; "+
					"move them or write them down first (%s)", stocked, reserved, id)
		}

		active, err := s.store.CountActiveReservationsAtLocation(ctx, id)
		if err != nil {
			return err
		}
		if active > 0 {
			return errors.Conflict(CodeLocationNotEmpty,
				"the location cannot be closed: %d reservations are still active there; "+
					"release or confirm them first (%s)", active, id)
		}

		// Recording a receipt holds this row shared, so one recorded while the
		// close waited is counted here (ADR 0399).
		expected, err := s.store.CountExpectedSupplierReceiptsAtLocation(ctx, id)
		if err != nil {
			return err
		}
		if expected > 0 {
			return errors.Conflict(CodeLocationNotEmpty,
				"the location cannot be closed: %d supplier receipts are still expected there; "+
					"receive or cancel them first (%s)", expected, id)
		}

		out, err = s.store.CloseStockLocation(ctx, id)
		return err
	})
	if err != nil {
		return models.StockLocation{}, err
	}
	return out, nil
}

// CreateInventoryItemInput holds the fields of a new inventory item.
type CreateInventoryItemInput struct {
	// SKU is the stock keeping code; it is required and unique among living items.
	SKU string
	// Title and Description are optional.
	Title       string
	Description string
	// RequiresShipping is assumed true when it is left nil. That is the reason it
	// is a pointer: the zero value of a bool would mean "shipping is not required"
	// and a client that never sends the field would count as having created a
	// digital product.
	RequiresShipping *bool
}

// CreateInventoryItem creates a new inventory item.
// If the same SKU exists on a living item it returns errors.Conflict.
func (s *Service) CreateInventoryItem(ctx context.Context, in CreateInventoryItemInput) (models.InventoryItem, error) {
	sku := strings.TrimSpace(in.SKU)
	if err := requireText("sku", sku); err != nil {
		return models.InventoryItem{}, err
	}
	if err := checkTextLen("title", in.Title); err != nil {
		return models.InventoryItem{}, err
	}
	if err := checkTextLen("description", in.Description); err != nil {
		return models.InventoryItem{}, err
	}

	requiresShipping := true
	if in.RequiresShipping != nil {
		requiresShipping = *in.RequiresShipping
	}

	return s.store.CreateInventoryItem(ctx, models.InventoryItem{
		ID:               models.NewInventoryItemID(),
		SKU:              sku,
		Title:            strings.TrimSpace(in.Title),
		Description:      strings.TrimSpace(in.Description),
		RequiresShipping: requiresShipping,
	})
}

// GetInventoryItem returns the item by its id; errors.NotFound if there is none.
func (s *Service) GetInventoryItem(ctx context.Context, id string) (models.InventoryItem, error) {
	if err := requireText("id", id); err != nil {
		return models.InventoryItem{}, err
	}
	return s.store.GetInventoryItem(ctx, id)
}

// ListInventoryItemsInput is the input of the item listing.
type ListInventoryItemsInput struct {
	// SKU, when given, returns only the item carrying that code.
	SKU *string
	// RequiresShipping, when given, filters the items by shipping requirement.
	RequiresShipping *bool
	// Page holds the pagination parameters.
	Page Page
}

// ListInventoryItems returns the items page by page.
// The second return value is the count of ALL the rows matching the filter.
func (s *Service) ListInventoryItems(ctx context.Context, in ListInventoryItemsInput) ([]models.InventoryItem, int64, error) {
	page, err := in.Page.normalize()
	if err != nil {
		return nil, 0, err
	}
	filter := models.InventoryItemFilter{
		RequiresShipping: in.RequiresShipping,
		Limit:            page.Limit,
		Offset:           page.Offset,
	}
	if in.SKU != nil {
		sku := strings.TrimSpace(*in.SKU)
		if err := requireText("sku", sku); err != nil {
			return nil, 0, err
		}
		filter.SKU = &sku
	}
	return s.store.ListInventoryItems(ctx, filter)
}

// ListInventoryItemsByIDs returns the items of the given ids in a SINGLE query.
// No record is returned for an id that is not found; that is not an error.
func (s *Service) ListInventoryItemsByIDs(ctx context.Context, ids []string) ([]models.InventoryItem, error) {
	if len(ids) == 0 {
		return []models.InventoryItem{}, nil
	}
	return s.store.InventoryItemsByIDs(ctx, ids)
}

// DeleteInventoryItem soft deletes the item and its stock levels.
//
// If the item has an ACTIVE reservation it returns errors.Conflict: deleting
// would mean silently destroying promised stock. An item an order still waits
// for is refused the same way ([CodeItemOwesOrders]): its claim could never be
// filled. So is an item a supplier receipt is still expected for
// ([CodeItemExpectsUnits]): its units could never be received. The checks and
// the deletion are done in the same transaction and under the EXCLUSIVE lock of
// the item; a reservation, a claim or a receipt slipping in between cannot
// dodge the check, because [Service.Reserve], [Service.ClaimBackorder] and
// [Service.RecordSupplierReceipt] also start their transactions by locking the
// item in shared mode: either it finishes before the deletion and shows up in
// the count, or it waits until the deletion is over and finds the item deleted.
func (s *Service) DeleteInventoryItem(ctx context.Context, id string) error {
	if err := requireText("id", id); err != nil {
		return err
	}

	return s.store.WithTx(ctx, func(ctx context.Context) error {
		if err := s.store.LockInventoryItem(ctx, id); err != nil {
			return err
		}
		active, err := s.store.CountActiveReservations(ctx, id)
		if err != nil {
			return err
		}
		if active > 0 {
			return errors.Conflict(CodeItemHasReservations,
				"the item cannot be deleted: it has %d active reservations (%s)", active, id)
		}
		// A claim takes the item's lock shared, so one recorded while this
		// waited is counted here (ADR 0392).
		owed, err := s.store.CountWaitingBackorders(ctx, id)
		if err != nil {
			return err
		}
		if owed > 0 {
			return errors.Conflict(CodeItemOwesOrders,
				"the item cannot be deleted: %d orders still wait for its units (%s)", owed, id)
		}
		// Recording a receipt takes the item's lock shared, so one recorded
		// while this waited is counted here (ADR 0399).
		expected, err := s.store.CountExpectedSupplierReceipts(ctx, id)
		if err != nil {
			return err
		}
		if expected > 0 {
			return errors.Conflict(CodeItemExpectsUnits,
				"the item cannot be deleted: %d supplier receipts are still expected for it; "+
					"receive or cancel them first (%s)", expected, id)
		}
		if err := s.store.SoftDeleteInventoryLevelsByItem(ctx, id); err != nil {
			return err
		}
		return s.store.SoftDeleteInventoryItem(ctx, id)
	})
}

// requireText validates a required text field.
func requireText(label, value string) error {
	if value == "" {
		return errors.Invalid(CodeInvalidInput, "%s cannot be empty", label)
	}
	return checkTextLen(label, value)
}

// checkTextLen validates the length bound of a text field.
func checkTextLen(label, value string) error {
	if len(value) > maxTextLen {
		return errors.Invalid(CodeInvalidInput,
			"%s can be at most %d bytes: %d", label, maxTextLen, len(value))
	}
	return nil
}
