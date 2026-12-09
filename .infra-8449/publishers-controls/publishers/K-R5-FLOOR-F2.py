#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/record/outbox_send.go', '\t\terr := tx.QueryRow(ctx, `select true from outbox where id=$1 and `+heldUnder("$2")+` for update`, id, leaseToken).Scan(&held)\n\t\tif errors.Is(err, pgx.ErrNoRows) {\n\t\t\treturn nil\n\t\t}', '\t\terr := tx.QueryRow(ctx, `select true from outbox where id=$1 for update`, id).Scan(&held)\n\t\tif errors.Is(err, pgx.ErrNoRows) {\n\t\t\treturn nil\n\t\t}')]

if __name__ == "__main__":
    main(CHANGES)
