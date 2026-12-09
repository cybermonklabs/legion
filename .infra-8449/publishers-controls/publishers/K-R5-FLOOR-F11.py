#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/record/store.go', '\tif _, err := lockNoticeRow(ctx, tx, id, true); err != nil {\n\t\treturn false, err\n\t}\n\ttag, err := tx.Exec(ctx, "delete from outbox where id = $1 and lease_token = $2", id, leaseToken)', '\tlogical, err := lockNoticeRow(ctx, tx, id, true)\n\tif err != nil {\n\t\treturn false, err\n\t}\n\tif logical != 0 {\n\t\tif err := endLogicalNotice(ctx, tx, logical, id, time.Now().UTC()); err != nil {\n\t\t\treturn false, err\n\t\t}\n\t}\n\ttag, err := tx.Exec(ctx, "delete from outbox where id = $1 and lease_token = $2", id, leaseToken)')]

if __name__ == "__main__":
    main(CHANGES)
