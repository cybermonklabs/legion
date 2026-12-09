#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/daemon/outbox_send.go', '\t\tif err := r.records.EndNotice(ctx, tx, row, r.clockNow()); err != nil {\n\t\t\treturn err\n\t\t}', '\t\tif err := r.records.EndNotice(ctx, tx, row, r.clockNow()); err != nil && !errors.Is(err, record.ErrOutboxLeaseLost) {\n\t\t\treturn err\n\t\t}')]

if __name__ == "__main__":
    main(CHANGES)
