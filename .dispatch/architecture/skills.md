---
title: Skills
parent: legion
paths: [skills]
---
The Markdown instructions that guide the architect, the phase workers, the controller, and every agent using Dispatch and Envoy.

`dispatch-first` is the shared injected routing text.
`using-dispatch` explains work records and delivery answers, while `asking-well` covers questions for a person.
`dispatch-writing-specs` covers specs and plans, and `plain-words` covers all text a person reads.
Both Envoy plugins ship these skills.
The legacy `dispatch`, `outside-message` and `approval-review` skills remain available until their callers are removed.

The architect and the planner write an estimate on each plan task they write, its expected working time in minutes or hours, as the block's `size` (`legion-architect/references/plan.md` and the two roles' prompts). The rules against giving a person an estimated duration name that estimate as their one exception. An implementer bases its pull request on another open issue's branch only when its work needs that issue's code, that issue is in the same repository and is no issue above its own, and its task's steps name `acceptance:owner` (`roles/core/implementer.md` of the daemon's prompts), and an architect accepts such stacked work only once that issue has merged and the pull request's base is the default branch, by the rule for stacked work that the daemon's `go/architect-common.md` states whole and that a `base-merged` notice starts; `legion-architect/references/acceptance.md`, "Accepting", points to that rule.
