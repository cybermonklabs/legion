#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/record/store.go', "\t\tand not (payload->'catch_up'->'kept' is not null and exists (select 1 from outbox live\n\t\t\twhere live.kind = outbox.kind and live.issue = outbox.issue\n\t\t\tand coalesce((live.payload->>'resend_of')::bigint, live.id) = coalesce((outbox.payload->>'resend_of')::bigint, outbox.id)\n\t\t\tand live.lease_token <> ''))`", '\t\tand true`')]

if __name__ == "__main__":
    main(CHANGES)
