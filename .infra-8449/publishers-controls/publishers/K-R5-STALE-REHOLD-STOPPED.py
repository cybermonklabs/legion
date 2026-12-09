#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/daemon/notice_exceptions.go', '\t\t\tif claims != 0 {\n\t\t\t\treturn r.leasedSettle(ctx, reported.leased, settleLocks{kept: kept}, func(ctx context.Context, tx pgx.Tx) error {\n', '\t\t\tif claims < 0 {\n\t\t\t\treturn r.leasedSettle(ctx, reported.leased, settleLocks{kept: kept}, func(ctx context.Context, tx pgx.Tx) error {\n')]

if __name__ == "__main__":
    main(CHANGES)
