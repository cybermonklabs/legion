---
title: Coordinator API and CLI
parent: daemon
depends_on: [daemon-state, daemon-supervision, daemon-identity, daemon-workflow, envoy]
paths: [packages/daemon/cmd/legion, packages/daemon/internal/api, packages/daemon/internal/config, packages/daemon/internal/daemon]
---

## Task and wait records

Plan registration accepts independent tasks and their declared dependencies.
State and issue records expose each task's position, attempt, working copy, worker and pull request.
Run-specific answers use the stored run rather than another task's latest role report.
Contract entries narrow additive fields for older callers.

`POST /legion/v1/claims/wait` authenticates the claim's own session and secret.
It accepts `waitingOn` and an RFC 3339 `wakeAt` and declares a wait on that claim's current stored run.
The response identifies the declaration, issue, generation, task, step kind, position, attempt and claim.
It includes declaration and wake times plus the entry and delivery of the taken work.
Invalid text, time, session or run produces no declaration or time wake.

`POST /legion/v1/claims/wait-news` reports actual session news for one declaration id.
A pod-update message does not end the declaration.
The owed answer exposes the declaring session's current wait.
State, issue records and the CLI expose the recorded wait facts.
The Oh My Pi and Claude Code tools map `declare_wait`, `waiting_on` and `wake_at` to this API.
