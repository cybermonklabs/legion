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

## 4. The phases run

After approval the daemon starts the issue's steps. On the default steps it starts the planner,
then the implementer, which opens the pull request, then the tester and the reviewer. The issue's
status follows: `in_progress`, `testing`, `needs_review`, then `retro` once the reviewer has
approved and the architect has accepted.

![The issue after the phases ran: Retro in its header, and its activity newest first: the Legion daemon's status updates, the architect's acceptance, one update from the implementer, and alice's approval of the spec.](/legion/media/legion/status-events.png)

## 5. The pull request

The pull request's body follows Legion's template: the outcome, why, the change, how it was
proven, what is not proven, and after the merge the production check your project asks for. Legion's reviewer approves it
as the review App. In Dispatch, the issue's Details, which the Details button on its header opens,
links the pull request.

![The issue header with its Details open, and the pull request Legion opened linked there as #42.](/legion/media/legion/pull-request.png)

## 6. The acceptance

On the default steps, when the reviewer approves, the architect reads the evidence (the tester's
handoff, each check of the issue with its latest result, the approval of the head) and accepts the
change: it posts a comment on the issue, then signs off with the `legion` tool's `sign_off`, which
starts the merger and the retro together, since the acceptance is the last of the default steps,
and sets the issue's status to `retro`. A change that falls short goes back to an earlier step of
its task instead. The implementer's retro runs beside the merge: it moves no work back and holds
neither the merge nor the close. An issue whose run started before the retro moved beside the merge
keeps the retro before the merge.

## 7. The merge

The merger reads the pull request and merges it itself, at the head it read and under a message
it writes — the pull request's title and number, with an empty body — so GitHub's own default,
which joins every commit message of the branch, puts none of Legion's internal trailers on your
default branch. The merge lands under the repository's own rules, the checks it requires among
them. The merge closes nothing by itself: the daemon reads the merged pull request and moves the
issue to `verifying`, with the status `testing`, where it waits for its checks. The issue's
document `close-wait.md` names what its close waits for.

## 8. The production check and the close

After the merge the tester gets the production check in its live session, or in a fresh one where
the task had no tester step — the role your project's `production_check` names, which is the
tester unless the setting is `off`, where no check opens. It asks your deploy
role to carry the merge and waits for no reply. When production does not carry the merge yet, or
carries it with a requirement only the deploy can show still unobserved, it reports `pending` with
`wake_at`, the time it wants to look again, and the daemon brings it back at that time. On the
check's last look, such a requirement still unobserved is `pending`, which closes the check as not
run and leaves the issue open. A requirement observed as not met is a `fail`, which starts the
next change of the issue by itself. Nothing else starts a look of an open check. Between looks a
message to the checking role still reaches its saved session, and it starts no look. The look that
finds the merge in production drives the change and records a result of each check of the issue
that runs after the merge (for a check with `subject` `production` or `graph`, at the commit
`dispatch results` names as its program's deploy, which holds the merge), naming what woke the
look. Dispatch keeps those results: the pull request's one `Checks:` line names
`dispatch results --issue <KEY>`, which shows them, and the pull request's full head commit.

When each check of the issue passes and the production check passes, the daemon closes the issue:
its status becomes `done`.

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
