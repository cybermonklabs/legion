---
title: Process supervision and runtimes
parent: daemon
depends_on: [daemon-identity]
paths: [packages/daemon/internal/runtime, packages/daemon/internal/supervise, packages/daemon/internal/wakepace, packages/daemon/internal/stream, packages/daemon/internal/shim, packages/daemon/internal/shimwire]
---

## Pod-update scheduling

`packages/daemon/internal/daemon/podupdatescheduling.go` runs the pod-update loop independently of orphan reconciliation and stale-plugin refreshes.
Its full walk retains the one-minute opening pace; a half-minute ask-only pass settles asynchronous round posts on fresh live claims without opening or reopening rounds.
Both share the existing walk turn against the controller's `replace_pod` request and reuse the round clock, holds, queue deduplication and delivery marks.

Workspace reads and runtime replacements run on supervised per-issue goroutines, each with its own store worker context.
Active registration starts before dispatch and lasts through the runtime call, durable replacement-record finish and all round-end posts.
Recovery snapshots active issues before reading records or ended rounds, and does not recover or redecide those issues.
It still permits eligible asks through `askRound` alone.
The runtime's per-pod launch turn and fresh last-word gates remain the final replacement authority.

Committed enqueue, fresh-gated decision, completed-pass step timings and replacement-operation duration/outcome logs distinguish scheduling from completion.
The two-minute deadlines cover eligible enqueues and unheld effective-bound decisions, not replacement completion or post-bound launches.
`scripts/e2e/docs/pod-update-scheduling-kind.md` defines the structured fields and real-process controls.
