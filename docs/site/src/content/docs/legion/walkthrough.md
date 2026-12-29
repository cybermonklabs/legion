---
title: Walkthrough
description: One issue going through Legion from handover to its merge, the production check your project's production_check setting opens after it, and the close when its checks pass, as you see it in Dispatch, and an example Legion daemon in the operator's terminal.
sidebar:
  order: 6
---

This page follows one issue through Legion, step by step, and each step names what you see. The
screenshots and the narrated video show example data: a Storefront project in Dispatch. The two
terminal recordings in [the operator's view](#the-operators-view) show an example daemon:
`legion status`, `legion state` and `legion claims list`, then the controller starting and
registering with it.

<video controls preload="metadata" poster="/legion/media/videos/legion-issue-journey.jpg" style="width: 100%" aria-label="Walkthrough: handing an issue to Legion and getting it back ready to merge">
  <source src="/legion/media/videos/legion-issue-journey.mp4" type="video/mp4">
  <track kind="captions" src="/legion/media/videos/legion-issue-journey.vtt" srclang="en" label="English" default>
</video>

## 1. Hand the issue over

The issue has a title that states the outcome and a spec with acceptance criteria. You add the
`legion` label from the issue header and set the status to `todo`.

![An issue handed to Legion: the label picker open on its header with legion selected, and the status Todo.](/legion/media/legion/handover.png)

## 2. Admission and the architect's claim

With a slot free, the daemon admits the issue: the status becomes `in_progress`, and moments later
the architect claims it, so the issue shows it as claimed by Legion's session.

![The issue after admission: status In progress, claimed by the issue's architect, with the claim in its Conversation.](/legion/media/legion/admitted.png)

## 3. Decisions and the spec approval

The architect grows the spec into a design and writes each open question as an ask block, which
reaches the assignee's Inbox. Once every block is answered, it asks for approval with a summary.
The Inbox opens the request in its reading column: the spec as the version to approve, with
**Approve** and **Request changes** above it.

![The spec's design with an open ask block: the architect's question, its recommendation, and two options to answer.](/legion/media/legion/decision-block.png)

![The architect's request to approve the spec, selected in the Inbox's reading column: Approve and Request changes at the head of the column, and the version it asks about below them.](/legion/media/legion/spec-approval.png)

## 4. The tasks run

After approval the daemon starts ready tasks in the selected plan.
In the standard workflow, the planner runs first, then the implementer.
The tester and reviewer can start together on the reported revision.

![The issue still In progress after its acceptance, with the architect's acceptance, the implementer's update and the spec approval in its activity.](/legion/media/legion/status-events.png)

## 5. The pull request

The pull request's body follows Legion's template: the outcome, why, the change, how it was
proven, what is not proven, and after the merge the production check your project asks for. Legion's reviewer approves it
as the review App. In Dispatch, the issue's Details, which the Details button on its header opens,
links the pull request.

![The issue header with its Details open, and the pull request Legion opened linked there as #42.](/legion/media/legion/pull-request.png)

## 6. The acceptance

In the standard plan, the architect accepts the work once the current test and review results stand.
It records its decision against the goal, requirements and evidence at the assigned revision.
If a requirement is unmet, its report names the affected unmerged task.
The merger and retro can run together when the required results hold.

## 7. The merge

The merger reads the pull request and merges it itself, at the head it read and under a message
it writes — the pull request's title and number, with an empty body — so GitHub's own default,
which joins every commit message of the branch, puts none of Legion's internal trailers on your
default branch. The merge lands under the repository's own rules, the checks it requires among
them. Dispatch records delivery and waits for the other planned deliveries and applicable checks before verified close.

## 8. The production check and the close

Where the project configures `production_check`, the tester receives a check for the actual merge, in its existing session when available or a fresh one.
When production does not carry the merge yet, or
carries it with a requirement only the deploy can show still unobserved, it reports `pending` with
`wake_at`, the time it wants to look again, and the daemon brings it back at that time. On the
check's last look, such a requirement still unobserved is `pending`, which closes the check as not
run and leaves the issue open. A requirement observed as not met is a `fail`, which Dispatch
records as a defect for the architect to plan a new task of the issue. Nothing else starts a look of an open check. Between looks a
message to the checking role still reaches its saved session, and it starts no look. The look that
finds the merge in production drives the change and records a result of each check of the issue
that runs after the merge (for a check with `subject` `production` or `graph`, at the commit
`dispatch results` names as its program's deploy, which holds the merge), naming what woke the
look. Dispatch keeps those results: the pull request's one `Checks:` line names
`dispatch results --issue <KEY>`, which shows them, and the pull request's full head commit.

When the required deliveries and checks stand, each child is closed and no defect or request remains open, Dispatch sets the issue to `done`.

![The issue closed as Done, with the architect's acceptance on it.](/legion/media/legion/signed-off.png)

## The operator's view

An operator's terminal on an example daemon: `legion status`, `legion state` and
`legion claims list` read it, with one issue's architect running; then `legion controller start`
starts the project's controller, which registers with that same daemon. Last, the controller's
daily report in Dispatch.

<video controls preload="metadata" poster="/legion/media/videos/legion-state.jpg" style="width: 100%" aria-label="Terminal recording: legion status, legion state and legion claims list on an example daemon">
  <source src="/legion/media/videos/legion-state.mp4" type="video/mp4">
  <track kind="captions" src="/legion/media/videos/legion-state.vtt" srclang="en" label="English" default>
</video>

The recording shows a start prompt. `legion controller start` now claims the role without starting a turn.

<video controls preload="metadata" poster="/legion/media/videos/legion-controller.jpg" style="width: 100%" aria-label="Terminal recording: legion controller start, and the controller registered with the daemon">
  <source src="/legion/media/videos/legion-controller.mp4" type="video/mp4">
  <track kind="captions" src="/legion/media/videos/legion-controller.vtt" srclang="en" label="English" default>
</video>

![The project's Legion daily report issue, parked in Icebox, with the controller's report for the day: the issue Legion finished and its pull request, nothing running, and the free slots.](/legion/media/legion/daily-report.png)
