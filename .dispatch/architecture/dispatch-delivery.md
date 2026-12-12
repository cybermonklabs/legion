---
title: Delivery timeline intake and reconcile
parent: dispatch-deploys
depends_on: [contracts, clock, envoy-listener, daemon-api, dispatch-checks, dispatch-github, dispatch-duty, dispatch-events, dispatch-graph, dispatch-issues, dispatch-legion, dispatch-model, dispatch-platform, dispatch-refs, dispatch-store, dispatch-text]
paths: [packages/envoy/internal/dispatch/delivery, packages/envoy/internal/dispatch/mergewindow, packages/envoy/mergewindowreplay, packages/envoy/internal/dispatch/prclose]
---

`mergewindowreplay` is the public entry point to the merge window's rules for callers outside the Envoy Go module that hold recorded window facts.
Its planning and evaluation are pure: `Prepare` builds one snapshot with `BuildSnapshot` and `QueueCaps.Apply`, which applies a configured cap only when the recorded required checks include `merge-window` (0 means no configured cap), and refuses a recorded delivery `Rank` because the snapshot derives it from issue facts.
`Prepared.CarryQuestions` exposes the exact ordered, deduplicated carry selection shared with `Evaluator.carry`, including each stacked layer's own base and the live eligibility rules.
`Prepared.ProveCarry` uses the canonical `ProveCarry` prover with recorded forward-merge answers and GitHub account identities.
It reads no extra pairs outside that pass's selection, and invents no identities from Git emails.
The resulting `Window.Questions` calls `Needed` after approval proofs have been derived, so a valid carried approval's dependent directional questions are included.
`Window.Judge` calls `Evaluate` on that same snapshot with the caller's conflict answers.
Missing answers, old-worker carry answers without a complete merge list, errors and missing accounts remain unread; a question left unanswered leaves its pull request Not judged unless an answered question holds it.
Recorded unknown review, check, draft, stack, queue and account facts stay unknown.
No watch-start or published-run facts are invented: a never-read repository remains Not judged rather than giving way, and a cap keeps no published run.

`NewLocalExecutor` is the explicit local filesystem/Git boundary, separate from pure planning and evaluation.
Its `Conflicts` and `ForwardMerges` methods call the canonical conflict worker's batch machinery directly, without HTTP, JSON or unused HTTP routing.
The executor creates fresh owned scratch under a caller-owned parent and a temporary `file://` origin with alternates into the captured bare, regular or worktree clone.
The captured source is never modified or deleted; its remotes and credentials are not imported, and there is no network or GitHub fallback.
Missing commits or blobs return error answers, never a silent clean result.
`LocalExecutor.Close` stops new calls, waits for in-flight calls and canonical maintenance, then removes only its owned directories, leaving caller-created inputs intact.
These boundaries alone establish neither coverage of a recorded week of pull requests nor a replay result for that week.
