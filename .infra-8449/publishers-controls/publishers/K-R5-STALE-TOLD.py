#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/daemon/parked_decision.go', '\tif err := r.leasedSettle(ctx, row, settleLocks{kept: true}, func(ctx context.Context, tx pgx.Tx) error {\n\t\treturn r.settleToldIn(ctx, tx, row, payload)\n\t}); err != nil {', '\tif err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {\n\t\treturn r.settleToldIn(ctx, tx, row, payload)\n\t}); err != nil {')]

if __name__ == "__main__":
    main(CHANGES)
