package service_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bdrtr/gobit/internal/modules/fulfillment/service"
)

// TestAParcelsTransitionAnswersItsItems proves that shipping, delivering and
// marking a parcel returned answer the parcel as reading it does: with its
// items (D322). The three answered the locked row alone, so the route an
// operator ships with showed an empty parcel that GET showed holding units.
func TestAParcelsTransitionAnswersItsItems(t *testing.T) {
	t.Parallel()

	for name, move := range map[string][]string{
		"shipped":   {"ship"},
		"delivered": {"ship", "deliver"},
		"returned":  {"ship", "return"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			setup, optionID := cameBackSetup(t, 2, 0, 0)
			ful, err := setup.svc.CreateFulfillment(context.Background(), service.CreateFulfillmentInput{
				Reference: "order_1", ShippingOptionID: optionID, IdempotencyKey: "key-" + name,
				Items: []service.FulfillmentItemInput{{LineItemID: "li_a", Quantity: 2}},
			})
			require.NoError(t, err)
			require.Equal(t, map[string]int64{"li_a": 2}, heldItems(ful))

			for _, step := range move {
				switch step {
				case "ship":
					ful, err = setup.svc.MarkShipped(context.Background(), ful.ID, "", "")
				case "deliver":
					ful, err = setup.svc.MarkDelivered(context.Background(), ful.ID)
				case "return":
					ful, err = setup.svc.MarkReturned(context.Background(), ful.ID)
				}
				require.NoError(t, err, step)
				assert.Equalf(t, map[string]int64{"li_a": 2}, heldItems(ful),
					"the parcel's %s answer holds what reading it holds", step)
			}
		})
	}
}
