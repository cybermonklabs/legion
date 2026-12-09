#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/daemon/outbox.go', '\t\t\t\tif err := r.leasedSettle(ctx, row, settleLocks{kept: true, handOver: true}, func(ctx context.Context, tx pgx.Tx) error {\n\t\t\t\t\treturn r.supersededKeptIn(ctx, tx, row.ID, told)\n\t\t\t\t}); err != nil {\n\t\t\t\t\treturn fmt.Errorf("settle the decisions outbox row %d named to %s: %w", row.ID, tree.root.Key, err)\n\t\t\t\t}', '\t\t\t\tif err := r.writeSettlement(ctx, tree.root.Key, row.ID, func(ctx context.Context, tx pgx.Tx) error {\n\t\t\t\t\treturn r.supersededKeptIn(ctx, tx, row.ID, told)\n\t\t\t\t}); err != nil {\n\t\t\t\t\treturn err\n\t\t\t\t}')]

if __name__ == "__main__":
    main(CHANGES)
