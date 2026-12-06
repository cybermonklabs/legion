---
title: Skills
parent: legion
paths: [skills]
---
Reusable Markdown instructions under `skills/` for Legion roles and sessions that use Dispatch and Envoy.
The daemon's embedded role workflow lives in `packages/daemon/internal/prompts/`.
Repository-specific procedures live in `.legion/roles/` and the guides those files name.
The root and package `ARCHITECTURE.md` files hold design guidance and link these component notes.

`dispatch-first` is the shared injected routing text.
`using-dispatch` explains work records and delivery answers, while `asking-well` covers questions for a person.
`dispatch-writing-specs` covers specs and plans, and `plain-words` covers all text a person reads.
Both Envoy plugins ship these skills.
The legacy `dispatch`, `outside-message` and `approval-review` skills remain available until their callers are removed.

The architect and the planner give each plan task that they write an estimate, as the block's `size`.
The estimate is the task's expected working time, in minutes or hours.
The active prompts `roles/architect.md` and `roles/planner.md` under `packages/daemon/internal/prompts/` state this rule.
The shared `roles/core/common.md` asks for no time estimate; the architect and planner name `size` as the requested field.
An implementer bases its pull request on another open issue's branch only when its work needs that issue's code.
That issue must be in the same repository and no issue above its own, and the implementer's task must name `acceptance:owner`.
The implementer's prompt states this rule in `roles/implementer.md`.
An architect accepts such stacked work only once that issue has merged and the pull request's base is the default branch.
The architect's prompt states that rule whole in `roles/architect.md`, and a `base-merged` notice starts it.

`packages/pi-shared/src/role-skills.json` names the only loaded role catalog: rebuilt per-role rows and pinned community sources.
The rows include `legion-fast-feedback`, `legion-plan-review`, `legion-pr-state` and `legion-stalled-work`; the implementer's row also names `legion-retro`.
Discovery gives every role its row without hiding repository, deployment or Envoy skills.
The legacy catalog, prompts and old skill directories remain on disk, unchanged and unselected, until the rollout's final deletion.
