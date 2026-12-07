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

When a person asks for an estimate, the architect and the planner put each plan task's expected working time in the task's text, in minutes or hours.
`legion-architect/references/plan.md` states this rule, and so do the two roles' prompts under `packages/daemon/internal/prompts/`.
Those prompts are `legacy/go/architect-common.md` and `legacy/roles/planner.md`, or `roles/architect.md` and `roles/planner.md` under `rebuilt`.
Under `legacy`, the rules against giving a person an estimated duration name that estimate as their one exception; under `rebuilt`, `roles/core/common.md` gives no time estimate unless a person asks.
An implementer bases its pull request on another open issue's branch only when its work needs that issue's code.
That issue must be in the same repository and no issue above its own, and the implementer's task must name `acceptance:owner`.
The implementer's prompt states this rule: `legacy/roles/core/implementer.md`, or `roles/implementer.md` under `rebuilt`.
An architect accepts such stacked work only once that issue has merged and the pull request's base is the default branch.
The architect's prompt states that rule whole, and a `base-merged` notice starts it: `legacy/go/architect-common.md`, or `roles/architect.md` under `rebuilt`.
`legion-architect/references/acceptance.md`, "Accepting", points to that rule.

The two Legion skill catalogs ship together.
`packages/pi-shared/src/legacy-skills.json` names the legacy catalog, selected by default.
`role-skills.json` in that package names the rebuilt per-role rows and their pinned community sources.
The rebuilt rows also name four skills of this directory that the legacy catalog does not name: `legion-fast-feedback`, `legion-plan-review`, `legion-pr-state` and `legion-stalled-work`.
The implementer's row names `legion-retro` too, which both catalogs ship.
Discovery selects one catalog from the launch's project-resolved role profile without hiding repository, deployment or Envoy skills.

`legion-controller/references/admission.md` says that Dispatch orders the waiting line, returned work first in each band, and that `admission.rank.unread` says why the daemon starts nothing from the line when it has no current decision.
