---
title: Workspace provisioning
parent: daemon
depends_on: [daemon-supervision]
paths: [packages/daemon/internal/workspace]
---

## Task working copies

Each issue pod provisions one clone that the issue's working copy and every task working copy share.
`Location` places the clone at `<state>/repos/github.com/<owner>/<repo>` and the issue's working copy at `<state>/workspaces/<owner>/<repo>/<issue>`.
Every role receives that issue working copy as `LEGION_WORKSPACE`.
The shim's `adoptionDir` derives the step's working copy from its branch through `TaskDir`.
The issue's own branch uses the issue working copy; another task branch uses a sibling directory named for the lower-case branch without `legion/`.
Independent tasks run concurrently in those separate working copies within the same issue pod.

`ProvisionTask` fetches the task's branch and registers its working copy as a jj workspace of the existing clone.
Each adoption provisions it again so an interrupted checkout can finish before the step runs.
Changes to the shared clone take its clone lock.
Each task checkout holds its own working-copy lock and releases the clone lock before writing files, so another task's checkout need not wait for it.
