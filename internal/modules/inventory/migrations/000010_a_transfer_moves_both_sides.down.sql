-- The reverse of 000010, in the reverse order.
--
-- Rows whose reason is 'transfer' would violate the narrowed CHECK, so they are
-- rewritten as adjustments with no reference first, as 000009's reverse does
-- with a supplier receipt: each row's arithmetic is still true, and what is lost
-- is that two of them were one move.
ALTER TABLE inventory_movements
    DROP CONSTRAINT IF EXISTS inventory_movements_transfer_names_its_transfer;

UPDATE inventory_movements SET reason = 'adjustment', reference = NULL
WHERE reason = 'transfer';

ALTER TABLE inventory_movements
    DROP CONSTRAINT IF EXISTS inventory_movements_reason_valid;
ALTER TABLE inventory_movements
    ADD CONSTRAINT inventory_movements_reason_valid
    CHECK (reason IN ('stock_count', 'adjustment', 'sale', 'return_restock',
                      'replacement', 'cancellation', 'supplier_receipt'));
