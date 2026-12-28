The search-at-a-cut case ran in 47.4–77.5 seconds alone on the build cluster; the longer run exceeded the 60-second case cap. On the local baseline, opening and building the filled fixtures took 27.39 seconds, and 14 serial search requests took another 5.69 seconds.

Use one database and a 642-event corpus instead of 4,235 events. Keep the migrated vector indexes, fill historical text once, and reuse the same cut for the two readers. Protect the designated message from the synthetic version rewrite, which could previously remove it from both walks without failing the test. Both readers still compare the retained windows, intermediate results, every routed page, and per-arm database reads to the frozen main query.

## Verification

- Dispatch API race test alone on the same local PostgreSQL instance with its data on tmpfs: **48.69 s → 24.26 s**. Both readers retained 1,000 of the designated message's 1,003 tied windows and returned the message. Routed requests fell from 14 to 5.
- A scratch Go overlay reduced the head SQL's message-window cap from 1,000 to 999. The test exited 1, reporting 999 versus 1,000 for both readers. No production source, timeout, or exception row changed.
- `gofmt -l` and `git diff --check` passed. Uncached cluster timing is not yet measured at this head.
