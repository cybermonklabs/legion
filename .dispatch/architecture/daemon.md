---
title: Go coordinator
parent: legion
depends_on: [pi-envoy]
paths: [packages/daemon, scripts/e2e]
---

The daemon records an issue's experiment group once. `owner` takes the owner's plan.
`default` runs project defaults. `owner-alone` runs task `default` on `implementer:owner`.
The issue's own architect does that step and its retro. Legion's merger still handles the pull request.
Both no-plan groups accept only changes to their running task's text and refuse every stop with `PLAN_NOT_TAKEN`.

Owner reports use `POST /legion/v1/steps/complete` with the actual task, place and stored attempt.
The locked fact rechecks ownership, generation and run identity before any captured pull request is written.
Live credential proofs use the selected run's App and the existing launcher and runtime fences.
Fresh acceptance launch remains disabled until the canonical text producer merges and the real composition is registered.
