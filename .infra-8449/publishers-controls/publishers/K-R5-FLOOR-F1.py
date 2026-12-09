#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/record/outbox_send.go', '\t\tretry_after_at=greatest(retry_after_at,$6::timestamptz),\n\t\tnext_at=least(greatest($3::timestamptz,retry_after_at,$6::timestamptz),$7::timestamptz),', '\t\tretry_after_at=$6::timestamptz,\n\t\tnext_at=least(greatest($3::timestamptz,$6::timestamptz),$7::timestamptz),')]

if __name__ == "__main__":
    main(CHANGES)
