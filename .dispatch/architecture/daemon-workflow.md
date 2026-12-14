---
title: Admission and workflow
parent: daemon
paths: [packages/daemon/internal/admit, packages/daemon/internal/intake, packages/daemon/internal/workflow, packages/daemon/internal/classify, packages/daemon/internal/dispatch, packages/daemon/internal/notify, packages/daemon/internal/phase, packages/daemon/internal/signals]
---

The testing step moves on the check states Dispatch publishes for the head the tester reported,
not on a verdict in the tester's completion. `packages/daemon/internal/workflow/check_states.go`
stores state events and reconsiders a completed tester's move. It waits until the daemon has every
state event through the serial in the test handoff and has a conclusive state for each check in
the head's set. Passing checks move the task to its next step; a failing check returns the work
with the check and its reason. A missing set or an inconclusive check keeps the task waiting.

When a state event can decide a testing move and totals reading is configured,
`packages/daemon/internal/workflow/step_models.go` reads the relevant agents' live totals before
the event transaction and records the testing step and tester completion the read describes.
Inside the transaction, under the fact lock, it reads the step and completion again. If the move
can now decide but the recorded facts changed, the transaction ends nothing.
`packages/daemon/internal/intake/facts.go` then reads and applies the fact again, with a bounded
number of attempts; the consumer retries a remaining stale-read error.
