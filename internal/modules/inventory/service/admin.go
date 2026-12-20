package service

import (
	"context"
	"encoding/json"

	"github.com/bdrtr/gobit/core/errors"
)

// This file is the inventory module's ADMIN WRITE surface (ADR 0013).
//
// It carries a READ as well as a write, which the product and pricing surfaces
// do not, and the reason is a gap rather than a preference: the query provider
// exposes only a single total per item ([FieldAvailableQuantity], summed across
// locations). An operator cannot edit stock with a total — they have to know
// WHICH location holds what.
//
// The per-location breakdown was not added to the query provider because it is
// not storefront data: it carries reserved quantities and internal location
// names, and the read layer's consumers include the storefront listing. Putting
// it here keeps the audience the same as the write's.

// CodeAdminReadFailed reports that the admin read could not be assembled.
const CodeAdminReadFailed = "inventory_admin_read_failed"

// AdminSurface is the inventory module's admin write surface.
type AdminSurface struct{ svc *Service }

// NewAdminSurface builds the admin surface over the given service.
func NewAdminSurface(svc *Service) *AdminSurface { return &AdminSurface{svc: svc} }

// adminStockLevel is one location's line in the admin view.
//
// The JSON schema is the contract: the consumer cannot import this package, so
// this struct's tags are what it reads.
//
//	[
//	  {
//	    "location_id":       "sloc_...",
//	    "location_name":     "Main warehouse",
//	    "stocked_quantity":  42,
//	    "reserved_quantity": 3,
//	    "available_quantity": 39
//	  }
//	]
type adminStockLevel struct {
	LocationID        string `json:"location_id"`
	LocationName      string `json:"location_name"`
	StockedQuantity   int64  `json:"stocked_quantity"`
	ReservedQuantity  int64  `json:"reserved_quantity"`
	AvailableQuantity int64  `json:"available_quantity"`
}

// StockLevelsJSON returns one line per OPEN stock location for the given item.
//
// Every open location is returned, including the ones holding nothing. A form
// that listed only the locations with a level could never be used to stock a
// new warehouse: the location would not appear until it already had stock,
// which is the state the operator is trying to reach.
//
// The closed ones are left out for the mirror of that reason: a closed location
// takes no stock (ADR 0055), so a row for it would be a form field whose every
// submission is refused. It holds nothing, so nothing is hidden by its absence.
//
// The reserved quantity is included because it explains a refusal the operator
// will otherwise not understand: stock cannot be set below what is already
// promised to a sale, and a form that showed only the physical count would make
// that rejection look arbitrary.
//
// The rows come out in the ORDER THE SERVICE GAVE THEM. Re-sorting here was
// tried and removed: ListStockLocations already returns a deterministic order
// (newest first), so a sort added no stability, and sorting by location id put
// the warehouses in ULID order — an order that means nothing to the operator
// reading the page.
func (a *AdminSurface) StockLevelsJSON(ctx context.Context, itemID string) (json.RawMessage, error) {
	if a == nil || a.svc == nil {
		return nil, errors.Unavailable(CodeInvalidInput, "the inventory service is not set up")
	}

	levels, err := a.svc.ListInventoryLevels(ctx, itemID)
	if err != nil {
		return nil, err
	}

	locations, _, err := a.svc.ListStockLocations(ctx, ListStockLocationsInput{Page: Page{Limit: MaxLimit}})
	if err != nil {
		return nil, err
	}

	stocked := make(map[string]int64, len(levels))
	reserved := make(map[string]int64, len(levels))
	for i := range levels {
		stocked[levels[i].LocationID] = levels[i].StockedQuantity
		reserved[levels[i].LocationID] = levels[i].ReservedQuantity
	}

	out := make([]adminStockLevel, 0, len(locations))
	for i := range locations {
		id := locations[i].ID
		out = append(out, adminStockLevel{
			LocationID:        id,
			LocationName:      locations[i].Name,
			StockedQuantity:   stocked[id],
			ReservedQuantity:  reserved[id],
			AvailableQuantity: stocked[id] - reserved[id],
		})
	}

	body, err := json.Marshal(out)
	if err != nil {
		return nil, errors.Wrap(err, errors.KindInternal, CodeAdminReadFailed,
			"the stock levels of %q could not be encoded", itemID)
	}

	return body, nil
}

// SetStockLevel sets the PHYSICAL quantity held at one location.
//
// It is the physical count and not the sellable one. The sellable quantity is
// derived (stocked minus reserved) and writing it directly would mean deciding
// what to do with the reservations, which is a decision the form cannot make.
//
// The service refuses to set a count below what is already reserved, and that
// refusal reaches the operator as a Conflict: the goods are promised to a sale
// that has not shipped yet.
//
// read is the physical count the form was drawn with, and a level that holds
// another one by the time the write takes its lock is refused with
// [CodeStockMoved] (ADR 0280): the count the operator typed was made against
// what they saw.
//
// It answers the physical count after the write, which is lower than quantity
// when units went to orders waiting for them (ADR 0392).
func (a *AdminSurface) SetStockLevel(
	ctx context.Context, itemID, locationID string, read, quantity int64,
) (int64, error) {
	if a == nil || a.svc == nil {
		return 0, errors.Unavailable(CodeInvalidInput, "the inventory service is not set up")
	}

	level, err := a.svc.SetInventoryLevelFrom(ctx, itemID, locationID, read, quantity)
	if err != nil {
		return 0, err
	}

	return level.StockedQuantity, nil
}

// adminStockLocation is one open stock location as a form offers it; the
// json tags are the contract with the panel, which cannot import this package.
type adminStockLocation struct {
	LocationID   string `json:"location_id"`
	LocationName string `json:"location_name"`
}

// StockLocationsJSON returns the OPEN stock locations, each its id and name,
// in the order [Service.ListStockLocations] gives them.
//
// A form that takes a stock location, the receipt of a return among them,
// asked the operator to type an id no screen shows (D332). The closed ones
// are left out for [AdminSurface.StockLevelsJSON]'s reason: a closed location
// takes no stock, so offering it is offering a refusal.
func (a *AdminSurface) StockLocationsJSON(ctx context.Context) (json.RawMessage, error) {
	if a == nil || a.svc == nil {
		return nil, errors.Unavailable(CodeInvalidInput, "the inventory service is not set up")
	}

	locations, _, err := a.svc.ListStockLocations(ctx, ListStockLocationsInput{Page: Page{Limit: MaxLimit}})
	if err != nil {
		return nil, err
	}

	out := make([]adminStockLocation, 0, len(locations))
	for i := range locations {
		out = append(out, adminStockLocation{LocationID: locations[i].ID, LocationName: locations[i].Name})
	}

	body, err := json.Marshal(out)
	if err != nil {
		return nil, errors.Wrap(err, errors.KindInternal, CodeAdminReadFailed, "the stock locations could not be listed")
	}

	return body, nil
}
