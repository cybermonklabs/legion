---
title: Coordinator state and issue record
parent: daemon
depends_on: [daemon-supervision, daemon-identity]
paths: [packages/daemon/internal/store, packages/daemon/internal/registry]
---

## Concurrent task state

`plan_tasks` stores each task's state, place, needs, branch and pending join or agent wait within an issue generation.
Independent tasks can run concurrently; the issue's phase summarizes their standing rather than selecting one task as the issue's only active work.
`AssignTaskBranch` locks the generation's task rows before assigning a branch.
The first task to start takes the issue branch, and other tasks take distinct branches derived from their task slugs.
`plan_branches` retains assigned names when a task is removed, so a replacement in a plan of several tasks cannot reuse its branch.
A replacement of the sole task in a plan that has only given branches to sole tasks continues on the issue branch.

`step_starts` records each step run's task, generation, place and start count as its `StepRef`.
The stored run retains its worker claim, role, entry and pull request independently of sibling tasks.
Task effects use the `TaskID` read from the store, and delayed run effects keep the original `StepRef`.
