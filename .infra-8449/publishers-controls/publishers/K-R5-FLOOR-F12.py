#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/daemon/hook_prompt.go', '\treturn posts, r.records.Enqueue(ctx, tx, notice)', '\tfloor := now.Add(time.Hour)\n\tnotice.RetryAfterAt = &floor\n\treturn posts, r.records.Enqueue(ctx, tx, notice)')]

if __name__ == "__main__":
    main(CHANGES)
