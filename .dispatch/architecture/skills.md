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

When a person asks for an estimate, architects and planners put expected working time in the task's text.
Their active prompts under `packages/daemon/internal/prompts/roles/` state this rule.
An implementer bases its pull request on another open issue's branch only when its work needs that issue's code.
That issue must be in the same repository and no issue above its own, and the implementer's task must name `acceptance:owner`.
The implementer's prompt states this rule in `roles/implementer.md`.
An architect accepts such stacked work only once that issue has merged and the pull request's base is the default branch.
The architect's prompt states that rule whole in `roles/architect.md`, and a `base-merged` notice starts it.

`packages/pi-shared/src/role-skills.json` names the only role catalog and its pinned community sources.
Its five Legion skills are `legion-fast-feedback`, `legion-plan-review`, `legion-pr-state`, `legion-stalled-work` and `legion-retro`.
Discovery gives each role its row without hiding repository, deployment or Envoy skills.
The plugin pack derives its Legion skills from these rows.
`legion-pr-state` also explains per-head standing results, CI evidence and carried passes.
