package service_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bdrtr/gobit/core/errors"
	"github.com/bdrtr/gobit/internal/modules/inventory/models"
	"github.com/bdrtr/gobit/internal/modules/inventory/service"
)

// The unit half of ADR 0464: a transfer's decisions against the fake store.
// The integration half (transfer_integration_test.go) proves the same move on
// real row locks, and the two opposite transfers that must not deadlock.

// TestATransferMovesBothLevelsAndPairsItsRows proves the move: the source
// loses the units, the destination gains them, and the ledger holds two
// transfer rows naming the transfer's id.
func TestATransferMovesBothLevelsAndPairsItsRows(t *testing.T) {
	svc, store := newService(t)
	store.seedItem(itemID, "SKU-1")
	store.seedLevel(itemID, locA, 10, 2)
	store.seedLevel(itemID, locB, 4, 1)

	transfer, err := svc.TransferInventory(context.Background(), itemID, locA, locB, 6)

	require.NoError(t, err)
	assert.Contains(t, transfer.ID, models.TransferIDPrefix)
	assert.Equal(t, int64(4), transfer.From.StockedQuantity)
	assert.Equal(t, int64(2), transfer.From.ReservedQuantity, "a transfer moves no promise")
	assert.Equal(t, int64(10), transfer.To.StockedQuantity)
	assert.Equal(t, int64(4), store.level(itemID, locA).StockedQuantity)
	assert.Equal(t, int64(10), store.level(itemID, locB).StockedQuantity)

	rows := store.movementsFor(itemID)
	require.Len(t, rows, 2)
	byLocation := map[string]models.Movement{}
	for _, mv := range rows {
		assert.Equal(t, models.MovementTransfer, mv.Reason)
		assert.Equal(t, transfer.ID, mv.Reference, "both rows name the one transfer")
		byLocation[mv.LocationID] = mv
	}
	assert.Equal(t, int64(-6), byLocation[locA].Delta)
	assert.Equal(t, int64(4), byLocation[locA].StockedAfter)
	assert.Equal(t, int64(6), byLocation[locB].Delta)
	assert.Equal(t, int64(10), byLocation[locB].StockedAfter)
}

// TestATransferCannotTakeWhatIsReserved proves the source's bound is its
// reserved quantity, as an adjustment's is: five of seven reserved leaves two
// to move, and a third is refused with nothing written on either side.
func TestATransferCannotTakeWhatIsReserved(t *testing.T) {
	svc, store := newService(t)
	store.seedItem(itemID, "SKU-1")
	store.seedLevel(itemID, locA, 7, 5)
	store.seedLevel(itemID, locB, 0, 0)

	_, err := svc.TransferInventory(context.Background(), itemID, locA, locB, 3)

	require.Error(t, err)
	assert.Equal(t, errors.KindConflict, errors.KindOf(err))
	assert.Equal(t, service.CodeInsufficientStock, errors.CodeOf(err))
	assert.Equal(t, int64(7), store.level(itemID, locA).StockedQuantity)
	assert.Equal(t, int64(0), store.level(itemID, locB).StockedQuantity)
	assert.Empty(t, store.movementsFor(itemID))

	transfer, err := svc.TransferInventory(context.Background(), itemID, locA, locB, 2)
	require.NoError(t, err, "down to the reserved quantity is allowed")
	assert.Zero(t, transfer.From.Available())
}

// TestATransferRefusesAMoveThatIsNotOne proves the inputs refused before any
// lock: a quantity that is not positive, and a location that is its own
// destination.
func TestATransferRefusesAMoveThatIsNotOne(t *testing.T) {
	for name, tc := range map[string]struct {
		from, to string
		quantity int64
	}{
		"zero units":        {locA, locB, 0},
		"negative units":    {locA, locB, -2},
		"the same location": {locA, locA, 1},
		"no source":         {"", locB, 1},
		"no destination":    {locA, "", 1},
	} {
		t.Run(name, func(t *testing.T) {
			svc, store := newService(t)
			store.seedItem(itemID, "SKU-1")
			store.seedLevel(itemID, locA, 5, 0)
			store.seedLevel(itemID, locB, 5, 0)

			_, err := svc.TransferInventory(context.Background(), itemID, tc.from, tc.to, tc.quantity)

			require.Error(t, err)
			assert.Equal(t, errors.KindInvalid, errors.KindOf(err))
			assert.Empty(t, store.lockOrder(), "nothing is locked for a move that is not one")
			assert.Equal(t, int64(5), store.level(itemID, locA).StockedQuantity)
			assert.Equal(t, int64(5), store.level(itemID, locB).StockedQuantity)
		})
	}
}

// TestATransferNeedsBothLocationsOpen proves a closed location on either side
// refuses the move, and the open side is left as it was.
func TestATransferNeedsBothLocationsOpen(t *testing.T) {
	for name, closed := range map[string]string{"closed source": locA, "closed destination": locB} {
		t.Run(name, func(t *testing.T) {
			svc, store := newService(t)
			store.seedItem(itemID, "SKU-1")
			store.seedClosedLocation(closed)
			store.seedLevel(itemID, locA, 5, 0)
			store.seedLevel(itemID, locB, 5, 0)

			_, err := svc.TransferInventory(context.Background(), itemID, locA, locB, 1)

			require.Error(t, err)
			assert.Equal(t, service.CodeLocationClosed, errors.CodeOf(err))
			assert.Equal(t, int64(5), store.level(itemID, locA).StockedQuantity)
			assert.Equal(t, int64(5), store.level(itemID, locB).StockedQuantity)
			assert.Empty(t, store.movementsFor(itemID))
		})
	}
}

// TestATransferNeedsBothLevels proves the rule an adjustment keeps: a level
// that does not exist is NotFound and is not opened, on either side.
func TestATransferNeedsBothLevels(t *testing.T) {
	for name, present := range map[string]string{"no destination level": locA, "no source level": locB} {
		t.Run(name, func(t *testing.T) {
			svc, store := newService(t)
			store.seedItem(itemID, "SKU-1")
			store.seedLocation(locA)
			store.seedLocation(locB)
			store.seedLevel(itemID, present, 5, 0)

			_, err := svc.TransferInventory(context.Background(), itemID, locA, locB, 1)

			require.Error(t, err)
			assert.True(t, errors.HasKind(err, errors.KindNotFound), "%v", err)
			assert.Equal(t, int64(5), store.level(itemID, present).StockedQuantity)
			assert.Empty(t, store.movementsFor(itemID))
		})
	}
}

// TestATransferLocksInOneOrderWhicheverWayItMoves proves the deadlock rule as
// an order: the locations, then the item, then the levels, and at both the
// first step and the last the two rows by location id, whichever direction the
// units go.
func TestATransferLocksInOneOrderWhicheverWayItMoves(t *testing.T) {
	for name, tc := range map[string]struct{ from, to string }{
		"A to B": {locA, locB},
		"B to A": {locB, locA},
	} {
		t.Run(name, func(t *testing.T) {
			svc, store := newService(t)
			store.seedItem(itemID, "SKU-1")
			store.seedLevel(itemID, locA, 5, 0)
			store.seedLevel(itemID, locB, 5, 0)

			_, err := svc.TransferInventory(context.Background(), itemID, tc.from, tc.to, 1)

			require.NoError(t, err)
			assert.Equal(t, []string{"location", "location", "item", "level", "level"}, store.lockOrder()[:5])
			assert.Equal(t, []string{locA, locB}, store.sharedLocationLocks[:2])
			assert.Equal(t, []string{locA, locB}, store.levelLocks[:2])
		})
	}
}

// TestATransfersDestinationReadsItsQueue proves the raise is an ordinary raise:
// the destination's waiting claims are read with what it now has on sale, and
// the source's are not read at all (ADR 0392).
func TestATransfersDestinationReadsItsQueue(t *testing.T) {
	svc, store := newService(t)
	store.seedItem(itemID, "SKU-1")
	store.seedLevel(itemID, locA, 5, 0)
	store.seedLevel(itemID, locB, 1, 0)

	_, err := svc.TransferInventory(context.Background(), itemID, locA, locB, 3)

	require.NoError(t, err)
	require.Len(t, store.queueReads, 1)
	assert.Equal(t, locB, store.queueReads[0].locationID)
	assert.Equal(t, int64(4), store.queueReads[0].available)
}
