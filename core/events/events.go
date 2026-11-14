// Package events names the topics gobit publishes on its event bus and the
// payload fields each carries (ADR 0463).
//
// A module or plugin running in the installation subscribes through
// [github.com/bdrtr/gobit/core/eventbus] by a topic and reads its event's Data
// by field, and both are strings the publishers spell. Spelled here, a topic
// or field gobit renames or removes is a compile error in the subscriber, not
// a subscription that stops hearing. Renaming or removing one is a breaking
// change; a new topic or field is not.
//
// Every value in Data is a string, numbers included, as decimal digits without
// a fraction, so a subscriber reads the same type on the in-memory and the
// Redis backend. An in-process subscriber receives the whole payload,
// [FieldCustomerID] and [FieldCartID] included; webhook-out withholds those two
// from a receiver outside the installation (ADR 0218), which reads the shapes
// from the served /openapi.json instead (ADR 0435).
//
// A test holds this package to the publishers in both directions: every topic
// published on the bus is a constant here and every constant here is published,
// and each topic's documentation names exactly the fields its payload carries.
package events

// The topics. Each one's documentation names the fields of its payload.
const (
	// OrderPlaced is published when an order is created.
	//
	// Its payload carries [FieldCurrencyCode], [FieldCustomerID],
	// [FieldDisplayID], [FieldItemCount], [FieldOrderID], [FieldPlacedAt],
	// [FieldRegionID], [FieldStatus], [FieldTotal].
	OrderPlaced = "order.placed"

	// OrderCanceled is published when an order is canceled.
	//
	// Its payload carries [FieldCanceledAt], [FieldOrderID].
	OrderCanceled = "order.canceled"

	// OrderCompleted is published when an order is completed.
	//
	// Its payload carries [FieldCompletedAt], [FieldOrderID].
	OrderCompleted = "order.completed"

	// OrderLineCanceled is published when part or all of an order line is
	// canceled.
	//
	// Its payload carries [FieldBoughtQuantity], [FieldCanceledAt],
	// [FieldCanceledBefore], [FieldCanceledQuantity], [FieldCancellationID],
	// [FieldOrderID], [FieldOrderLineItemID], [FieldVariantID].
	OrderLineCanceled = "order.line_canceled"

	// OrderReturnOpened is published when a return is opened on an order.
	//
	// Its payload carries [FieldOpenedAt], [FieldOrderID], [FieldReturnID].
	OrderReturnOpened = "order.return_opened"

	// OrderReturnCanceled is published when an open return is withdrawn.
	//
	// Its payload carries [FieldCanceledAt], [FieldOrderID], [FieldReturnID].
	OrderReturnCanceled = "order.return_canceled"

	// OrderTransferred is published when an order changes hands (ADR 0450).
	//
	// Its payload carries [FieldOrderID], [FieldTransferID], [FieldTransferredAt].
	OrderTransferred = "order.transferred"

	// PaymentCaptured is published when money is collected against a payment
	// collection. It carries no amount: read the collection.
	//
	// Its payload carries [FieldOccurredAt], [FieldPaymentCollectionID].
	PaymentCaptured = "payment.captured"

	// PaymentRefunded is published when money is refunded against a payment
	// collection. It carries no amount: read the collection.
	//
	// Its payload carries [FieldOccurredAt], [FieldPaymentCollectionID].
	PaymentRefunded = "payment.refunded"

	// ProductCreated is published when a product is created.
	//
	// Its payload carries [FieldProductID], [FieldStatus].
	ProductCreated = "product.created"

	// ProductUpdated is published when a product is updated.
	//
	// Its payload carries [FieldProductID], [FieldStatus].
	ProductUpdated = "product.updated"

	// ProductDeleted is published when a product is deleted.
	//
	// Its payload carries [FieldProductID].
	ProductDeleted = "product.deleted"

	// FulfillmentCanceled is published when a parcel is canceled.
	//
	// Its payload carries [FieldCanceledAt], [FieldFulfillmentID],
	// [FieldReference], [FieldReturnID].
	FulfillmentCanceled = "fulfillment.canceled"

	// FulfillmentDelivered is published when a parcel is marked delivered (ADR
	// 0437).
	//
	// Its payload carries [FieldDeliveredAt], [FieldFulfillmentID],
	// [FieldReference], [FieldReturnID].
	FulfillmentDelivered = "fulfillment.delivered"

	// FulfillmentReturned is published when a parcel comes back to the sender.
	//
	// Its payload carries [FieldFulfillmentID], [FieldReference], [FieldReturnID],
	// [FieldReturnedAt].
	FulfillmentReturned = "fulfillment.returned"

	// CartCreated is published when a cart is opened.
	//
	// Its payload carries [FieldCartID], [FieldCurrencyCode], [FieldOccurredAt],
	// [FieldRegionID].
	CartCreated = "cart.created"

	// CartCompleted is published when a cart is completed into an order.
	//
	// Its payload carries [FieldCartID], [FieldCurrencyCode], [FieldOccurredAt],
	// [FieldRegionID].
	CartCompleted = "cart.completed"

	// WishlistBackInStock is published when a variant on a customer's wishlist is
	// back in stock (ADR 0448).
	//
	// Its payload carries [FieldArmedAt], [FieldCustomerID], [FieldProductID],
	// [FieldVariantID].
	WishlistBackInStock = "wishlist.back_in_stock"
)

// The payload fields, each named for the key it is in an event's Data.
const (
	FieldArmedAt             = "armed_at"
	FieldBoughtQuantity      = "bought_quantity"
	FieldCanceledAt          = "canceled_at"
	FieldCanceledBefore      = "canceled_before"
	FieldCanceledQuantity    = "canceled_quantity"
	FieldCancellationID      = "cancellation_id"
	FieldCartID              = "cart_id"
	FieldCompletedAt         = "completed_at"
	FieldCurrencyCode        = "currency_code"
	FieldCustomerID          = "customer_id"
	FieldDeliveredAt         = "delivered_at"
	FieldDisplayID           = "display_id"
	FieldFulfillmentID       = "fulfillment_id"
	FieldItemCount           = "item_count"
	FieldOccurredAt          = "occurred_at"
	FieldOpenedAt            = "opened_at"
	FieldOrderID             = "order_id"
	FieldOrderLineItemID     = "order_line_item_id"
	FieldPaymentCollectionID = "payment_collection_id"
	FieldPlacedAt            = "placed_at"
	FieldProductID           = "product_id"
	FieldReference           = "reference"
	FieldRegionID            = "region_id"
	FieldReturnID            = "return_id"
	FieldReturnedAt          = "returned_at"
	FieldStatus              = "status"
	FieldTotal               = "total"
	FieldTransferID          = "transfer_id"
	FieldTransferredAt       = "transferred_at"
	FieldVariantID           = "variant_id"
)
