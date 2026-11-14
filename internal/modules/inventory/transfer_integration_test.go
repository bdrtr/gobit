//go:build integration

// The integration half of ADR 0464: a transfer between two stock locations on
// the real schema. The unit tests prove the transfer's decisions against the
// fake store; these prove that the two levels and the two ledger rows commit
// or roll back together on real row locks, that the destination's raise fills
// a waiting claim, and that two transfers in opposite directions over one pair
// of locations both finish instead of deadlocking.
package inventory_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bdrtr/gobit/core/db"
	"github.com/bdrtr/gobit/core/errors"
	"github.com/bdrtr/gobit/internal/modules/inventory"
	"github.com/bdrtr/gobit/internal/modules/inventory/models"
	"github.com/bdrtr/gobit/internal/modules/inventory/repository"
	"github.com/bdrtr/gobit/internal/modules/inventory/service"
	"github.com/bdrtr/gobit/internal/testdb"
)

// transferPair sets up an item with a level at two fresh locations.
func transferPair(
	ctx context.Context, t *testing.T, svc *service.Service, fromStock, toStock int64,
) (item models.InventoryItem, from, to models.StockLocation) {
	t.Helper()

	item = addItem(ctx, t, svc)
	from, to = addLocation(ctx, t, svc), addLocation(ctx, t, svc)
	_, err := svc.SetInventoryLevel(ctx, item.ID, from.ID, fromStock)
	require.NoError(t, err)
	_, err = svc.SetInventoryLevel(ctx, item.ID, to.ID, toStock)
	require.NoError(t, err)

	return item, from, to
}

// transferRows reads the item's transfer rows from the table itself, keyed by
// location.
func transferRows(ctx context.Context, t *testing.T, itemID string) map[string]models.Movement {
	t.Helper()

	rows, err := testPool.Pool().Query(ctx,
		`SELECT location_id, delta, stocked_after, coalesce(reference, '')
		   FROM inventory_movements WHERE inventory_item_id = $1 AND reason = 'transfer'`, itemID)
	require.NoError(t, err)
	defer rows.Close()

	out := map[string]models.Movement{}
	for rows.Next() {
		var mv models.Movement
		require.NoError(t, rows.Scan(&mv.LocationID, &mv.Delta, &mv.StockedAfter, &mv.Reference))
		out[mv.LocationID] = mv
	}
	require.NoError(t, rows.Err())

	return out
}

// TestATransferMovesBothLevelsAndBothRowsTogether is T1: six of ten units move,
// both counts change, and the ledger holds two transfer rows naming the one
// transfer id the answer carries.
func TestATransferMovesBothLevelsAndBothRowsTogether(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	item, from, to := transferPair(ctx, t, svc, 10, 1)

	transfer, err := svc.TransferInventory(ctx, item.ID, from.ID, to.ID, 6)

	require.NoError(t, err)
	assert.Equal(t, int64(4), transfer.From.StockedQuantity)
	assert.Equal(t, int64(7), transfer.To.StockedQuantity)
	assert.Equal(t, int64(4), stockedQuantityOf(ctx, t, item.ID, from.ID))
	assert.Equal(t, int64(7), stockedQuantityOf(ctx, t, item.ID, to.ID))

	rows := transferRows(ctx, t, item.ID)
	require.Len(t, rows, 2)
	assert.Equal(t, int64(-6), rows[from.ID].Delta)
	assert.Equal(t, int64(4), rows[from.ID].StockedAfter)
	assert.Equal(t, int64(6), rows[to.ID].Delta)
	assert.Equal(t, int64(7), rows[to.ID].StockedAfter)
	assert.Equal(t, transfer.ID, rows[from.ID].Reference)
	assert.Equal(t, transfer.ID, rows[to.ID].Reference)

	ledger, err := svc.ListMovements(ctx, service.ListMovementsInput{InventoryItemID: item.ID})
	require.NoError(t, err)
	require.Len(t, ledger, 4, "two counts and the transfer's two rows")
	for _, mv := range ledger[:2] {
		assert.Equal(t, models.MovementTransfer, mv.Reason, "the listing reads the new reason back")
		assert.Equal(t, transfer.ID, mv.Reference)
	}
}

// TestARefusedTransferChangesNeitherSide is T2: a move the source cannot cover,
// one into a closed location, and one from a location to itself are each
// refused with both counts and the ledger as they were.
func TestARefusedTransferChangesNeitherSide(t *testing.T) {
	ctx := context.Background()

	t.Run("more than the source has unreserved", func(t *testing.T) {
		svc := newService(t)
		item, from, to := transferPair(ctx, t, svc, 5, 2)
		_, err := svc.Reserve(ctx, service.ReserveInput{
			InventoryItemID: item.ID, LocationID: from.ID, Quantity: 3, LineItemID: "oli_" + models.NewReservationID(),
		})
		require.NoError(t, err)
		before := movementCount(ctx, t, item.ID)

		_, err = svc.TransferInventory(ctx, item.ID, from.ID, to.ID, 3)

		require.Error(t, err)
		assert.Equal(t, service.CodeInsufficientStock, errors.CodeOf(err))
		assert.Equal(t, int64(5), stockedQuantityOf(ctx, t, item.ID, from.ID))
		assert.Equal(t, int64(2), stockedQuantityOf(ctx, t, item.ID, to.ID))
		assert.Equal(t, before, movementCount(ctx, t, item.ID))
	})

	t.Run("into a closed location", func(t *testing.T) {
		svc := newService(t)
		item, from, to := transferPair(ctx, t, svc, 5, 0)
		_, err := svc.CloseStockLocation(ctx, to.ID)
		require.NoError(t, err)
		before := movementCount(ctx, t, item.ID)

		_, err = svc.TransferInventory(ctx, item.ID, from.ID, to.ID, 2)

		require.Error(t, err)
		assert.Equal(t, service.CodeLocationClosed, errors.CodeOf(err))
		assert.Equal(t, int64(5), stockedQuantityOf(ctx, t, item.ID, from.ID))
		assert.Equal(t, int64(0), stockedQuantityOf(ctx, t, item.ID, to.ID))
		assert.Equal(t, before, movementCount(ctx, t, item.ID))
	})

	t.Run("from a location to itself", func(t *testing.T) {
		svc := newService(t)
		item, from, _ := transferPair(ctx, t, svc, 5, 0)
		before := movementCount(ctx, t, item.ID)

		_, err := svc.TransferInventory(ctx, item.ID, from.ID, from.ID, 2)

		require.Error(t, err)
		assert.Equal(t, errors.KindInvalid, errors.KindOf(err))
		assert.Equal(t, int64(5), stockedQuantityOf(ctx, t, item.ID, from.ID))
		assert.Equal(t, before, movementCount(ctx, t, item.ID))
	})
}

// TestATransferFillsTheClaimWaitingAtItsDestination is T3: an order waits for
// two units at the destination, and the transfer's raise fills it in the same
// write, as any raise does (ADR 0392).
func TestATransferFillsTheClaimWaitingAtItsDestination(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	item, from, to := transferPair(ctx, t, svc, 5, 0)
	claim := newClaim(ctx, t, svc, item.ID, testSaleOrderID, 2, to.ID)

	transfer, err := svc.TransferInventory(ctx, item.ID, from.ID, to.ID, 3)

	require.NoError(t, err)
	assert.Equal(t, int64(1), transfer.To.StockedQuantity, "the destination answers the count after the fill")
	assert.Equal(t, int64(2), transfer.From.StockedQuantity)
	filled := claimOf(ctx, t, svc, item.ID, claim.ID)
	assert.Equal(t, models.BackorderFilled, filled.Status)
	assert.Equal(t, to.ID, filled.FilledLocationID)

	ledger, err := svc.ListMovements(ctx, service.ListMovementsInput{InventoryItemID: item.ID, LocationID: to.ID})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(ledger), 2)
	assert.Equal(t, models.MovementSale, ledger[0].Reason, "the fill is written after the arrival")
	assert.Equal(t, models.MovementTransfer, ledger[1].Reason)
	assert.Equal(t, int64(3), ledger[1].Delta)
}

// meetingStore holds every transaction at its FIRST level lock until a second
// transaction has taken its first one too, or 300 ms passed. Two transfers that
// lock their levels in argument order then each hold the level the other wants
// before either asks for its second; two that lock in one order never meet,
// because the second waits on the first's lock in the database before it can
// arrive, and the first goes on after the timeout.
type meetingStore struct {
	service.Store
	arrived atomic.Int32
	met     chan struct{}
	once    sync.Once
}

// levelLocksKey carries a transaction's count of level locks.
type levelLocksKey struct{}

// WithTx gives each transaction its own count of level locks.
func (m *meetingStore) WithTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return m.Store.WithTx(ctx, func(ctx context.Context) error {
		return fn(context.WithValue(ctx, levelLocksKey{}, new(int)))
	})
}

// LockInventoryLevel waits after a transaction's first level lock.
func (m *meetingStore) LockInventoryLevel(ctx context.Context, itemID, locationID string) (models.InventoryLevel, error) {
	level, err := m.Store.LockInventoryLevel(ctx, itemID, locationID)
	if count, ok := ctx.Value(levelLocksKey{}).(*int); ok && err == nil {
		*count++
		if *count == 1 {
			if m.arrived.Add(1) >= 2 {
				m.once.Do(func() { close(m.met) })
			}
			select {
			case <-m.met:
			case <-time.After(300 * time.Millisecond):
			}
		}
	}

	return level, err
}

// TestOppositeTransfersMeetAndBothFinish is T4: two transfers over one pair in
// opposite directions, each held at its first level lock until the other has
// one. Both finish and the counts are where they started.
func TestOppositeTransfersMeetAndBothFinish(t *testing.T) {
	ctx := context.Background()
	store := &meetingStore{Store: repository.New(testPool.Pool()), met: make(chan struct{})}
	svc := service.New(store, nil)
	item, a, b := transferPair(ctx, t, svc, 10, 10)

	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, move := range [][2]string{{a.ID, b.ID}, {b.ID, a.ID}} {
		wg.Go(func() {
			_, err := svc.TransferInventory(ctx, item.ID, move[0], move[1], 3)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err, "opposite transfers lock their levels in one order and both finish")
	}

	assert.Equal(t, int64(10), stockedQuantityOf(ctx, t, item.ID, a.ID))
	assert.Equal(t, int64(10), stockedQuantityOf(ctx, t, item.ID, b.ID))
	assert.Len(t, transferRowsAll(ctx, t, item.ID), 4)
}

// TestManyOppositeTransfersAllFinish is T5: rounds of single-unit transfers in
// both directions at once, with no barrier. Every one finishes, and the total
// over the pair is what it was.
func TestManyOppositeTransfersAllFinish(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	item, a, b := transferPair(ctx, t, svc, 100, 100)

	const rounds, perSide = 10, 4
	var failures atomic.Int32
	var first atomic.Value
	for range rounds {
		var wg sync.WaitGroup
		for i := range 2 * perSide {
			from, to := a.ID, b.ID
			if i%2 == 1 {
				from, to = b.ID, a.ID
			}
			wg.Go(func() {
				if _, err := svc.TransferInventory(ctx, item.ID, from, to, 1); err != nil {
					failures.Add(1)
					first.CompareAndSwap(nil, err.Error())
				}
			})
		}
		wg.Wait()
	}

	assert.Zero(t, failures.Load(), "no transfer may fail; the first failure: %v", first.Load())
	assert.Equal(t, int64(200),
		stockedQuantityOf(ctx, t, item.ID, a.ID)+stockedQuantityOf(ctx, t, item.ID, b.ID))
}

// transferRowsAll counts every transfer row of the item.
func transferRowsAll(ctx context.Context, t *testing.T, itemID string) []string {
	t.Helper()

	rows, err := testPool.Pool().Query(ctx,
		`SELECT id FROM inventory_movements WHERE inventory_item_id = $1 AND reason = 'transfer'`, itemID)
	require.NoError(t, err)
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())

	return ids
}

// TestTheSchemaRefusesATransferNamingNothing is T6: the CHECK the migration
// adds, met with a raw row the store would never write.
func TestTheSchemaRefusesATransferNamingNothing(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	item, from, _ := transferPair(ctx, t, svc, 5, 0)

	_, err := testPool.Pool().Exec(ctx,
		`INSERT INTO inventory_movements (id, inventory_item_id, location_id, reason, delta, stocked_after, created_at)
		 VALUES ($1, $2, $3, 'transfer', -1, 4, now())`, models.NewMovementID(), item.ID, from.ID)

	require.Error(t, err)
	assert.Contains(t, err.Error(), `check constraint "inventory_movements_transfer_names_its_transfer"`)
}

// TestTheReverseOfTheTransferMigrationKeepsTheArithmetic is T7: on a database
// of its own, a transfer row survives the reverse of 000010 as an adjustment
// naming nothing, and the migration applies again.
func TestTheReverseOfTheTransferMigrationKeepsTheArithmetic(t *testing.T) {
	ctx := context.Background()
	src := inventory.New().Migrations()
	dsn := testdb.New(t, testDSN, "inventory_transfer_down")
	require.NoError(t, db.Migrate(ctx, dsn, src, inventory.ModuleName))

	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, `INSERT INTO stock_locations (id, name) VALUES ('sloc_trf', 'Transfer')`)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `INSERT INTO inventory_items (id, sku) VALUES ('invitem_trf', 'SKU-TRF')`)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `INSERT INTO inventory_movements
	    (id, inventory_item_id, location_id, reason, delta, stocked_after, reference)
	    VALUES ('invmov_trf', 'invitem_trf', 'sloc_trf', 'transfer', -2, 3, 'invtrf_down')`)
	require.NoError(t, err)

	// 000010 and every migration after it, counted from the set.
	require.NoError(t, db.MigrateDown(ctx, dsn, src, inventory.ModuleName,
		int(highestMigrationVersion(t, src))-9))

	var reason string
	var reference *string
	var delta int64
	require.NoError(t, conn.QueryRow(ctx,
		`SELECT reason, reference, delta FROM inventory_movements WHERE id = 'invmov_trf'`).
		Scan(&reason, &reference, &delta))
	assert.Equal(t, "adjustment", reason, "each row's arithmetic is still true; the pairing is what is lost")
	assert.Nil(t, reference, "an adjustment names nothing")
	assert.Equal(t, int64(-2), delta)
	_, err = conn.Exec(ctx, `INSERT INTO inventory_movements
	    (id, inventory_item_id, location_id, reason, delta, stocked_after, reference)
	    VALUES ('invmov_trf2', 'invitem_trf', 'sloc_trf', 'transfer', 1, 4, 'invtrf_x')`)
	require.Error(t, err, "the narrowed CHECK refuses the reason again")
	assert.Contains(t, err.Error(), `check constraint "inventory_movements_reason_valid"`)

	require.NoError(t, db.Migrate(ctx, dsn, src, inventory.ModuleName))
}
