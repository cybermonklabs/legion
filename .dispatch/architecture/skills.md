---
title: Skills
parent: legion
paths: [skills]
---
The Markdown instructions that guide the architect, the phase workers, the controller, and every agent using Dispatch and Envoy.

The architect and the planner write an estimate on each plan task they write, its expected working time in minutes or hours: the block's `size` where the block schema takes a write of it, else a `Size:` line in the task's text (`legion-architect/references/plan.md` and the two roles' prompts). The rules against giving a person an estimated duration name that estimate as their one exception. An implementer bases its pull request on another open issue's branch only when its work needs that issue's code, that issue is in the same repository and is no issue above its own, and its task's steps name `acceptance:owner` (`roles/core/implementer.md` of the daemon's prompts), and an architect accepts such stacked work only once that issue has merged and the pull request's base is the default branch (`legion-architect/references/acceptance.md`, "Accepting"). The daemon's `base-merged` notice tells the architect of that merge, and `legion-architect/references/wake-routing.md` has its row.
