package adminui

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	corehttp "github.com/bdrtr/gobit/core/http"
)

// StockLocationLister lists the open stock locations for the forms that take
// one. It is the inventory module's panel surface, asked for by assertion so a
// surface without it keeps the id box.
type StockLocationLister interface {
	// StockLocationsJSON returns the open stock locations, each its
	// "location_id" and "location_name".
	StockLocationsJSON(ctx context.Context) (json.RawMessage, error)
}

// locationsKey is the template data key carrying the stock locations a form
// offers.
const locationsKey = "Locations"

// locationOption is one stock location a form offers; the json tags are the
// contract with the inventory module's admin surface.
type locationOption struct {
	ID   string `json:"location_id"`
	Name string `json:"location_name"`
}

// stockLocationsOf reads the open stock locations for the order page's forms
// (D332): receiving a return and opening a replacement asked for a stock
// location's id, which no screen shows. They are the inventory module's, so
// they are offered under its privilege; an operator who may not read them, a
// surface that does not list them or a read that failed keeps the id box.
func (u *UI) stockLocationsOf(r *http.Request) []locationOption {
	lister, ok := u.stock.(StockLocationLister)
	principal, _ := corehttp.PrincipalFromContext(r.Context())
	if !ok || !principal.HasScope(scopeInventoryRead) {
		return nil
	}

	body, err := lister.StockLocationsJSON(r.Context())
	if err != nil {
		slog.WarnContext(r.Context(), "the panel could not read the stock locations to offer", "error", err)

		return nil
	}
	var locations []locationOption
	if err := json.Unmarshal(body, &locations); err != nil {
		slog.ErrorContext(r.Context(), "the stock locations did not match the expected schema", "error", err)

		return nil
	}

	return locations
}
