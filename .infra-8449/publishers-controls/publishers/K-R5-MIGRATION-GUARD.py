#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/store/migrations/20261209093533_outbox_retry_after.up.sql', "--   IF EXISTS (SELECT 1 FROM outbox WHERE retry_after_at > now()) THEN\n--     RAISE EXCEPTION 'outstanding send floors prohibit a floor-unaware downgrade';\n--   END IF;", '--   -- guard omitted')]

if __name__ == "__main__":
    main(CHANGES)
