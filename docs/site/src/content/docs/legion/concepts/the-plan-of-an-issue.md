---
title: The plan of an issue
description: The plan of an issue.
sidebar:
  order: 6
---
<span id="the-plan-of-an-issue"></span>

The [table](/legion/legion/concepts/phase-workers/#phase-workers) is the line of the **default steps**. Each architect of a tree, the root's or a
sub-architect's, is an owner of each issue that stands in that tree now, and can give an issue a
**plan** that picks which of these steps it runs and in what order: one task whose steps are
some of `planner implementer tester reviewer acceptance:owner`, in the order the owner names them,
with `implementer` among them and before each `tester`, `reviewer` and `acceptance:owner` step,
since each of those reads the pull request the implementer opens,
where `acceptance:owner` is the architect's own acceptance in `accepting`. It writes
the plan as the issue's `plan.md` document, with one `plan_task` block such as
`:::plan_task{#a steps="implementer reviewer"}` whose text says what the task must deliver, and
gives that version to Legion with the `legion` tool's `register_plan` before the issue's work
starts: for a child, before `release_children` releases it, since a released child can start its
first step in the same admission pass. Legion holds a plan given for a child it has not recorded
yet, and the child's first step takes the newest plan its owner gave. Legion runs only those steps,
in the order the plan names them, then the retro and the merge, so an issue with that plan runs no
planner and no tester. Legion refuses any other plan with `PLAN_REFUSED` and its reasons: the
first reasons of each kind of cause, and one more reason for each kind with more that counts the
rest of it. Each reason quotes the plan's words and lists its task ids within a bound of bytes,
and a task id outside the form Dispatch records a step's task under (lowercase letters, digits and
hyphens, starting with a letter or a digit, at most 64 bytes) is refused, so the answer has a bound in bytes
whatever the plan holds. An issue whose owner gives it no plan, or a task with
no steps, runs the project's default steps, `projects.<KEY>.default_steps` in `legion.yaml`,
which are `planner implementer tester reviewer acceptance:owner` unless the project sets others;
so does an issue whose work started before its owner gave it a plan, until the owner stops that
task with `stop_task` and gives a plan whose one task replaces it.
Set `default_steps` only once every daemon that reads the file runs a release that knows it: an
earlier daemon refuses the whole file (`Unknown key "projects.<KEY>.default_steps"`).
An issue that leaves its tree, as an orphan admitted again as a root of its own does, takes no plan
its earlier owner gave: at its first step Legion deletes that plan, logs
`workflow: a plan of an earlier owner is not taken`, and tells the issue's architect once, in a
`plan-not-taken` notice, which version it did not take and which plan the step runs instead, the
new owner's or the default steps.
An issue that a project's experiment drew into a group whose issues run the project's default
steps (an arm's `plan: default`) runs the task `default`.
Its owner can give a version that changes nothing but the text of that running task, which Legion
takes as for any issue.
Once the daemon records the issue, every other `register_plan` of its owner and every `stop_task`
are answered `409 PLAN_NOT_TAKEN`, naming the group.
A plan its owner or an earlier owner gave before the issue's first step is deleted at that step.
Each version it deletes is logged as
`workflow: a plan is not taken: the issue's group runs the project's default steps`.
It is not logged as an earlier owner's plan.
The step tells them in one `plan-not-taken` notice, which names each version and the group and
offers no `register_plan`.

A deployment can define roles of its own in `legion.yaml`: `roles` names each one with its `type`
(one of `design`, `planning`, `implementation`, `testing` and `review`, or a type `role_types`
adds) and its `prompt_file`, and may name its `model` and its `github_app`, `implement` or
`review` (`review` where it names none, and the only one a role of the type `review` may name).
The loader and `legion config check` judge these keys and the state's settings show them.
`worker_backends`, `role_config_files` and `worker_stall_backstop_hours` take such a role, but nothing runs a role of
the deployment yet.

A step a plan leaves out hands its duty on. With no tester step, the implementer's own results
against the issue's checks are the evidence, and a reviewer step refuses to approve while any of
them has no pass at the head. With no reviewer step, nothing approves the head, so on a base that
requires an approving review the merger waits and tells the architect which review is missing.
The implementer then writes the pull request body's `Look at first` and `Not proven / risk` lines
at each round, and before each completion, its retro's included, answers and resolves each bot
review thread still open, naming each one it declined to the architect. With no acceptance step,
the last step passing starts the retro; a parent that gets there while something holds its
acceptance is held before its retro, and its architect is told what holds it: an issue beneath it
still in the workflow, a root of another tree whose design rests on its approval and is still in
the workflow, or an open Dispatch child of it, one never released included. Legion starts the
retro by itself once none of them holds it.
`dispatch steps --issue <KEY>` prints each run of each step of an issue.

