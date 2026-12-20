package adminui

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corehttp "github.com/bdrtr/gobit/core/http"
	"github.com/bdrtr/gobit/core/query"
)

// TestAReturnsRowSaysWhatItsRefundsGaveBack is D330: the after-sales row of a
// return or a claim says what the refunds naming it gave back, beside the
// refund it plans. The row printed the plan alone, so a return refunded with
// no plan read "none" under a payment that had moved.
func TestAReturnsRowSaysWhatItsRefundsGaveBack(t *testing.T) {
	t.Parallel()

	payment := &orderPayment{Currency: "TRY"}
	payment.refundedFor = refundsByCause(query.Record{fieldMovements: []map[string]any{
		{movementKind: "capture", movementAmount: int64(81700), movementReference: ""},
		{movementKind: movementRefund, movementAmount: int64(20000), movementReference: "ret_1"},
		{movementKind: movementRefund, movementAmount: int64(18400), movementReference: "ret_1"},
		{movementKind: movementRefund, movementAmount: int64(5000), movementReference: "clm_1"},
		// A refund naming no record belongs to no row.
		{movementKind: movementRefund, movementAmount: int64(700), movementReference: ""},
		// A capture never names a cause; one that did is not a refund.
		{movementKind: "capture", movementAmount: int64(900), movementReference: "ret_2"},
	}})

	rows := []orderAfterSale{
		{Kind: kindReturn, ID: "ret_1"},
		{Kind: kindClaim, ID: "clm_1", Money: "refund 60.00 TRY"},
		{Kind: kindReturn, ID: "ret_2"},
		// An exchange's money is its difference, not a refund naming it.
		{Kind: kindExchange, ID: "ret_1", Money: "10.00 TRY due from the customer"},
	}
	withRefundsGiven(rows, payment, map[string]int{"TRY": 2})

	assert.Equal(t, "refunded 384.00 TRY", rows[0].Money, "two refunds naming one return are summed")
	assert.Equal(t, "refund 60.00 TRY; refunded 50.00 TRY", rows[1].Money, "the plan stays beside what was given")
	assert.Empty(t, rows[2].Money, "a return no refund names says nothing of one")
	assert.Equal(t, "10.00 TRY due from the customer", rows[3].Money)

	// A payment the operator may not read, or one that could not be read,
	// changes no row.
	untouched := []orderAfterSale{{Kind: kindReturn, ID: "ret_1"}}
	withRefundsGiven(untouched, nil, nil)
	assert.Empty(t, untouched[0].Money)
}

// TestTheOrderPagePrintsWhatAReturnsRefundsGaveBack is the same on the page:
// a return that plans no refund, refunded through the order's payment, reads
// what it gave back where it read "none" (D330).
func TestTheOrderPagePrintsWhatAReturnsRefundsGaveBack(t *testing.T) {
	t.Parallel()

	catalog := afterSalesCatalog(map[string][]query.Record{EntityOrderReturn: {{
		"id": "ret_1", "status": "received", "created_at": at(10), "reason": "too small",
		"refund_amount": int64(0), "received_at": at(12), "received_location_id": "sloc_returns",
		"items": []map[string]any{{"line_item_id": "oli_ring", "quantity": int64(1), "refund_amount": int64(0)}},
	}}})
	orders := catalog.answer
	catalog.answer = func(spec query.GraphSpec) ([]query.Record, error, bool) {
		if spec.Entity == EntityOrder && len(spec.Expand) == 1 && spec.Expand[0].Link == linkOrderPayment {
			return []query.Record{{"id": "order_1", linkOrderPayment: query.Record{
				"status": "partially_refunded", "amount": int64(120_000), "currency_code": "TRY",
				"authorized_amount": int64(0), "captured_amount": int64(120_000), "refunded_amount": int64(38_400),
				fieldMovements: []map[string]any{
					{movementKind: "capture", movementAmount: int64(120_000), movementReference: ""},
					{movementKind: movementRefund, movementAmount: int64(38_400), movementReference: "ret_1"},
				},
			}}}, nil, true
		}

		return orders(spec)
	}
	panel := newCatalogPanel(t, catalog)
	rec := getOrderPageAs(panel, OrdersPath+"/order_1",
		corehttp.Principal{ID: "user_1", Kind: "user", Scopes: []string{scopePaymentRead}})

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "refunded 384.00 TRY")

	// An operator who may not read the payment is told nothing of its refunds.
	blind := getOrderPage(panel, OrdersPath+"/order_1")
	require.Equal(t, http.StatusOK, blind.Code, blind.Body.String())
	assert.NotContains(t, blind.Body.String(), "refunded 384.00 TRY")
}
