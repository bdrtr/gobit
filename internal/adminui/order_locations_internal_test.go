package adminui

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corehttp "github.com/bdrtr/gobit/core/http"
	"github.com/bdrtr/gobit/core/query"
)

// listingStock is a stock surface that also lists the open locations, and
// counts how often it was asked.
type listingStock struct {
	fakeStockAdmin
	locations json.RawMessage
	failing   error
	asked     int
}

func (l *listingStock) StockLocationsJSON(context.Context) (json.RawMessage, error) {
	l.asked++

	return l.locations, l.failing
}

// TestTheOrderPageOffersAStockLocationByItsName is D332: the form receiving a
// return offers the open stock locations by name to an operator who may read
// the inventory module's data. It asked for the id, which no screen shows.
// One who may not read them, a surface that lists none and a listing that
// failed keep the box.
func TestTheOrderPageOffersAStockLocationByItsName(t *testing.T) {
	t.Parallel()

	const (
		choice = `<select name="location_id"`
		box    = `<input name="location_id"`
	)
	page := func(stock StockAdmin, scopes ...string) string {
		panel := newCatalogPanel(t, afterSalesCatalog(map[string][]query.Record{
			EntityOrderReturn: {{"id": "ret_open", "status": "requested", "created_at": at(1)}},
			// A claim settled by a replacement offers the form that opens one,
			// which takes a stock location too.
			EntityOrderClaim: {{"id": "claim_goods", "status": "requested", "type": "replace", "created_at": at(2)}},
		}))
		panel.afterSales = &fakeAfterSales{}
		panel.stock = stock
		rec := getOrderPageAs(panel, OrdersPath+"/order_1",
			corehttp.Principal{ID: "user_1", Kind: "user", Scopes: append([]string{"order:read", "order:write"}, scopes...)})
		require.Equal(t, 200, rec.Code, rec.Body.String())

		return rec.Body.String()
	}
	listed := json.RawMessage(`[{"location_id":"sloc_main","location_name":"Main warehouse"},` +
		`{"location_id":"sloc_ret","location_name":"Returns desk"}]`)

	stock := &listingStock{locations: listed}
	body := page(stock, scopeInventoryRead)
	assert.Equal(t, 2, strings.Count(body, choice), "the receipt and the replacement each offer the locations")
	assert.Contains(t, body, `<option value="sloc_ret">Returns desk</option>`)
	assert.NotContains(t, body, box, "no id is typed where a location can be chosen")

	blind := &listingStock{locations: listed}
	body = page(blind)
	assert.Contains(t, body, box)
	assert.NotContains(t, body, choice)
	assert.Zero(t, blind.asked, "the inventory module is asked under inventory:read alone")

	assert.Contains(t, page(&fakeStockAdmin{}, scopeInventoryRead), box, "a surface that lists no location keeps the box")
	assert.Contains(t, page(&listingStock{failing: assert.AnError}, scopeInventoryRead), box, "a failed listing keeps the box")
	assert.Contains(t, page(&listingStock{locations: json.RawMessage(`[]`)}, scopeInventoryRead), box,
		"an installation with no open location keeps the box")
}
