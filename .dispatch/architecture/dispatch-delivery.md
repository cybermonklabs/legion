---
title: Delivery timeline intake and reconcile
parent: dispatch-deploys
depends_on: [contracts, envoy-listener, dispatch-github, dispatch-duty, dispatch-events, dispatch-model, dispatch-refs, dispatch-store]
paths: [packages/envoy/internal/dispatch/delivery, packages/envoy/internal/dispatch/mergewindow, packages/envoy/mergewindowreplay, packages/envoy/internal/dispatch/prclose]
---

`mergewindowreplay` is the one public door onto `mergewindow`, for a caller outside this Go module that holds a stored record of a past window and asks a git engine of its own the conflict questions.
`Questions` builds the snapshot from the record (`BuildSnapshot`), gives it the queue cap the caller names (`QueueCaps.Apply`, as the evaluator's pass does; 0 is no cap) and lists the questions `Needed` asks of it; `Judge` builds it the same way, derives its approval proofs through `ProveCarry`, then answers `Evaluate`'s verdicts with the caller's answers.
A question left unanswered leaves the pull request that asks it Not judged, unless an answered question holds it.
`Questions` has no carry lookups and does not derive approval proofs, so in review mode a holder newly proved by `Judge` can require a directional conflict question it did not list; without that answer `Judge` returns Not judged naming the conflict.
Its types are aliases of those of `mergewindow` and `conflicts`, so it holds no copy of a rule.
`Judge` accepts recorded approval evidence (`Approvals`, `ApprovalReads` and `FirstApproved`) and derives each needed standing approval's proof through `ProveCarry`, as `Evaluator.carry` does; `ProveCarry` calls the window's private prover over the supplied forward-merge answers and conflict-merge accounts (`CarryLookups`), with no I/O or changes to the recorded input.
A missing answer, including a nil lookup, leaves a needed carry unread, naming the approval carry rather than settling the pull request as not ready.
`Judge` refuses only a recorded delivery rank, naming the pull request and `Rank`, since the snapshot derives it from the issue facts.
`Judge` adds no time the window began to watch the repository and no run published at a head, so it judges a repository never read as Not judged rather than given way, and under a cap keeps no published run.
