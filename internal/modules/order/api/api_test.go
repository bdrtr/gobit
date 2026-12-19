package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bdrtr/gobit/core/errors"
	corehttp "github.com/bdrtr/gobit/core/http"
	"github.com/bdrtr/gobit/internal/modules/order/api"
	"github.com/bdrtr/gobit/internal/modules/order/models"
	"github.com/bdrtr/gobit/internal/modules/order/service"
)

// fakeOrders is the test counterpart of api.Orders.
//
// The responsibility of the HTTP layer is narrow: decode the body, call the
// service, write the envelope and the status code. This is why the fake service
// carries no business logic; it only returns the recorded call and the response
// set up in advance.
type fakeOrders struct {
	order    models.Order
	detail   models.OrderDetail
	orders   []models.Order
	count    int64
	ret      models.Return
	exchange models.Exchange
	claim    models.Claim
	returns  []models.Return
	// exchanges and claims are what the two after-sales LIST endpoints answer
	// with. They are separate from the single-record fields above because a
	// list that always answered with the single record could not show that the
	// handler converts every row it was handed.
	exchanges []models.Exchange
	claims    []models.Claim
	// soldFor is what ReturnsWithLines says each return's units were sold
	// for (ADR 0433); linesErr makes that read fail.
	soldFor  int64
	linesErr error

	// err, when set, makes every method return this error; it is used to
	// exercise the error mapping.
	err error

	// access is what StorefrontAccess answers (ADR 0439); nil answers that the
	// request presented the order's token, so a storefront route's own
	// behavior is tested apart from the gate, whose tests script this.
	// gotToken is the token the route handed it.
	access   *service.StorefrontAccess
	gotToken string

	// journal is the scripted journal and journalQueries how it was asked
	// (ADR 0188).
	journal        service.Journal
	journalQueries []service.JournalQuery

	// The arguments of the last call.
	listInput     service.ListOrdersInput
	returnInput   service.CreateReturnInput
	exchangeInput service.CreateExchangeInput
	claimInput    service.CreateClaimInput
	page          service.Page
	gotOrderID    string
	gotChildID    string
	gotReason     string
	// calls records the called methods IN ORDER; it is needed to verify that
	// the cancel endpoint performs the read as well.
	calls []string
	// payment is the live payment view the fake reports.
	payment service.OrderPayment
	// paymentBound reports whether a collection is bound at all.
	paymentBound  bool
	timeline      []service.TimelineEntry
	timelineErr   error
	asOf          models.OrderAsOf
	asOfErr       error
	gotAsOfAt     time.Time
	credits       []models.OrderCreditLine
	creditErr     error
	cancels       []models.OrderLineCancellation
	cancelErr     error
	cancelInput   service.CancelOrderLineInput
	evidence      []models.ClaimEvidence
	evidenceErr   error
	evidenceInput service.AttachClaimEvidenceInput
	// gotEvidenceID is kept apart from gotChildID for the reason
	// gotReplacementID is: the delete route carries the claim's id AND the
	// evidence's, and reading the wrong one would delete nothing while
	// answering 204.
	gotEvidenceID string
	// paymentErr, when set, makes PaymentOf fail.
	paymentErr error
	// nextCursor is what the listing reports as the next page's position.
	nextCursor string

	// replacement is what the single-record replacement endpoints answer with,
	// and replacements is what the listing answers with.
	replacement      service.ReplacementRecord
	replacements     []models.Replacement
	replacementInput service.CreateReplacementInput
	// gotReplacementID is kept apart from gotChildID because the replacement
	// routes carry TWO record ids, and reading the claim's where the
	// replacement's belongs is exactly the mistake one field could not see.
	gotReplacementID string

	// margins is what PlacedMargins answers (ADR 0401), and marginIDs what it
	// was asked for. The read is not in calls: it rides on every admin order
	// read, and the sequences asserted there are about the order itself.
	margins   map[string]models.PlacedMargin
	marginIDs [][]string
}

// That the fake satisfies the surface the handler expects is verified at
// compile time.
var _ api.Orders = (*fakeOrders)(nil)

// record appends the call to the sequence.
func (f *fakeOrders) record(name string) { f.calls = append(f.calls, name) }

// GetOrder returns the order with its children.
func (f *fakeOrders) GetOrder(_ context.Context, orderID string) (models.OrderDetail, error) {
	f.record("GetOrder")
	f.gotOrderID = orderID
	return f.detail, f.err
}

// ListOrders returns the orders.
func (f *fakeOrders) ListOrders(_ context.Context, in service.ListOrdersInput) (service.OrderPage, error) {
	f.record("ListOrders")
	f.listInput = in

	return service.OrderPage{Items: f.orders, Count: f.count, NextCursor: f.nextCursor}, f.err
}

// CancelPlacedOrder cancels the order.
func (f *fakeOrders) CancelPlacedOrder(_ context.Context, orderID, reason string) error {
	f.record("CancelPlacedOrder")
	f.gotOrderID = orderID
	f.gotReason = reason
	return f.err
}

// Timeline returns the scripted timeline.
func (f *fakeOrders) Timeline(_ context.Context, _ string) ([]service.TimelineEntry, error) {
	return f.timeline, f.timelineErr
}

// OrderAsOf returns the scripted reading and keeps the moment it was asked at.
func (f *fakeOrders) OrderAsOf(_ context.Context, orderID string, at time.Time) (models.OrderAsOf, error) {
	f.calls = append(f.calls, "OrderAsOf")
	f.gotOrderID, f.gotAsOfAt = orderID, at

	return f.asOf, f.asOfErr
}

// AttachClaimEvidence records the scripted evidence.
//
// It keeps the claim id and the body it was given rather than answering from a
// script alone: the route carries TWO ids and the handler could read the
// order's where the claim's belongs, which a fake that ignored its arguments
// could not see.
func (f *fakeOrders) AttachClaimEvidence(
	_ context.Context, claimID string, in service.AttachClaimEvidenceInput,
) (models.ClaimEvidence, error) {
	f.record("AttachClaimEvidence")
	f.gotChildID = claimID
	f.evidenceInput = in

	if f.evidenceErr != nil {
		return models.ClaimEvidence{}, f.evidenceErr
	}
	evidence := models.ClaimEvidence{
		ID: "clev_1", OrderClaimID: claimID, UploadID: in.UploadID, Caption: in.Caption,
	}
	f.evidence = append(f.evidence, evidence)

	return evidence, nil
}

// ListClaimEvidence returns the evidence recorded so far.
func (f *fakeOrders) ListClaimEvidence(
	_ context.Context, claimID string,
) ([]models.ClaimEvidence, error) {
	f.record("ListClaimEvidence")
	f.gotChildID = claimID

	return f.evidence, f.evidenceErr
}

// DetachClaimEvidence forgets the scripted evidence.
func (f *fakeOrders) DetachClaimEvidence(_ context.Context, evidenceID string) error {
	f.record("DetachClaimEvidence")
	f.gotEvidenceID = evidenceID

	if f.evidenceErr != nil {
		return f.evidenceErr
	}
	f.evidence = nil

	return nil
}

// CreateCreditLine records the scripted credit.
func (f *fakeOrders) CreateCreditLine(
	_ context.Context, orderID string, in service.CreateCreditLineInput,
) (models.OrderCreditLine, error) {
	if f.creditErr != nil {
		return models.OrderCreditLine{}, f.creditErr
	}
	credit := models.OrderCreditLine{
		ID: "ocl_1", OrderID: orderID, Amount: in.Amount, Reason: in.Reason, Note: in.Note,
	}
	f.credits = append(f.credits, credit)

	return credit, nil
}

// ListCreditLines returns the credits recorded so far.
func (f *fakeOrders) ListCreditLines(
	_ context.Context, _ string,
) ([]models.OrderCreditLine, error) {
	return f.credits, f.creditErr
}

// CancelOrderLine records the write-off the handler asked for.
//
// The INPUT is kept, not just the answer: the handler's job is to turn a body
// into this struct, and a fake that dropped it would let a route send the wrong
// line id while every assertion still passed.
func (f *fakeOrders) CancelOrderLine(
	_ context.Context, _ string, in service.CancelOrderLineInput,
) (models.OrderLineCancellation, error) {
	f.cancelInput = in
	if f.cancelErr != nil {
		return models.OrderLineCancellation{}, f.cancelErr
	}
	cancellation := models.OrderLineCancellation{
		ID:              "olc_1",
		OrderLineItemID: in.OrderLineItemID,
		Quantity:        in.Quantity,
		Reason:          in.Reason,
		Note:            in.Note,
	}
	f.cancels = append(f.cancels, cancellation)

	return cancellation, nil
}

// ListLineCancellations returns the cancellations recorded so far.
func (f *fakeOrders) ListLineCancellations(
	_ context.Context, _ string,
) ([]models.OrderLineCancellation, error) {
	return f.cancels, f.cancelErr
}

// StorefrontTimeline returns the SAME scripted entries as Timeline, unfiltered.
//
// That is deliberate rather than lazy: WHICH moments cross is the service's
// decision and is proved there, while what this package owns is the SHAPE that
// crosses. Handing the handler a money entry it must not be able to publish is
// the only way to prove the shape carries no figure — a fake that filtered
// first would make that test unable to fail.
func (f *fakeOrders) StorefrontTimeline(
	_ context.Context, _ string,
) ([]service.TimelineEntry, error) {
	return f.timeline, f.timelineErr
}

// StorefrontAccess answers the scripted access, or that the token matched.
func (f *fakeOrders) StorefrontAccess(
	_ context.Context, orderID, token string,
) (service.StorefrontAccess, error) {
	f.record("StorefrontAccess")
	f.gotOrderID, f.gotToken = orderID, token
	if f.err != nil {
		return service.StorefrontAccess{}, f.err
	}
	if f.access != nil {
		return *f.access, nil
	}

	return service.StorefrontAccess{TokenMatches: true}, nil
}

// PaymentOf returns the scripted live payment view.
func (f *fakeOrders) PaymentOf(
	_ context.Context, _ string,
) (service.OrderPayment, bool, error) {
	if f.paymentErr != nil {
		return service.OrderPayment{}, false, f.paymentErr
	}

	return f.payment, f.paymentBound, nil
}

// CompleteOrder completes the order.
func (f *fakeOrders) CompleteOrder(_ context.Context, orderID string) (models.Order, error) {
	f.record("CompleteOrder")
	f.gotOrderID = orderID
	return f.order, f.err
}

// ArchiveOrder archives the order.
func (f *fakeOrders) ArchiveOrder(_ context.Context, orderID string) (models.Order, error) {
	f.record("ArchiveOrder")
	f.gotOrderID = orderID
	return f.order, f.err
}

// CreateReturnRecord opens a return record and answers it with soldFor.
func (f *fakeOrders) CreateReturnRecord(
	_ context.Context, in service.CreateReturnInput,
) (service.ReturnRecord, error) {
	f.record("CreateReturnRecord")
	f.returnInput = in
	if f.err != nil {
		return service.ReturnRecord{}, f.err
	}
	return service.ReturnRecord{Return: f.ret, SoldFor: f.soldFor}, nil
}

// GetReturn returns the return record.
func (f *fakeOrders) GetReturn(_ context.Context, returnID string) (models.Return, error) {
	f.record("GetReturn")
	f.gotChildID = returnID
	return f.ret, f.err
}

// ListReturns returns the return records.
func (f *fakeOrders) ListReturns(_ context.Context, orderID string, page service.Page) ([]models.Return, int64, error) {
	f.record("ListReturns")
	f.gotOrderID = orderID
	f.page = page
	return f.returns, f.count, f.err
}

// CancelReturn withdraws the return request.
func (f *fakeOrders) CancelReturn(_ context.Context, returnID string) (models.Return, error) {
	f.record("CancelReturn")
	f.gotChildID = returnID
	return f.ret, f.err
}

// ReturnsWithLines answers the returns with their Items and soldFor each; it
// is not recorded among the calls, being the answer's read rather than an act.
func (f *fakeOrders) ReturnsWithLines(_ context.Context, returns []models.Return) ([]service.ReturnRecord, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.linesErr != nil {
		return nil, f.linesErr
	}
	out := make([]service.ReturnRecord, 0, len(returns))
	for i := range returns {
		out = append(out, service.ReturnRecord{Return: returns[i], SoldFor: f.soldFor})
	}
	return out, nil
}

// CreateExchange opens an exchange record.
func (f *fakeOrders) CreateExchange(_ context.Context, in service.CreateExchangeInput) (models.Exchange, error) {
	f.record("CreateExchange")
	f.exchangeInput = in
	return f.exchange, f.err
}

// GetExchange returns the exchange record.
func (f *fakeOrders) GetExchange(_ context.Context, exchangeID string) (models.Exchange, error) {
	f.record("GetExchange")
	f.gotChildID = exchangeID
	return f.exchange, f.err
}

// ListExchanges returns the exchange records.
func (f *fakeOrders) ListExchanges(_ context.Context, orderID string, page service.Page) ([]models.Exchange, int64, error) {
	f.record("ListExchanges")
	f.gotOrderID = orderID
	f.page = page
	return f.exchanges, f.count, f.err
}

// CancelExchange withdraws the exchange request.
func (f *fakeOrders) CancelExchange(_ context.Context, exchangeID string) (models.Exchange, error) {
	f.record("CancelExchange")
	f.gotChildID = exchangeID
	return f.exchange, f.err
}

// CreateClaim opens a claim record.
func (f *fakeOrders) CreateClaim(_ context.Context, in service.CreateClaimInput) (models.Claim, error) {
	f.record("CreateClaim")
	f.claimInput = in
	return f.claim, f.err
}

// GetClaim returns the claim record.
func (f *fakeOrders) GetClaim(_ context.Context, claimID string) (models.Claim, error) {
	f.record("GetClaim")
	f.gotChildID = claimID
	return f.claim, f.err
}

// ListClaims returns the claim records.
func (f *fakeOrders) ListClaims(_ context.Context, orderID string, page service.Page) ([]models.Claim, int64, error) {
	f.record("ListClaims")
	f.gotOrderID = orderID
	f.page = page
	return f.claims, f.count, f.err
}

// CancelClaim withdraws the claim.
func (f *fakeOrders) CancelClaim(_ context.Context, claimID string) (models.Claim, error) {
	f.record("CancelClaim")
	f.gotChildID = claimID
	return f.claim, f.err
}

// PlacedMargins returns the scripted margins of the orders asked for.
func (f *fakeOrders) PlacedMargins(_ context.Context, orderIDs []string) (map[string]models.PlacedMargin, error) {
	f.marginIDs = append(f.marginIDs, orderIDs)
	out := map[string]models.PlacedMargin{}
	for _, id := range orderIDs {
		if m, ok := f.margins[id]; ok {
			out[id] = m
		}
	}
	return out, f.err
}

// sampleOrder is the order model used in the tests.
func sampleOrder() models.Order {
	return models.Order{
		ID:            "order_1",
		DisplayID:     1042,
		Status:        models.OrderPending,
		RegionID:      "reg_1",
		CustomerID:    "cus_1",
		Email:         "customer@example.com",
		CurrencyCode:  "TRY",
		CartID:        "cart_1",
		Subtotal:      3000,
		TaxTotal:      600,
		ShippingTotal: 2500,
		Total:         6100,
		PlacedAt:      time.Unix(0, 0).UTC(),
		CreatedAt:     time.Unix(0, 0).UTC(),
		UpdatedAt:     time.Unix(0, 0).UTC(),
	}
}

// sampleDetail is the order detail used in the tests.
func sampleDetail() models.OrderDetail {
	return models.OrderDetail{
		Order: sampleOrder(),
		Items: []models.OrderLineItem{{
			ID: "oli_1", OrderID: "order_1", VariantID: "variant_1",
			Title: "Red T-Shirt", Quantity: 3, UnitPrice: 1000,
			Subtotal: 3000, TaxTotal: 600, Total: 3600,
		}},
		Summary: models.OrderSummary{
			ID: "osum_1", OrderID: "order_1", PaidTotal: 6100,
		},
	}
}

// newRouter produces a router wired to the fake service.
func newRouter(svc api.Orders) chi.Router {
	return newRouterWithFlow(svc, &fakeReceiving{})
}

// newRouterWithFlow wires a router with the given service and return flow.
//
// The flow may be nil; the receive endpoint failing CLOSED without it can only
// be exercised that way.
func newRouterWithFlow(svc api.Orders, receiving api.ReturnReceiving) chi.Router {
	r := chi.NewRouter()
	api.New(svc, receiving, nil, nil).Routes(r)
	return r
}

// adminPrincipal is the default identity of the tests: a fully privileged admin
// user.
//
// The router is built DIRECTLY here, that is, corehttp.RequireAdmin is not in
// the chain and there is nobody to put the principal into the context. Because
// the admin endpoints are now protected with corehttp.RequireScope, a request
// without a principal returns 401 and the behavior the tests actually verify
// (envelope, status mapping, body decoding) would never get its turn. This is
// why the principal is added by the test itself; WHAT the tests verify does not
// change, only the missing identity is supplied.
func adminPrincipal() corehttp.Principal {
	return corehttp.Principal{
		ID:     "user_test",
		Kind:   "user",
		Scopes: []string{corehttp.ScopeAdmin},
	}
}

// doRequest calls the given path with a fully privileged principal and returns
// the response.
func doRequest(t *testing.T, r chi.Router, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	return doRequestAs(t, r, method, path, body, adminPrincipal())
}

// doRequestAs calls the given path with the specified principal and returns the
// response.
//
// It is separate for the tests that exercise scope enforcement: [doRequest]
// always calls fully privileged, here a narrowly scoped principal can be given.
func doRequestAs(
	t *testing.T, r chi.Router, method, path, body string, principal corehttp.Principal,
) *httptest.ResponseRecorder {
	t.Helper()

	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req = req.WithContext(corehttp.WithPrincipal(req.Context(), principal))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// decodeResponse decodes the response body into a map.
func decodeResponse(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()

	var out map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	return out
}

// TestOrderCreationEndpointDoesNotExist verifies that an order cannot be opened
// over HTTP.
//
// Had the endpoint been open, a client could have written an order with a total
// it determined itself — with a total of zero, for example; that the amounts
// correspond to the REAL prices can only be guaranteed by the complete_cart
// workflow.
func TestOrderCreationEndpointDoesNotExist(t *testing.T) {
	svc := &fakeOrders{}
	r := newRouter(svc)

	// Only GET is defined on /admin/v1/orders; chi turns the POST away with 405.
	rec := doRequest(t, r, http.MethodPost, "/admin/v1/orders", `{"region_id":"reg_1"}`)
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)

	// On the customer side this path has no method at all; the result is 404.
	rec = doRequest(t, r, http.MethodPost, "/store/v1/orders", `{"region_id":"reg_1"}`)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	assert.Empty(t, svc.calls, "no call should reach the service")
}

// TestStoreListEndpointDoesNotExist verifies that there is no list endpoint on
// the customer side.
//
// A list endpoint would turn knowing a single order id into reading every
// order; because authorization is left to Phase 8, this door is not opened at
// all today.
func TestStoreListEndpointDoesNotExist(t *testing.T) {
	svc := &fakeOrders{}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet, "/store/v1/orders", "")

	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Empty(t, svc.calls)
}

// TestAdminGetOrderEnvelope verifies the envelope of the single read.
func TestAdminGetOrderEnvelope(t *testing.T) {
	svc := &fakeOrders{detail: sampleDetail()}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet, "/admin/v1/orders/order_1", "")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "order_1", svc.gotOrderID)

	body := decodeResponse(t, rec)
	data, ok := body["data"].(map[string]any)
	require.True(t, ok, "the response has to come back in a data envelope")
	assert.Equal(t, float64(1042), data["display_id"])
	assert.Equal(t, "pending", data["status"])
	assert.Equal(t, float64(6100), data["total"])

	items, ok := data["items"].([]any)
	require.True(t, ok)
	assert.Len(t, items, 1)

	summary, ok := data["summary"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, float64(6100), summary["paid_total"])
	assert.Equal(t, float64(0), summary["outstanding"],
		"the outstanding amount has to be presented as derived")
}

// TestStoreGetOrderReturnsSameEnvelope verifies that the customer endpoint
// returns the same envelope.
func TestStoreGetOrderReturnsSameEnvelope(t *testing.T) {
	svc := &fakeOrders{detail: sampleDetail()}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet, "/store/v1/orders/order_1", "")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"StorefrontAccess", "GetOrder"}, svc.calls,
		"the access is decided before the order is read (ADR 0439)")
}

// TestAnOrderSaysWhetherItsPricesIncludeTax holds the flag on the record both
// surfaces share (ADR 0246): a reader of a line's unit price and subtotal needs
// it to tell a sticker whose tax is inside from one whose tax was added.
func TestAnOrderSaysWhetherItsPricesIncludeTax(t *testing.T) {
	detail := sampleDetail()
	detail.PricesIncludeTax = true
	for _, path := range []string{"/store/v1/orders/order_1", "/admin/v1/orders/order_1"} {
		rec := doRequest(t, newRouter(&fakeOrders{detail: detail}), http.MethodGet, path, "")
		require.Equal(t, http.StatusOK, rec.Code, path)
		data, ok := decodeResponse(t, rec)["data"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, true, data["prices_include_tax"], path)
	}
}

// TestAnAdditionSaysWhatItAddsTo holds the one field an addition carries beyond
// an ordinary order, on the record both surfaces share (ADR 0192), and keeps it
// off an order that adds to nothing.
func TestAnAdditionSaysWhatItAddsTo(t *testing.T) {
	detail := sampleDetail()
	detail.AddsToOrderID = "order_0"
	r := newRouter(&fakeOrders{detail: detail})

	rec := doRequest(t, r, http.MethodGet, "/store/v1/orders/order_1", "")
	require.Equal(t, http.StatusOK, rec.Code)
	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "order_0", data["adds_to_order_id"])

	rec = doRequest(t, newRouter(&fakeOrders{detail: sampleDetail()}), http.MethodGet,
		"/admin/v1/orders/order_1", "")
	require.Equal(t, http.StatusOK, rec.Code)
	data, ok = decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, data, "adds_to_order_id")
}

// TestAdminListOrders verifies the list envelope and the filters (plan
// Section 8).
func TestAdminListOrders(t *testing.T) {
	svc := &fakeOrders{orders: []models.Order{sampleOrder()}, count: 7}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet,
		"/admin/v1/orders?limit=2&offset=4&customer_id=cus_1&region_id=reg_1&status=pending"+
			"&adds_to_order_id=order_0", "")

	require.Equal(t, http.StatusOK, rec.Code)

	body := decodeResponse(t, rec)
	assert.Equal(t, float64(7), body["count"], "count has to be the total of the FILTER")
	assert.Equal(t, float64(4), body["offset"])
	assert.Equal(t, float64(2), body["limit"])
	data, ok := body["data"].([]any)
	require.True(t, ok)
	assert.Len(t, data, 1)

	require.NotNil(t, svc.listInput.CustomerID)
	assert.Equal(t, "cus_1", *svc.listInput.CustomerID)
	require.NotNil(t, svc.listInput.RegionID)
	assert.Equal(t, "reg_1", *svc.listInput.RegionID)
	require.NotNil(t, svc.listInput.Status)
	assert.Equal(t, models.OrderPending, *svc.listInput.Status)
	require.NotNil(t, svc.listInput.AddsToOrderID)
	assert.Equal(t, "order_0", *svc.listInput.AddsToOrderID)
	assert.Equal(t, int64(2), svc.listInput.Page.Limit)
	assert.Equal(t, int64(4), svc.listInput.Page.Offset)
}

// TestAdminListOrdersAwaitingTheirPayment is ADR 0294's parameter: true and
// false reach the service, nothing leaves the filter off, and anything else is
// refused before the service is asked.
func TestAdminListOrdersAwaitingTheirPayment(t *testing.T) {
	for query, want := range map[string]*bool{
		"?awaiting_payment=true": new(true), "?awaiting_payment=false": new(false), "": nil,
	} {
		svc := &fakeOrders{orders: []models.Order{sampleOrder()}, count: 1}
		rec := doRequest(t, newRouter(svc), http.MethodGet, "/admin/v1/orders"+query, "")

		require.Equal(t, http.StatusOK, rec.Code, query)
		assert.Equal(t, want, svc.listInput.AwaitingPayment, query)
	}

	svc := &fakeOrders{}
	rec := doRequest(t, newRouter(svc), http.MethodGet, "/admin/v1/orders?awaiting_payment=soon", "")
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	assert.Nil(t, svc.listInput.AwaitingPayment, "the service was not asked")
}

// TestAdminListOrdersPlacedByAnOperator is ADR 0298's parameter: true and false
// reach the service, nothing leaves the filter off, and anything else is
// refused before the service is asked.
func TestAdminListOrdersPlacedByAnOperator(t *testing.T) {
	for query, want := range map[string]*bool{
		"?placed_by_operator=true": new(true), "?placed_by_operator=false": new(false), "": nil,
	} {
		svc := &fakeOrders{orders: []models.Order{sampleOrder()}, count: 1}
		rec := doRequest(t, newRouter(svc), http.MethodGet, "/admin/v1/orders"+query, "")

		require.Equal(t, http.StatusOK, rec.Code, query)
		assert.Equal(t, want, svc.listInput.PlacedByOperator, query)
	}

	svc := &fakeOrders{}
	rec := doRequest(t, newRouter(svc), http.MethodGet, "/admin/v1/orders?placed_by_operator=often", "")
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	assert.Nil(t, svc.listInput.PlacedByOperator, "the service was not asked")
}

// TestAdminListOrdersDefaultLimit verifies that on a request without a limit the
// response shows the limit that is REALLY applied.
func TestAdminListOrdersDefaultLimit(t *testing.T) {
	svc := &fakeOrders{}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet, "/admin/v1/orders", "")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, float64(service.DefaultLimit), decodeResponse(t, rec)["limit"])
	assert.Equal(t, service.DefaultLimit, svc.listInput.Page.Limit)
}

// TestAdminListOrdersMalformedParameter rejects non-numeric paging.
func TestAdminListOrdersMalformedParameter(t *testing.T) {
	svc := &fakeOrders{}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet, "/admin/v1/orders?limit=many", "")

	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	assert.Empty(t, svc.calls, "on an invalid parameter the service must not be reached")
}

// TestAdminCancelWorksWithoutBody verifies that a cancel without a reason is
// accepted.
func TestAdminCancelWorksWithoutBody(t *testing.T) {
	svc := &fakeOrders{detail: sampleDetail()}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost, "/admin/v1/orders/order_1/cancel", "")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "", svc.gotReason)
	assert.Equal(t, []string{"CancelPlacedOrder", "GetOrder"}, svc.calls,
		"after the cancel the CURRENT state of the order has to be read")
}

// TestAdminCancelPassesReason verifies that the reason in the body reaches the
// service.
func TestAdminCancelPassesReason(t *testing.T) {
	svc := &fakeOrders{detail: sampleDetail()}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost, "/admin/v1/orders/order_1/cancel",
		`{"reason":"payment declined"}`)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "payment declined", svc.gotReason)
}

// TestAdminCancelRejectsUnknownField verifies that no field is silently
// swallowed.
func TestAdminCancelRejectsUnknownField(t *testing.T) {
	svc := &fakeOrders{detail: sampleDetail()}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost, "/admin/v1/orders/order_1/cancel",
		`{"resaon":"a typo"}`)

	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	assert.Empty(t, svc.calls)
}

// TestAdminCancelExchangeReachesTheService binds the exchange's only
// transition to a caller.
//
// Binding it is half of closing D4 and not a formality: the column audit reads
// the .sql files and not the call graph, so an UPDATE that no route can reach
// would turn the audit green while leaving the column exactly as unwritable as
// it was. This test is what says a caller exists.
//
// It answers with the RECORD and not the order — unlike complete and archive,
// which re-read the order — because withdrawing a request changes nothing about
// the order it hangs off.
func TestAdminCancelExchangeReachesTheService(t *testing.T) {
	moment := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	svc := &fakeOrders{exchange: models.Exchange{
		ID: "exch_1", OrderID: "order_1", Status: models.ExchangeCanceled,
		DifferenceDue: -500, CanceledAt: &moment,
	}}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost,
		"/admin/v1/orders/order_1/exchanges/exch_1/cancel", "")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"CancelExchange"}, svc.calls)
	assert.Equal(t, "exch_1", svc.gotChildID)

	var body struct {
		Data struct {
			Status      string     `json:"status"`
			CanceledAt  *time.Time `json:"canceled_at"`
			CompletedAt *time.Time `json:"completed_at"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "canceled", body.Data.Status)
	require.NotNil(t, body.Data.CanceledAt, "the moment has to reach the client")
	assert.Nil(t, body.Data.CompletedAt,
		"the field is gone from the DTO; a client must not be able to read one")
}

// TestAdminCancelReturnReachesTheService is D17's return half.
//
// [service.Service.CancelReturn] existed in full — query, repository method,
// transition table — and no HTTP caller reached it, so
// order_returns.canceled_at was NULL on every row that has ever existed. This
// test is what says a caller exists.
//
// Like the exchange's cancel it answers with the RECORD and not the order: the
// order is unchanged by a request that was taken back.
func TestAdminCancelReturnReachesTheService(t *testing.T) {
	moment := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	svc := &fakeOrders{ret: models.Return{
		ID: "ret_1", OrderID: "order_1", Status: models.ReturnCanceled,
		RefundAmount: 1000, CanceledAt: &moment,
	}}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost,
		"/admin/v1/orders/order_1/returns/ret_1/cancel", "")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"CancelReturn"}, svc.calls,
		"withdrawing reaches the service directly; it moves no stock, so no flow is in the way")
	assert.Equal(t, "ret_1", svc.gotChildID)

	var body struct {
		Data struct {
			Status     string     `json:"status"`
			CanceledAt *time.Time `json:"canceled_at"`
			ReceivedAt *time.Time `json:"received_at"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "canceled", body.Data.Status)
	require.NotNil(t, body.Data.CanceledAt, "the moment has to reach the client")
	assert.Nil(t, body.Data.ReceivedAt, "a withdrawn request never received anything")
}

// TestAdminCancelClaimReachesTheService is D17's claim half.
//
// Before this route the claim record had exactly ONE exit — settling — and that
// one refuses everything but a "requested" claim of type "refund". A claim
// opened against the wrong order therefore had no exit at all.
func TestAdminCancelClaimReachesTheService(t *testing.T) {
	moment := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	svc := &fakeOrders{claim: models.Claim{
		ID: "clm_1", OrderID: "order_1", Type: models.ClaimRefund,
		Status: models.ClaimCanceled, RefundAmount: 500, CanceledAt: &moment,
	}}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost,
		"/admin/v1/orders/order_1/claims/clm_1/cancel", "")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"CancelClaim"}, svc.calls,
		"withdrawing settles nothing, so it does not go through the settling flow")
	assert.Equal(t, "clm_1", svc.gotChildID)

	var body struct {
		Data struct {
			Status      string     `json:"status"`
			CanceledAt  *time.Time `json:"canceled_at"`
			CompletedAt *time.Time `json:"completed_at"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "canceled", body.Data.Status)
	require.NotNil(t, body.Data.CanceledAt)
	assert.Nil(t, body.Data.CompletedAt, "a withdrawn claim was never met")
}

// TestTheAfterSalesCancelsAreWriteScoped is the guard half of the two endpoints
// above.
//
// Binding a transition to a route without its scope would have been the worse
// half of the fix: an identity granted for reporting could then release a
// line's returnable quantity, or close a claim the shop still owes money on.
// The read scope is used deliberately rather than an empty one — an empty scope
// list fails on EVERY admin endpoint and would not show that the refusal comes
// from the read/write DISTINCTION.
func TestTheAfterSalesCancelsAreWriteScoped(t *testing.T) {
	for name, path := range map[string]string{
		"return":   "/admin/v1/orders/order_1/returns/ret_1/cancel",
		"claim":    "/admin/v1/orders/order_1/claims/clm_1/cancel",
		"exchange": "/admin/v1/orders/order_1/exchanges/exch_1/cancel",
	} {
		t.Run(name, func(t *testing.T) {
			svc := &fakeOrders{}
			r := newRouter(svc)

			rec := doRequestAs(t, r, http.MethodPost, path, "", readOnlyPrincipal())

			require.Equal(t, http.StatusForbidden, rec.Code)
			assert.Empty(t, svc.calls,
				"when the scope is insufficient the service must not be reached at all")
		})
	}
}

// TestAdminCompleteAndArchive verifies that the transition endpoints reach the
// service.
func TestAdminCompleteAndArchive(t *testing.T) {
	cases := map[string]struct {
		path string
		call string
	}{
		"complete": {path: "/admin/v1/orders/order_1/complete", call: "CompleteOrder"},
		"archive":  {path: "/admin/v1/orders/order_1/archive", call: "ArchiveOrder"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			svc := &fakeOrders{detail: sampleDetail()}
			r := newRouter(svc)

			rec := doRequest(t, r, http.MethodPost, tc.path, "")

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, []string{tc.call, "GetOrder"}, svc.calls)
		})
	}
}

// TestErrorKindsMapToStatusCodes verifies that the handler DOES NOT CHOOSE the
// status code, that the core/errors kind is mapped (plan Section 8).
func TestErrorKindsMapToStatusCodes(t *testing.T) {
	cases := map[string]struct {
		err    error
		status int
	}{
		"not found": {err: errors.NotFound("order_not_found", "missing"), status: http.StatusNotFound},
		"conflict":  {err: errors.Conflict("order_not_pending", "not allowed"), status: http.StatusConflict},
		"invalid":   {err: errors.Invalid("order_invalid_input", "bad input"), status: http.StatusUnprocessableEntity},
		"internal":  {err: errors.Internal("order_query_failed", "blew up"), status: http.StatusInternalServerError},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			svc := &fakeOrders{err: tc.err}
			r := newRouter(svc)

			rec := doRequest(t, r, http.MethodGet, "/admin/v1/orders/order_1", "")

			assert.Equal(t, tc.status, rec.Code)
			body := decodeResponse(t, rec)
			_, ok := body["error"].(map[string]any)
			assert.True(t, ok, "the error body has to come back in an error envelope")
		})
	}
}

// TestAdminCreateReturn verifies the body and the status code of the return
// endpoint.
func TestAdminCreateReturn(t *testing.T) {
	svc := &fakeOrders{ret: models.Return{
		ID: "ret_1", OrderID: "order_1", Status: models.ReturnRequested, RefundAmount: 3600,
	}}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost, "/admin/v1/orders/order_1/returns",
		`{"refund_amount":3600,"reason":"the size did not fit","note":"","metadata":{"channel":"support"},`+
			`"lines":[{"order_line_item_id":"oli_1","quantity":2,"refund_amount":3600}]}`)

	require.Equal(t, http.StatusCreated, rec.Code)
	assert.Equal(t, "order_1", svc.returnInput.OrderID)
	assert.Equal(t, int64(3600), svc.returnInput.RefundAmount)
	assert.Equal(t, []service.ReturnLineInput{{OrderLineItemID: "oli_1", Quantity: 2, RefundAmount: 3600}},
		svc.returnInput.Lines, "an operator's return names what comes back, as the shopper's does (D186)")
	assert.Equal(t, "the size did not fit", svc.returnInput.Reason)
	assert.Equal(t, map[string]any{"channel": "support"}, svc.returnInput.Metadata)

	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "ret_1", data["id"])
	assert.Equal(t, "requested", data["status"])
}

// TestAdminListReturns verifies the list envelope.
func TestAdminListReturns(t *testing.T) {
	svc := &fakeOrders{
		returns: []models.Return{{ID: "ret_1", OrderID: "order_1", Status: models.ReturnRequested}},
		count:   1,
	}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet, "/admin/v1/orders/order_1/returns?limit=10", "")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, int64(10), svc.page.Limit)
	body := decodeResponse(t, rec)
	assert.Equal(t, float64(1), body["count"])
}

// TestAdminAfterSalesSingleRead verifies that the three single-read endpoints
// fetch the record by its id.
//
// The order id in the path does not verify the OWNER of the record; only the
// record's own id goes to the service (see the rationale of
// [api.Handler.adminGetReturn]).
func TestAdminAfterSalesSingleRead(t *testing.T) {
	cases := map[string]struct {
		path  string
		call  string
		id    string
		field string
		value any
	}{
		"return": {
			path: "/admin/v1/orders/order_1/returns/ret_1", call: "GetReturn",
			id: "ret_1", field: "status", value: "requested",
		},
		"exchange": {
			path: "/admin/v1/orders/order_1/exchanges/exch_1", call: "GetExchange",
			id: "exch_1", field: "difference_due", value: float64(-500),
		},
		"claim": {
			path: "/admin/v1/orders/order_1/claims/claim_1", call: "GetClaim",
			id: "claim_1", field: "type", value: "refund",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			svc := &fakeOrders{
				ret: models.Return{
					ID: "ret_1", OrderID: "order_1", Status: models.ReturnRequested,
				},
				exchange: models.Exchange{
					ID: "exch_1", OrderID: "order_1",
					Status: models.ExchangeRequested, DifferenceDue: -500,
				},
				claim: models.Claim{
					ID: "claim_1", OrderID: "order_1", Type: models.ClaimRefund,
					Status: models.ClaimRequested,
				},
			}
			r := newRouter(svc)

			rec := doRequest(t, r, http.MethodGet, tc.path, "")

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, []string{tc.call}, svc.calls)
			assert.Equal(t, tc.id, svc.gotChildID)

			data, ok := decodeResponse(t, rec)["data"].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, tc.id, data["id"])
			assert.Equal(t, tc.value, data[tc.field])
		})
	}
}

// TestAReturnRecordPublishesItsLinesAndWhatTheySoldFor is ADR 0433: the
// record names the lines coming back and the figure its refunds are held to,
// on a single read and on the listing, and a return naming no line publishes
// an empty list rather than none.
func TestAReturnRecordPublishesItsLinesAndWhatTheySoldFor(t *testing.T) {
	ret := models.Return{
		ID: "ret_1", OrderID: "order_1", Status: models.ReturnReceived,
		Items: []models.ReturnItem{{OrderLineItemID: "oli_1", Quantity: 2, RefundAmount: 300}},
	}
	svc := &fakeOrders{ret: ret, returns: []models.Return{ret, {ID: "ret_2", OrderID: "order_1"}},
		count: 2, soldFor: 7_200}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet, "/admin/v1/orders/order_1/returns/ret_1", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.InDelta(t, 7_200, data["sold_for"], 0)
	assert.Equal(t, []any{map[string]any{
		"order_line_item_id": "oli_1", "quantity": float64(2), "refund_amount": float64(300),
	}}, data["lines"])

	rec = doRequest(t, r, http.MethodGet, "/admin/v1/orders/order_1/returns", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	page, ok := decodeResponse(t, rec)["data"].([]any)
	require.True(t, ok)
	require.Len(t, page, 2)
	second, ok := page[1].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, []any{}, second["lines"])
	assert.InDelta(t, 7_200, second["sold_for"], 0)
}

// TestAReturnWrittenIsAnsweredEvenWhenItsLinesCannotBeReadAfter: an answer to
// a committed write is not a 500 that invites a retry opening a second return.
// An opening answers from what its write holds and reads nothing after it; a
// withdrawal whose lines cannot be read after it answers the record without
// them, and says so.
func TestAReturnWrittenIsAnsweredEvenWhenItsLinesCannotBeReadAfter(t *testing.T) {
	ret := models.Return{
		ID: "ret_1", OrderID: "order_1", Status: models.ReturnRequested,
		Items: []models.ReturnItem{{OrderLineItemID: "oli_1", Quantity: 1}},
	}
	down := errors.Internal("order_query_failed", "the lines could not be read")

	for name, open := range map[string]func(r chi.Router) *httptest.ResponseRecorder{
		"admin": func(r chi.Router) *httptest.ResponseRecorder {
			return doRequest(t, r, http.MethodPost, "/admin/v1/orders/order_1/returns",
				`{"lines":[{"order_line_item_id":"oli_1","quantity":1}]}`)
		},
		"storefront": func(r chi.Router) *httptest.ResponseRecorder {
			return doRequestAs(t, r, http.MethodPost, "/store/v1/orders/order_1/returns",
				`{"lines":[{"order_line_item_id":"oli_1","quantity":1}]}`, corehttp.Principal{})
		},
	} {
		svc := &fakeOrders{ret: ret, soldFor: 3_600, linesErr: down}
		rec := open(newRouter(svc))

		require.Equal(t, http.StatusCreated, rec.Code, "%s: %s", name, rec.Body.String())
		data, ok := decodeResponse(t, rec)["data"].(map[string]any)
		require.True(t, ok, name)
		assert.Equal(t, "ret_1", data["id"], name)
		assert.InDelta(t, 3_600, data["sold_for"], 0, "%s: the opening's own figure", name)
		assert.Len(t, data["lines"], 1, name)
		assert.Nil(t, data["warnings"], name)
	}

	svc := &fakeOrders{ret: models.Return{ID: "ret_1", OrderID: "order_1", Status: models.ReturnCanceled},
		linesErr: down}
	rec := doRequest(t, newRouter(svc), http.MethodPost, "/admin/v1/orders/order_1/returns/ret_1/cancel", "")

	require.Equal(t, http.StatusOK, rec.Code, "the withdrawal was written: %s", rec.Body.String())
	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "canceled", data["status"])
	assert.NotContains(t, data, "lines", "lines not read are not published as none")
	assert.NotContains(t, data, "sold_for")
	assert.NotEmpty(t, data["warnings"], "the answer says what it could not read")
}

// TestAdminAfterSalesSingleReadNotFound verifies that a missing record returns
// 404.
func TestAdminAfterSalesSingleReadNotFound(t *testing.T) {
	svc := &fakeOrders{err: errors.NotFound("order_return_not_found", "return record not found")}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet, "/admin/v1/orders/order_1/returns/ret_MISSING", "")

	assert.Equal(t, http.StatusNotFound, rec.Code)
}

// TestAdminCreateExchange verifies that a NEGATIVE difference is carried on the
// exchange endpoint.
func TestAdminCreateExchange(t *testing.T) {
	svc := &fakeOrders{exchange: models.Exchange{
		ID: "exch_1", OrderID: "order_1", Status: models.ExchangeRequested, DifferenceDue: -500,
	}}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost, "/admin/v1/orders/order_1/exchanges",
		`{"difference_due":-500,"note":"with the cheaper model"}`)

	require.Equal(t, http.StatusCreated, rec.Code)
	assert.Equal(t, int64(-500), svc.exchangeInput.DifferenceDue)

	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, float64(-500), data["difference_due"])
}

// TestAdminCreateClaimRequiresType verifies that the type field cannot be left
// empty.
//
// Picking a default type would mean deciding on the client's behalf how the
// request is to be met.
func TestAdminCreateClaimRequiresType(t *testing.T) {
	svc := &fakeOrders{}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost, "/admin/v1/orders/order_1/claims",
		`{"refund_amount":100}`)

	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	assert.Empty(t, svc.calls, "without a type the service must not be reached")
}

// TestAdminCreateClaim verifies that the claim endpoint carries its body.
func TestAdminCreateClaim(t *testing.T) {
	svc := &fakeOrders{claim: models.Claim{
		ID: "claim_1", OrderID: "order_1", Type: models.ClaimRefund,
		Status: models.ClaimRequested, RefundAmount: 1200,
	}}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost, "/admin/v1/orders/order_1/claims",
		`{"type":"refund","refund_amount":1200,"reason":"it arrived broken"}`)

	require.Equal(t, http.StatusCreated, rec.Code)
	assert.Equal(t, models.ClaimRefund, svc.claimInput.Type)
	assert.Equal(t, int64(1200), svc.claimInput.RefundAmount)

	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "refund", data["type"])
}

// readOnlyPrincipal returns an admin identity carrying only [api.ScopeRead].
func readOnlyPrincipal() corehttp.Principal {
	return corehttp.Principal{
		ID:     "user_readonly",
		Kind:   "user",
		Scopes: []string{api.ScopeRead},
	}
}

// TestReadOnlyPrincipalGets403OnWriteEndpoint verifies that the read scope does
// not suffice for writing.
//
// The endpoint here is an order CANCELLATION and it is irreversible: an order
// whose payment has been captured gets closed. Without scope enforcement,
// authentication alone would stand in for authorization and an identity granted
// for reporting could cancel the order.
func TestReadOnlyPrincipalGets403OnWriteEndpoint(t *testing.T) {
	svc := &fakeOrders{}
	r := newRouter(svc)

	rec := doRequestAs(t, r, http.MethodPost, "/admin/v1/orders/order_1/cancel", "", readOnlyPrincipal())

	require.Equal(t, http.StatusForbidden, rec.Code)
	assert.Empty(t, svc.calls, "when the scope is insufficient the service must not be reached at all")

	errBody, ok := decodeResponse(t, rec)["error"].(map[string]any)
	require.True(t, ok, "an error envelope was expected: %s", rec.Body.String())
	assert.Equal(t, corehttp.CodeForbidden, errBody["code"])
}

// TestReadOnlyPrincipalPassesOnReadEndpoint verifies that the same identity
// passes on a read endpoint.
//
// This is the test that accompanies it as a pair: an endpoint returning 403
// could also have stemmed from the scope map being too narrow. That the same
// identity passes on the read shows that the refusal comes from the scope
// DISTINCTION.
func TestReadOnlyPrincipalPassesOnReadEndpoint(t *testing.T) {
	svc := &fakeOrders{
		orders: []models.Order{{ID: "order_1", Status: models.OrderPending}},
		count:  1,
	}
	r := newRouter(svc)

	rec := doRequestAs(t, r, http.MethodGet, "/admin/v1/orders", "", readOnlyPrincipal())

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"ListOrders"}, svc.calls)
}

// TestPrincipalWithoutScopesCannotOpenAdminEndpoint verifies that an admin user
// whose scopes were left EMPTY can reach no admin endpoint.
//
// The identity is valid — it can log in, it is known who it is — but it has no
// scope. Without this distinction, a user whose scope list was left empty would
// be believed to "reach nothing" while being able to read and close orders.
func TestPrincipalWithoutScopesCannotOpenAdminEndpoint(t *testing.T) {
	svc := &fakeOrders{}
	noScopes := corehttp.Principal{ID: "user_empty", Kind: "user", Scopes: []string{}}
	r := newRouter(svc)

	for _, tc := range []struct {
		name   string
		method string
		path   string
	}{
		{name: "read", method: http.MethodGet, path: "/admin/v1/orders"},
		{name: "write", method: http.MethodPost, path: "/admin/v1/orders/order_1/complete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doRequestAs(t, r, tc.method, tc.path, "", noScopes)

			assert.Equal(t, http.StatusForbidden, rec.Code)
		})
	}
	assert.Empty(t, svc.calls, "for a principal without scopes the service must not be reached at all")
}

// TestRequestWithoutPrincipalGets401 verifies that a request with no identity at
// all gets 401, NOT 403.
//
// The distinction is meaningful for the client: 401 means "tell me who you are"
// (try again with an identity), 403 means "I know who you are but you have no
// scope" (there is no point in trying again).
func TestRequestWithoutPrincipalGets401(t *testing.T) {
	svc := &fakeOrders{}
	r := newRouter(svc)

	req := httptest.NewRequest(http.MethodGet, "/admin/v1/orders", strings.NewReader(""))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, svc.calls)
}

// TestStorefrontEndpointRequiresNoScope verifies that the storefront endpoint
// works with an identity that carries no scope.
//
// The identity of /store/v1 is the publishable key and that key by definition
// CARRIES NO scope. Closing the storefront endpoint too while adding the admin
// scopes would have brought the whole storefront down.
func TestStorefrontEndpointRequiresNoScope(t *testing.T) {
	svc := &fakeOrders{detail: models.OrderDetail{Order: models.Order{ID: "order_1"}}}
	storefront := corehttp.Principal{ID: "pk_1", Kind: "api_key", Scopes: []string{}}
	r := newRouter(svc)

	rec := doRequestAs(t, r, http.MethodGet, "/store/v1/orders/order_1", "", storefront)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"StorefrontAccess", "GetOrder"}, svc.calls)
}

// TestTheOrdersLivePaymentIsReadable is the read the "order_payment" link was
// declared for.
//
// Two godocs named that link before it existed — the payment module's query
// provider ("an order listing sees the order's payment status through this
// provider and the order_payment link") and the order module's package doc.
// Nothing declared it, nothing wrote it, and nothing read it. This is the read.
func TestTheOrdersLivePaymentIsReadable(t *testing.T) {
	svc := &fakeOrders{
		paymentBound: true,
		payment: service.OrderPayment{
			CollectionID:     "pcol_1",
			Status:           "captured",
			Amount:           6100,
			AuthorizedAmount: 0,
			CapturedAmount:   6100,
			RefundedAmount:   0,
			CurrencyCode:     "TRY",
		},
	}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet, "/admin/v1/orders/order_1/payment", "")

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	payload := decodeResponse(t, rec)
	data, ok := payload["data"].(map[string]any)
	require.True(t, ok, rec.Body.String())
	assert.Equal(t, "pcol_1", data["payment_collection_id"])
	assert.Equal(t, "captured", data["status"])
	assert.InDelta(t, 6100, data["captured_amount"], 0.0)
	assert.Equal(t, "TRY", data["currency_code"])
}

// TestAnOrderWithNoPaymentIsNotTheSameAsNoOrder keeps the two apart.
//
// An order can genuinely have no collection: the saga binds it AFTER the order
// is written, so a checkout that died in between leaves one. A client that
// could not tell that from "there is no such order" would treat a half-finished
// checkout as a missing record.
func TestAnOrderWithNoPaymentIsNotTheSameAsNoOrder(t *testing.T) {
	svc := &fakeOrders{paymentBound: false}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet, "/admin/v1/orders/order_1/payment", "")

	require.Equal(t, http.StatusNotFound, rec.Code)
	payload := decodeResponse(t, rec)
	failure, ok := payload["error"].(map[string]any)
	require.True(t, ok, rec.Body.String())
	assert.Equal(t, "order_payment_unbound", failure["code"],
		"the code has to say WHICH thing is missing")
}

// fakeReceiving is the return flow's stand-in.
type fakeReceiving struct {
	// withdrawCalls, gotWithdrawID and withdrawErr script WithdrawReplacement
	// (ADR 0237).
	withdrawCalls int
	gotWithdrawID string
	withdrawErr   error

	lines    int
	units    int64
	warnings []string
	err      error

	gotReturnID   string
	gotLocationID string
	calls         int

	fundErr             error
	fundCalls           int
	refundExchangeErr   error
	refundExchangeCalls int
	gotExchangeID       string
	gotCollectionID     string

	refunded       int64
	recorded       bool
	refundWarnings []string
	refundErr      error
	refundCalls    int
	gotAmount      int64
	gotReason      string
	settleCalls    int
	gotClaimID     string

	// The dispatch half of the flow.
	dispatchParcel  string
	dispatchUnits   int64
	dispatchAlready bool
	dispatchErr     error
	dispatchCalls   int
	gotDispatchID   string
}

// DispatchReplacement records the call and returns the scripted outcome.
func (f *fakeReceiving) DispatchReplacement(
	_ context.Context, replacementID string,
) (fulfillmentID string, sentUnits int64, alreadySent bool, err error) {
	f.dispatchCalls++
	f.gotDispatchID = replacementID
	if f.dispatchErr != nil {
		return "", 0, false, f.dispatchErr
	}

	return f.dispatchParcel, f.dispatchUnits, f.dispatchAlready, nil
}

// WithdrawReplacement records the call and returns the scripted outcome.
func (f *fakeReceiving) WithdrawReplacement(_ context.Context, replacementID string) error {
	f.withdrawCalls++
	f.gotWithdrawID = replacementID

	return f.withdrawErr
}

// SettleClaim records the call and returns the scripted outcome.

func (f *fakeReceiving) SettleClaim(
	_ context.Context, claimID string, amount int64, reason string,
) (refunded int64, summaryRecorded bool, warnings []string, err error) {
	f.settleCalls++
	f.gotClaimID, f.gotAmount, f.gotReason = claimID, amount, reason
	if f.refundErr != nil {
		return 0, false, nil, f.refundErr
	}

	return f.refunded, f.recorded, f.refundWarnings, nil
}

// RefundExchangeDifference records the refund-and-withdraw call.
func (f *fakeReceiving) RefundExchangeDifference(_ context.Context, exchangeID, reason string) error {
	f.refundExchangeCalls++
	f.gotExchangeID, f.gotReason = exchangeID, reason

	return f.refundExchangeErr
}

// FundExchangeDifference records which collection answers the difference.
func (f *fakeReceiving) FundExchangeDifference(_ context.Context, exchangeID, collectionID string) error {
	f.fundCalls++
	f.gotExchangeID, f.gotCollectionID = exchangeID, collectionID

	return f.fundErr
}

// RefundReturn records the call and returns the scripted outcome.
func (f *fakeReceiving) RefundReturn(
	_ context.Context, returnID string, amount int64, reason string,
) (refunded int64, summaryRecorded bool, warnings []string, err error) {
	f.refundCalls++
	f.gotReturnID, f.gotAmount, f.gotReason = returnID, amount, reason
	if f.refundErr != nil {
		return 0, false, nil, f.refundErr
	}

	return f.refunded, f.recorded, f.refundWarnings, nil
}

// ReceiveReturn records the call and returns the scripted outcome.
func (f *fakeReceiving) ReceiveReturn(
	_ context.Context, returnID, locationID string,
) (restockedLines int, restockedUnits int64, warnings []string, err error) {
	f.calls++
	f.gotReturnID, f.gotLocationID = returnID, locationID
	if f.err != nil {
		return 0, 0, nil, f.err
	}

	return f.lines, f.units, f.warnings, nil
}

// TestReceivingAReturnGoesTHROUGHTheFlow is why the endpoint is not bound to
// the service method.
//
// Receiving has two halves: the record says the goods arrived, the stock goes
// back. The second reaches the inventory module, which this one does not know,
// so an endpoint on the service would stamp the first and silently skip the
// second.
func TestReceivingAReturnGoesTHROUGHTheFlow(t *testing.T) {
	flow := &fakeReceiving{lines: 2, units: 3}
	r := newRouterWithFlow(&fakeOrders{}, flow)

	rec := doRequest(t, r, http.MethodPost,
		"/admin/v1/orders/order_1/returns/ret_1/receive", `{"location_id":"sloc_main"}`)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 1, flow.calls)
	assert.Equal(t, "ret_1", flow.gotReturnID)
	assert.Equal(t, "sloc_main", flow.gotLocationID)

	payload := decodeResponse(t, rec)
	data, ok := payload["data"].(map[string]any)
	require.True(t, ok, rec.Body.String())
	assert.InDelta(t, 2, data["restocked_lines"], 0.0)
	assert.InDelta(t, 3, data["restocked_units"], 0.0)
}

// TestAReceiptWithWarningsIsStillASuccess is not a contradiction.
//
// The goods arrived and the record says so; something about the stock needs a
// human. Refusing the receipt would deny a physical fact and leave the operator
// with no record to work from.
func TestAReceiptWithWarningsIsStillASuccess(t *testing.T) {
	flow := &fakeReceiving{
		lines:    1,
		units:    1,
		warnings: []string{"variant var_a has no inventory item; its stock was not put back"},
	}
	r := newRouterWithFlow(&fakeOrders{}, flow)

	rec := doRequest(t, r, http.MethodPost,
		"/admin/v1/orders/order_1/returns/ret_1/receive", `{"location_id":"sloc_main"}`)

	require.Equal(t, http.StatusOK, rec.Code)
	payload := decodeResponse(t, rec)
	data, ok := payload["data"].(map[string]any)
	require.True(t, ok, rec.Body.String())
	warnings, ok := data["warnings"].([]any)
	require.True(t, ok, "a warning must reach the operator, not only the log")
	assert.Len(t, warnings, 1)
}

// TestAReturnIsNotReceivedWithoutTheFlow pins the fail-closed branch.
//
// Recording the receipt and skipping the stock would put the goods in the
// warehouse while the count says they are not there — with a record claiming
// the receipt succeeded.
func TestAReturnIsNotReceivedWithoutTheFlow(t *testing.T) {
	svc := &fakeOrders{}
	r := newRouterWithFlow(svc, nil)

	rec := doRequest(t, r, http.MethodPost,
		"/admin/v1/orders/order_1/returns/ret_1/receive", `{"location_id":"sloc_main"}`)

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Empty(t, svc.calls, "nothing may be written when the stock cannot follow")
}

// TestRefundingAReturnGoesTHROUGHTheFlow keeps the money on the same path as
// the stock.
//
// The refund reaches the payment module and the recording reaches this one; an
// endpoint bound to either alone would do half of it.
func TestRefundingAReturnGoesTHROUGHTheFlow(t *testing.T) {
	flow := &fakeReceiving{refunded: 1200, recorded: true}
	r := newRouterWithFlow(&fakeOrders{}, flow)

	rec := doRequest(t, r, http.MethodPost,
		"/admin/v1/orders/order_1/returns/ret_1/refund", `{"amount":1200,"reason":"damaged"}`)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 1, flow.refundCalls)
	assert.Equal(t, "ret_1", flow.gotReturnID)
	assert.Equal(t, int64(1200), flow.gotAmount)
	assert.Equal(t, "damaged", flow.gotReason)

	payload := decodeResponse(t, rec)
	data, ok := payload["data"].(map[string]any)
	require.True(t, ok, rec.Body.String())
	assert.InDelta(t, 1200, data["refunded_amount"], 0.0)
	assert.Equal(t, true, data["summary_recorded"])
}

// TestMoneyThatLeftWithoutBeingRecordedReachesTheOperator keeps the risk the
// ordering accepts from being invisible.
//
// summary_recorded false does not mean the money stayed — it means the ORDER
// does not say it left, and an operator has to see that in the response rather
// than only in a log.
func TestMoneyThatLeftWithoutBeingRecordedReachesTheOperator(t *testing.T) {
	flow := &fakeReceiving{
		refunded:       1200,
		recorded:       false,
		refundWarnings: []string{"the order was not told about the refund"},
	}
	r := newRouterWithFlow(&fakeOrders{}, flow)

	rec := doRequest(t, r, http.MethodPost,
		"/admin/v1/orders/order_1/returns/ret_1/refund", `{"amount":1200}`)

	require.Equal(t, http.StatusOK, rec.Code)
	payload := decodeResponse(t, rec)
	data, ok := payload["data"].(map[string]any)
	require.True(t, ok, rec.Body.String())
	assert.Equal(t, false, data["summary_recorded"])
	assert.InDelta(t, 1200, data["refunded_amount"], 0.0)
	assert.NotEmpty(t, data["warnings"])
}

// TestACustomerCanAskForAReturn is the surface the storefront did not have.
//
// The record could only be opened from the admin side, so a shop had no way to
// let a customer start one at all.
func TestACustomerCanAskForAReturn(t *testing.T) {
	svc := &fakeOrders{ret: models.Return{ID: "ret_1", OrderID: "order_1"}}
	r := newRouter(svc)

	rec := doRequestAs(t, r, http.MethodPost, "/store/v1/orders/order_1/returns",
		`{"lines":[{"order_line_item_id":"oli_1","quantity":2}],"reason":"too small"}`,
		corehttp.Principal{})

	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Len(t, svc.returnInput.Lines, 1)
	assert.Equal(t, "oli_1", svc.returnInput.Lines[0].OrderLineItemID)
	assert.Equal(t, int64(2), svc.returnInput.Lines[0].Quantity)
	assert.Equal(t, "too small", svc.returnInput.Reason)
}

// TestACustomerCannotNameTheirOwnRefund is the shipping-price defect in another
// place, refused before it exists.
//
// What a return is worth is the shop's to decide after seeing what comes back.
// A body that could carry an amount would let a customer decide their own
// refund; the field is not in the request at all, and this API rejects fields
// it does not recognize.
func TestACustomerCannotNameTheirOwnRefund(t *testing.T) {
	svc := &fakeOrders{}
	r := newRouter(svc)

	rec := doRequestAs(t, r, http.MethodPost, "/store/v1/orders/order_1/returns",
		`{"lines":[{"order_line_item_id":"oli_1","quantity":1}],"refund_amount":9999}`,
		corehttp.Principal{})

	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	assert.Zero(t, svc.returnInput.RefundAmount)
}

// TestAReturnRequestWithNoLinesIsRefused keeps an empty record out.
//
// A return that names nothing cannot be restocked and cannot be judged; it
// would sit in the operator's list saying only that somebody clicked.
func TestAReturnRequestWithNoLinesIsRefused(t *testing.T) {
	svc := &fakeOrders{}
	r := newRouter(svc)

	rec := doRequestAs(t, r, http.MethodPost, "/store/v1/orders/order_1/returns",
		`{"lines":[]}`, corehttp.Principal{})

	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	assert.Equal(t, []string{"StorefrontAccess"}, svc.calls,
		"the access is decided and nothing is written (ADR 0439)")
}

// CreateReplacement records what a claim will send.
func (f *fakeOrders) CreateReplacement(
	_ context.Context, in service.CreateReplacementInput,
) (service.ReplacementRecord, error) {
	f.record("CreateReplacement")
	f.replacementInput = in

	return f.replacement, f.err
}

// GetReplacement returns a replacement with its lines.
func (f *fakeOrders) GetReplacement(
	_ context.Context, id string,
) (service.ReplacementRecord, error) {
	f.record("GetReplacement")
	f.gotReplacementID = id

	return f.replacement, f.err
}

// ListReplacementsOfClaim returns a claim's replacements.
func (f *fakeOrders) ListReplacementsOfClaim(
	_ context.Context, claimID string,
) ([]models.Replacement, error) {
	f.record("ListReplacementsOfClaim")
	f.gotChildID = claimID

	return f.replacements, f.err
}

// ListReplacementsOfExchange returns the scripted replacements.
//
// It records the id it was given for the reason its claim sibling does: the
// handler's job is to read the source out of the PATH, and a fake that dropped
// it would let the route read the wrong parameter while the assertion passed.
func (f *fakeOrders) ListReplacementsOfExchange(
	_ context.Context, exchangeID string,
) ([]models.Replacement, error) {
	f.record("ListReplacementsOfExchange")
	f.gotChildID = exchangeID

	return f.replacements, f.err
}

// CancelReplacement withdraws a request.
func (f *fakeOrders) CancelReplacement(
	_ context.Context, id string,
) (models.Replacement, error) {
	f.record("CancelReplacement")
	f.gotReplacementID = id

	return f.replacement.Replacement, f.err
}

// sampleReplacement is the replacement the endpoints answer with.
func sampleReplacement() service.ReplacementRecord {
	return service.ReplacementRecord{
		Replacement: models.Replacement{
			ID: "orepl_1", ClaimID: "clm_1", Status: models.ReplacementRequested,
			ShippingOptionID: "so_1", LocationID: "sloc_1",
		},
		Items: []models.ReplacementItem{
			{ID: "oreplitem_1", ReplacementID: "orepl_1", OrderLineItemID: "oli_1", Quantity: 2},
		},
	}
}

// TestAdminCreateReplacementCarriesItsBodyAndItsClaim verifies that the record
// endpoint takes the claim from the PATH and everything else from the body.
//
// The claim id is not in the body on purpose: it is already in the URL, and a
// body carrying a second one would let a caller record against a claim other
// than the one it addressed.
func TestAdminCreateReplacementCarriesItsBodyAndItsClaim(t *testing.T) {
	svc := &fakeOrders{replacement: sampleReplacement()}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost,
		"/admin/v1/orders/order_1/claims/clm_1/replacements",
		`{"shipping_option_id":"so_1","location_id":"sloc_1","note":"broken on arrival",`+
			`"lines":[{"order_line_item_id":"oli_1","quantity":2}]}`)

	require.Equal(t, http.StatusCreated, rec.Code)
	assert.Equal(t, []string{"CreateReplacement"}, svc.calls)
	assert.Equal(t, "clm_1", svc.replacementInput.ClaimID,
		"the claim comes from the path")
	assert.Equal(t, "so_1", svc.replacementInput.ShippingOptionID)
	assert.Equal(t, "sloc_1", svc.replacementInput.LocationID)
	assert.Equal(t, "broken on arrival", svc.replacementInput.Note)
	require.Len(t, svc.replacementInput.Lines, 1)
	assert.Equal(t, "oli_1", svc.replacementInput.Lines[0].OrderLineItemID)
	assert.Equal(t, int64(2), svc.replacementInput.Lines[0].Quantity)

	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "requested", data["status"])
	items, ok := data["items"].([]any)
	require.True(t, ok, "the recorded lines have to come back with the record")
	assert.Len(t, items, 1)
}

// TestAdminReplacementRoutesReadTheReplacementIdentifier holds the two-id
// routes to the RIGHT id.
//
// Both paths carry a claim id and a replacement id. A handler reading the
// claim's would answer for a record it was not asked about, and both ids are
// well-formed strings, so nothing but this assertion can tell them apart.
func TestAdminReplacementRoutesReadTheReplacementIdentifier(t *testing.T) {
	cases := map[string]struct {
		method string
		path   string
		call   string
	}{
		"read": {
			method: http.MethodGet,
			path:   "/admin/v1/orders/order_1/claims/clm_1/replacements/orepl_1",
			call:   "GetReplacement",
		},
		"withdraw": {
			method: http.MethodPost,
			path:   "/admin/v1/orders/order_1/claims/clm_1/replacements/orepl_1/cancel",
			// The withdrawal is the flow's (ADR 0237); the module is only
			// asked for the record it answers with.
			call: "GetReplacement",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			svc := &fakeOrders{replacement: sampleReplacement()}
			flow := &fakeReceiving{}
			r := newRouterWithFlow(svc, flow)

			rec := doRequest(t, r, tc.method, tc.path, "")

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, []string{tc.call}, svc.calls)
			assert.Equal(t, "orepl_1", svc.gotReplacementID)
			if name == "withdraw" {
				assert.Equal(t, 1, flow.withdrawCalls, "the withdrawal goes through the flow")
				assert.Equal(t, "orepl_1", flow.gotWithdrawID)
			}

			data, ok := decodeResponse(t, rec)["data"].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, "orepl_1", data["id"])
			// Both answer the record with its lines; the withdrawal answered it
			// without them (D327).
			assert.Len(t, data["items"], 1, "%s answers the record's lines", name)
		})
	}
}

// TestAdminReplacementReadCarriesABoxsParts pins ADR 0238's field on the
// read: an item that replaces a box lists its parts, a held one with its
// promise, and an item of its own has no parts key.
func TestAdminReplacementReadCarriesABoxsParts(t *testing.T) {
	record := sampleReplacement()
	record.Items = append(record.Items, models.ReplacementItem{
		ID: "oreplitem_box", ReplacementID: "orepl_1", OrderLineItemID: "oli_box", Quantity: 1,
		Parts: []models.ReplacementItemPart{
			{VariantID: "var_towel", Quantity: 1, ReservationID: "invres_towel"},
			{VariantID: "var_soap", Quantity: 2},
		},
	})
	r := newRouter(&fakeOrders{replacement: record})

	rec := doRequest(t, r, http.MethodGet, "/admin/v1/orders/order_1/claims/clm_1/replacements/orepl_1", "")

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var body struct {
		Data struct {
			Items []map[string]json.RawMessage `json:"items"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Data.Items, 2)
	assert.NotContains(t, body.Data.Items[0], "parts", "an item of its own names no parts")
	assert.JSONEq(t, `[{"variant_id":"var_towel","quantity":1,"reservation_id":"invres_towel"},`+
		`{"variant_id":"var_soap","quantity":2}]`, string(body.Data.Items[1]["parts"]))
}

// TestAdminListReplacementsAnswersAnArray pins the shape of the listing.
//
// It is the plain envelope with an ARRAY in it: no paging fields, because a
// claim's replacements are bounded by the lines of one order. A client
// generator reads this shape from the document, so the two have to agree — see
// [TestDescribedEndpointsDescribeTheirBodies].
func TestAdminListReplacementsAnswersAnArray(t *testing.T) {
	svc := &fakeOrders{replacements: []models.Replacement{
		{ID: "orepl_2", ClaimID: "clm_1", Status: models.ReplacementCanceled},
		{ID: "orepl_1", ClaimID: "clm_1", Status: models.ReplacementRequested},
	}}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet,
		"/admin/v1/orders/order_1/claims/clm_1/replacements", "")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"ListReplacementsOfClaim"}, svc.calls)
	assert.Equal(t, "clm_1", svc.gotChildID, "the listing is asked of the CLAIM")

	body := decodeResponse(t, rec)
	assert.NotContains(t, body, "count", "an unpaged listing announces no count")
	rows, ok := body["data"].([]any)
	require.True(t, ok, "the data field of this listing is an array")
	require.Len(t, rows, 2, "every row the service handed over has to be converted")

	first, ok := rows[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "orepl_2", first["id"], "the order the service gave is kept")
}

// TestAdminDispatchReplacementReachesTheFlow is the endpoint the record was
// waiting for.
//
// The record says what to send and this makes it leave, so the call has to go
// through the FLOW: the units come out of the inventory module's count and the
// parcel is the fulfillment module's, and the order module knows neither.
func TestAdminDispatchReplacementReachesTheFlow(t *testing.T) {
	flow := &fakeReceiving{dispatchParcel: "ful_1", dispatchUnits: 2}
	r := newRouterWithFlow(&fakeOrders{}, flow)

	rec := doRequest(t, r, http.MethodPost,
		"/admin/v1/orders/order_1/claims/clm_1/replacements/orepl_1/dispatch", "")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, 1, flow.dispatchCalls)
	assert.Equal(t, "orepl_1", flow.gotDispatchID,
		"the flow is asked about the REPLACEMENT, not the claim it settles")

	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "ful_1", data["fulfillment_id"])
	assert.Equal(t, float64(2), data["sent_units"])
	assert.Equal(t, false, data["already_sent"])
}

// TestAdminDispatchReplacementReportsASecondPress keeps an operator from
// believing a second parcel went out.
func TestAdminDispatchReplacementReportsASecondPress(t *testing.T) {
	flow := &fakeReceiving{dispatchParcel: "ful_1", dispatchAlready: true}
	r := newRouterWithFlow(&fakeOrders{}, flow)

	rec := doRequest(t, r, http.MethodPost,
		"/admin/v1/orders/order_1/claims/clm_1/replacements/orepl_1/dispatch", "")

	require.Equal(t, http.StatusOK, rec.Code)
	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, true, data["already_sent"])
	assert.Equal(t, float64(0), data["sent_units"], "a second press moves nothing")
}

// TestAdminDispatchWithoutTheFlowFailsClosed keeps the record from claiming a
// dispatch nothing could perform.
//
// It is the same reasoning the receive endpoint gives: without the flow the
// correct answer is not "record it and skip the goods".
func TestAdminDispatchWithoutTheFlowFailsClosed(t *testing.T) {
	svc := &fakeOrders{}
	r := newRouterWithFlow(svc, nil)

	rec := doRequest(t, r, http.MethodPost,
		"/admin/v1/orders/order_1/claims/clm_1/replacements/orepl_1/dispatch", "")

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Empty(t, svc.calls, "nothing may be recorded when nothing can be sent")
}

// TestTheCustomerTimelineCannotCarryAnAmount is the proof that the narrowing
// has TWO halves and that this one holds on its own.
//
// The fake hands the handler a capture entry with a figure on it — something
// the service filters out before it ever gets here. The point is that even when
// it does get here, the published shape has nowhere to put it: the response
// carries the moment's kind and nothing about money.
func TestTheCustomerTimelineCannotCarryAnAmount(t *testing.T) {
	at := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	svc := &fakeOrders{timeline: []service.TimelineEntry{
		{At: &at, Kind: service.KindShipmentShipped, RefID: "ful_1", Clock: "application", Detail: "TRK123"},
		{At: &at, Kind: service.KindPaymentCaptured, RefID: "paycol_1", Clock: "application", Amount: 1000, Currency: "TRY"},
	}}

	rec := doRequest(t, newRouter(svc), http.MethodGet, "/store/v1/orders/order_1/timeline", "")
	require.Equal(t, http.StatusOK, rec.Code)

	body := rec.Body.String()
	assert.NotContains(t, body, "amount", "the customer's timeline has no money field")
	assert.NotContains(t, body, "currency_code")
	assert.NotContains(t, body, "1000")
	assert.Contains(t, body, "TRK123", "what it does carry is where the parcel is")
	assert.Contains(t, body, service.KindShipmentShipped)
}

// TestTheCustomerTimelineFailsLikeEveryOtherRead keeps the error path on the
// module's one shape rather than inventing a second.
func TestTheCustomerTimelineFailsLikeEveryOtherRead(t *testing.T) {
	svc := &fakeOrders{timelineErr: errors.NotFound("order_not_found", "no such order")}

	rec := doRequest(t, newRouter(svc), http.MethodGet, "/store/v1/orders/order_1/timeline", "")

	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "order_not_found")
}

// TestAdminAttachEvidenceCarriesItsBodyAndItsClaim pins which of the route's
// two ids the evidence is bound to.
//
// The path names an order AND a claim, and the evidence hangs from the claim.
// A handler reading the order's id would bind every claim's evidence to the
// same record and nothing in the answer would look wrong.
func TestAdminAttachEvidenceCarriesItsBodyAndItsClaim(t *testing.T) {
	svc := &fakeOrders{}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost,
		"/admin/v1/orders/order_1/claims/clm_1/evidence",
		`{"upload_id":"upl_1","caption":"the crushed corner"}`)

	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	assert.Equal(t, []string{"AttachClaimEvidence"}, svc.calls)
	assert.Equal(t, "clm_1", svc.gotChildID, "the evidence hangs from the CLAIM")
	assert.Equal(t, "upl_1", svc.evidenceInput.UploadID)
	assert.Equal(t, "the crushed corner", svc.evidenceInput.Caption)

	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "upl_1", data["upload_id"])
	assert.NotContains(t, data, "url",
		"the record carries the upload's id and no address (ADR 0106)")
}

// TestAdminListEvidenceAnswersAnArray pins the shape of the listing, which the
// client generator reads off the document — see
// [TestDescribedEndpointsDescribeTheirBodies].
func TestAdminListEvidenceAnswersAnArray(t *testing.T) {
	svc := &fakeOrders{evidence: []models.ClaimEvidence{
		{ID: "clev_1", OrderClaimID: "clm_1", UploadID: "upl_1"},
		{ID: "clev_2", OrderClaimID: "clm_1", UploadID: "upl_2"},
	}}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet,
		"/admin/v1/orders/order_1/claims/clm_1/evidence", "")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"ListClaimEvidence"}, svc.calls)
	assert.Equal(t, "clm_1", svc.gotChildID)

	body := decodeResponse(t, rec)
	assert.NotContains(t, body, "count", "an unpaged listing announces no count")
	rows, ok := body["data"].([]any)
	require.True(t, ok, "the data field of this listing is an array")
	require.Len(t, rows, 2)

	first, ok := rows[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "clev_1", first["id"], "the order the service gave is kept")
}

// TestAdminDetachEvidenceReadsTheEvidenceIdentifier is the id the delete route
// could get wrong.
//
// The path carries the claim's id and the evidence's, and taking the claim's
// would remove a row belonging to another claim — or nothing at all — while
// still answering 204.
func TestAdminDetachEvidenceReadsTheEvidenceIdentifier(t *testing.T) {
	svc := &fakeOrders{}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodDelete,
		"/admin/v1/orders/order_1/claims/clm_1/evidence/clev_9", "")

	require.Equal(t, http.StatusNoContent, rec.Code)
	assert.Empty(t, rec.Body.String(), "a 204 carries no body")
	assert.Equal(t, []string{"DetachClaimEvidence"}, svc.calls)
	assert.Equal(t, "clev_9", svc.gotEvidenceID)
}

// TestAttachingEvidenceToAnUnknownClaimIsNotAServerError keeps the service's
// answer on the way out.
func TestAttachingEvidenceToAnUnknownClaimIsNotAServerError(t *testing.T) {
	svc := &fakeOrders{evidenceErr: errors.NotFound("order_claim_not_found", "no such claim")}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost,
		"/admin/v1/orders/order_1/claims/clm_1/evidence", `{"upload_id":"upl_1"}`)

	assert.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
}

// TestTheExchangeSurfacePublishesTheMomentItsStatusNames is the contract fault
// ADR 0114 left and no gate could see.
//
// That record brought the 'completed' status back and gave the row a
// completed_at column; this surface published the WORD and not the MOMENT, so a
// client reading a completed exchange was told it had ended and given no way to
// say when. The claim beside it — same shape, same file, fifteen lines down —
// had carried both all along.
//
// The endpoint table could not catch it. It derives the described fields from
// the response TYPE, so a type missing a field is described as missing it and
// the two agree about something untrue. Only an assertion against the record
// itself closes that, which is what this is.
func TestTheExchangeSurfacePublishesTheMomentItsStatusNames(t *testing.T) {
	settled := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	svc := &fakeOrders{exchange: models.Exchange{
		ID: "exch_1", OrderID: "order_1", Status: models.ExchangeCompleted,
		CompletedAt: &settled,
	}}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet, "/admin/v1/orders/order_1/exchanges/exch_1", "")

	require.Equal(t, http.StatusOK, rec.Code)
	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, models.ExchangeCompleted.String(), data["status"])
	assert.Equal(t, settled.Format(time.RFC3339Nano), data["completed_at"],
		"the status says it ended; the surface has to say when")
}

// TestAnOpenExchangePublishesNeitherMoment keeps the field omitted rather than
// null when there is nothing to report, which is the shape canceled_at already
// had and the reason both carry omitempty.
func TestAnOpenExchangePublishesNeitherMoment(t *testing.T) {
	svc := &fakeOrders{exchange: models.Exchange{
		ID: "exch_1", OrderID: "order_1", Status: models.ExchangeRequested,
	}}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodGet, "/admin/v1/orders/order_1/exchanges/exch_1", "")

	require.Equal(t, http.StatusOK, rec.Code)
	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, data, "completed_at")
	assert.NotContains(t, data, "canceled_at")
}

// TestTheOperatorReadsWhereTheOrderWent holds the two addresses on the admin
// record, and off the storefront's (ADR 0193).
//
// The storefront reads an order for its token or its customer's proof
// (ADR 0439); the operator reads it under order:read. The same detail feeds
// both, so the test reads both.
func TestTheOperatorReadsWhereTheOrderWent(t *testing.T) {
	detail := sampleDetail()
	detail.ShippingAddress = &models.OrderAddress{
		Type: models.AddressShipping, FirstName: "Ada", LastName: "Lovelace",
		Address1: "12 Main St", City: "Springfield", PostalCode: "62701", CountryCode: "US",
		Metadata: map[string]any{"gate_code": "4411"},
	}
	detail.BillingAddress = &models.OrderAddress{
		Type: models.AddressBilling, Company: "Analytical Engines Ltd", CountryCode: "US",
	}

	rec := doRequest(t, newRouter(&fakeOrders{detail: detail}), http.MethodGet, "/admin/v1/orders/order_1", "")
	require.Equal(t, http.StatusOK, rec.Code)
	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)

	shipping, ok := data["shipping_address"].(map[string]any)
	require.True(t, ok, "the admin record carries where the order went; body: %s", rec.Body.String())
	assert.Equal(t, "Ada", shipping["first_name"])
	assert.Equal(t, "12 Main St", shipping["address_1"])
	assert.Equal(t, "62701", shipping["postal_code"])
	assert.Equal(t, "US", shipping["country_code"])
	assert.Equal(t, map[string]any{"gate_code": "4411"}, shipping["metadata"])
	billing, ok := data["billing_address"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "Analytical Engines Ltd", billing["company"])

	for _, path := range []string{"/admin/v1/orders/order_1/complete", "/admin/v1/orders/order_1/archive"} {
		rec = doRequest(t, newRouter(&fakeOrders{detail: detail}), http.MethodPost, path, "")
		require.Equal(t, http.StatusOK, rec.Code, path)
		data, ok = decodeResponse(t, rec)["data"].(map[string]any)
		require.True(t, ok)
		assert.Contains(t, data, "shipping_address", "%s answers with the same admin record", path)
	}

	rec = doRequest(t, newRouter(&fakeOrders{detail: detail}), http.MethodGet, "/store/v1/orders/order_1", "")
	require.Equal(t, http.StatusOK, rec.Code)
	data, ok = decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, data, "shipping_address", "the storefront read carries no address")
	assert.NotContains(t, data, "billing_address")
	// Nor the two ids the admin record carries (ADR 0439): the cart's id
	// opened the completed cart's addresses, and the customer's is the lever
	// webhook-out withholds.
	assert.NotContains(t, data, "cart_id", "the storefront read names the order's cart")
	assert.NotContains(t, data, "customer_id", "the storefront read names the order's customer")
}

// TestAdminWithdrawReplacementFailsClosedWithoutTheFlow holds ADR 0237's
// wiring: without the returns flow the record is not withdrawn at all, since
// withdrawing it alone is what left its units held (D159).
func TestAdminWithdrawReplacementFailsClosedWithoutTheFlow(t *testing.T) {
	svc := &fakeOrders{replacement: sampleReplacement()}
	r := newRouterWithFlow(svc, nil)

	rec := doRequest(t, r, http.MethodPost, "/admin/v1/orders/order_1/claims/clm_1/replacements/orepl_1/cancel", "")

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Empty(t, svc.calls, "nothing is withdrawn without the flow")
}

// TestAdminWithdrawReplacementReportsTheFlowsRefusal passes a refusal on: units
// that already left with a parcel are not withdrawn.
func TestAdminWithdrawReplacementReportsTheFlowsRefusal(t *testing.T) {
	svc := &fakeOrders{replacement: sampleReplacement()}
	flow := &fakeReceiving{withdrawErr: errors.Conflict("returns_workflow_stock_not_released", "gone")}
	r := newRouterWithFlow(svc, flow)

	rec := doRequest(t, r, http.MethodPost, "/admin/v1/orders/order_1/claims/clm_1/replacements/orepl_1/cancel", "")

	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Empty(t, svc.calls)
}

// TestTheOperatorReadsWhoPlacedTheOrder holds the operator on the admin
// record, and off the storefront's, as the addresses are (ADR 0298).
func TestTheOperatorReadsWhoPlacedTheOrder(t *testing.T) {
	detail := sampleDetail()
	detail.PlacedBy = "usr_operator"

	rec := doRequest(t, newRouter(&fakeOrders{detail: detail}), http.MethodGet, "/admin/v1/orders/order_1", "")
	require.Equal(t, http.StatusOK, rec.Code)
	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "usr_operator", data["placed_by"])

	rec = doRequest(t, newRouter(&fakeOrders{detail: detail}), http.MethodGet, "/store/v1/orders/order_1", "")
	require.Equal(t, http.StatusOK, rec.Code)
	data, ok = decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, data, "placed_by", "a shopper does not read the operator's identity")

	shoppers := sampleDetail()
	rec = doRequest(t, newRouter(&fakeOrders{detail: shoppers}), http.MethodGet, "/admin/v1/orders/order_1", "")
	require.Equal(t, http.StatusOK, rec.Code)
	data, ok = decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, data, "placed_by", "a shopper's order names no operator")
}

// TestAnExchangeNamesItsReturnOnTheWire carries return_id into the service and
// back on the record (ADR 0432).
func TestAnExchangeNamesItsReturnOnTheWire(t *testing.T) {
	svc := &fakeOrders{exchange: models.Exchange{
		ID: "exch_1", OrderID: "order_1", Status: models.ExchangeRequested, DifferenceDue: -1120, ReturnID: "ret_7",
	}}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost, "/admin/v1/orders/order_1/exchanges",
		`{"return_id":"ret_7","note":"a size up"}`)

	require.Equal(t, http.StatusCreated, rec.Code)
	assert.Equal(t, "ret_7", svc.exchangeInput.ReturnID)
	assert.Zero(t, svc.exchangeInput.DifferenceDue)
	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "ret_7", data["return_id"])
	assert.Equal(t, float64(-1120), data["difference_due"])
}

// TestAReplacementItemCarriesItsPriceOnTheWire carries an operator's unit price
// in and an item's price out (ADR 0432).
func TestAReplacementItemCarriesItsPriceOnTheWire(t *testing.T) {
	record := sampleReplacement()
	record.ExchangeID, record.ClaimID = "exch_1", ""
	record.Items[0].VariantID, record.Items[0].OrderLineItemID = "variant_JACKET", ""
	record.Items[0].Price = &models.ReplacementPrice{
		UnitPrice: 850, Total: 1717, TaxTotal: 17, TaxRateBps: 100, PricedBy: models.PricedByOperator,
		TaxComponents: []models.ReplacementItemTax{{RateID: "txr_1", RateBps: 100, TaxableAmount: 1700, TaxAmount: 17}},
	}
	svc := &fakeOrders{replacement: record}
	r := newRouter(svc)

	rec := doRequest(t, r, http.MethodPost, "/admin/v1/orders/order_1/exchanges/exch_1/replacements",
		`{"shipping_option_id":"so_1","location_id":"sloc_1",`+
			`"lines":[{"variant_id":"variant_JACKET","quantity":2,"unit_price":850}]}`)

	require.Equal(t, http.StatusCreated, rec.Code)
	require.Len(t, svc.replacementInput.Lines, 1)
	require.NotNil(t, svc.replacementInput.Lines[0].UnitPrice)
	assert.Equal(t, int64(850), *svc.replacementInput.Lines[0].UnitPrice)
	data, ok := decodeResponse(t, rec)["data"].(map[string]any)
	require.True(t, ok)
	items, ok := data["items"].([]any)
	require.True(t, ok)
	item, ok := items[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{
		"unit_price": float64(850), "total": float64(1717), "tax_total": float64(17),
		"tax_rate_bps": float64(100), "priced_by": "operator",
		"tax_components": []any{map[string]any{
			"rate_id": "txr_1", "rate_bps": float64(100), "compound": false,
			"taxable_amount": float64(1700), "tax_amount": float64(17),
		}},
	}, item["price"])
}
