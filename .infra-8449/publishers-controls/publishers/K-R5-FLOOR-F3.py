#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/daemon/outbox_send.go', '\tif state.RetryAfterAt != nil && state.RetryAfterAt.After(r.clockNow()) {\n\t\treturn sendDeferred{at: *state.RetryAfterAt}\n\t}', '\tif false && state.RetryAfterAt != nil && state.RetryAfterAt.After(r.clockNow()) {\n\t\treturn sendDeferred{at: *state.RetryAfterAt}\n\t}'), ('packages/daemon/internal/record/store.go', '\ttag, err := tx.Exec(ctx, `update outbox set next_at = greatest($2::timestamptz, retry_after_at)\n\t\twhere id = $1 and next_at > greatest($2::timestamptz, retry_after_at)`, row.ID, now)', '\ttag, err := tx.Exec(ctx, `update outbox set next_at = $2::timestamptz\n\t\twhere id = $1 and next_at > $2::timestamptz`, row.ID, now)')]

if __name__ == "__main__":
    main(CHANGES)
