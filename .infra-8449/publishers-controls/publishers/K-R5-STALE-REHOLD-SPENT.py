#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/daemon/notice_exceptions.go', '\t\tif claims != 0 {\n\t\t\treturn r.leasedSettle(ctx, reported.leased, settleLocks{kept: kept, handOver: kept}, func(ctx context.Context, tx pgx.Tx) error {\n\t\t\t\tif kept {\n\t\t\t\t\tif err := r.spentKeptIn(ctx, tx, issue, claims, key); err != nil {\n\t\t\t\t\t\treturn fmt.Errorf("settle the decisions outbox row %d named to %s: %w", claims, issue, err)\n\t\t\t\t\t}\n\t\t\t\t}\n\t\t\t\tstore.OnCommit(ctx, spent)\n\t\t\t\treturn r.endReportedNoticeIn(ctx, tx, reported)\n\t\t\t})\n\t\t}\n', '\t\tif claims != 0 {\n\t\t\tspent()\n\t\t\tif kept {\n\t\t\t\tif err := r.spentKept(ctx, issue, claims, key); err != nil {\n\t\t\t\t\treturn err\n\t\t\t\t}\n\t\t\t}\n\t\t\treturn r.endReportedNotice(ctx, reported)\n\t\t}\n')]

if __name__ == "__main__":
    main(CHANGES)
