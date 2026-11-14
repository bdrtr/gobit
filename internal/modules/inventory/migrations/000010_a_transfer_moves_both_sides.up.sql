-- An eighth reason: units an operator moved from one of the shop's locations to
-- another (ADR 0464). A transfer is written as two rows in one transaction, the
-- source's negative delta and the destination's positive one; neither is an
-- adjustment, and the ledger exists to tell those apart (ADR 0068).
ALTER TABLE inventory_movements
    DROP CONSTRAINT IF EXISTS inventory_movements_reason_valid;
ALTER TABLE inventory_movements
    ADD CONSTRAINT inventory_movements_reason_valid
    CHECK (reason IN ('stock_count', 'adjustment', 'sale', 'return_restock',
                      'replacement', 'cancellation', 'supplier_receipt', 'transfer'));

-- Both rows name the transfer id they share, which is how a reader pairs them.
ALTER TABLE inventory_movements
    ADD CONSTRAINT inventory_movements_transfer_names_its_transfer
    CHECK (reason <> 'transfer' OR reference IS NOT NULL);
