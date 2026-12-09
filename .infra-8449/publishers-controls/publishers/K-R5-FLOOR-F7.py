#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/record/outbox_send.go', '\t_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, "legion.outbox.notice:"+OutboxKey(id))\n\tif err != nil {\n\t\treturn fmt.Errorf("lock logical notice %s: %w", OutboxKey(id), err)\n\t}\n\treturn nil', '\treturn nil')]

if __name__ == "__main__":
    main(CHANGES)
