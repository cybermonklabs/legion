---
title: Using Legion
description: Hand an issue to Legion, answer its questions and approve its spec, review and merge its pull request where it has one, and read what each Dispatch status means.
sidebar:
  order: 3
---

This page is for the person whose issue Legion works: you write the issue, answer the architect's
questions, approve the spec, and review the pull request where the issue's steps open one.
Everything happens in
[Dispatch](/legion/dispatch/) and on GitHub; you never need the `legion` command.

## Before you start

- **The issue must be in a Dispatch project a Legion daemon runs.** Each daemon runs the projects its
  operator configured; ask your operator which ones.
- **Assign the issue to the person who will answer for it.** Questions without an explicit
  recipient reach the assignee, or the project's default while the issue has no assignee.
  A create normally takes its creator, its same-project parent's assignee, or the project's
  default. An API create with `unassigned: true` leaves the issue unassigned.
- **Write the outcome, not the steps.** A title that says what someone can do afterwards, and a spec
  with the problem, the acceptance criteria and how you would check them, give the architect what it
  needs. It extends your spec rather than replacing it, and it asks about anything it cannot decide.
  Child issues you have already created are adopted as part of the work.

## Hand an issue to Legion

1. Open the issue in Dispatch and add the label **`legion`** from the issue header.
2. For a new issue (status `triage`), that is the whole handover: your label is queued by the
   daemon, and the issue moves to `todo` itself. For a parked issue (`backlog` or `icebox`), set
   its status to **`todo`**, or approve its spec: your approval queues it the same way when the
   issue has no parent or a parent of another project. An approval that Dispatch carries in your
   name from an earlier one does
   not queue it. An approval that Legion applies after the issue's status changed again (it reached
   Legion late, or the operator replayed it) does not queue the issue either: set its status to
   `todo` instead.

When a slot is free the daemon admits the issue and the status changes to `in_progress`; when
every slot is taken, the issue waits in `todo` for a free slot, in the order the line gives it ([Admission and the `legion` label](/legion/legion/concepts/#admission-and-the-legion-label)).
A slot is one issue the daemon has started, a root or a child, so a tree of four issues at work
holds four of them. An issue keeps its slot through a wait on you or on a review, and its
agents stay live beside it. A started issue that waits on another issue gives its slot back, and
nothing of its work stops, except a parent that an open child of its own holds: its phase stops,
and it waits in `awaiting_children` until no child under it is open. In `accepting`, `retro` and
`merging` an issue holds a slot only once the reviewer approved its current head, and it keeps
that slot there until the merge moves it out of `merging` or until it leaves the workflow; without
that approval it holds none there. In `verifying`, after its merge, it holds no slot at all. A step
after `accepting` whose phase keeps a slot waits for one again
([Admission and the `legion` label](/legion/legion/concepts/#admission-and-the-legion-label)).
A label an agent session set on an issue in `triage` goes to the controller instead: the controller
decides whether to admit it or leave it for you, and parks it only when a person asked for that or
its work is done, folded into another issue or no longer needed.

The controller never takes an issue on its own, whatever slots are free: Legion works what a person
hands it, and the clear defects its own agents report. You can also ask the
controller to hand an issue over for you, in a message or in Slack. An agent that finds a defect
outside its own issue whose fix needs no choice of yours fixes it itself, in a separate pull
request of its tree, from the repository's default branch, in whichever repository the
defect is. The controller
files the defect labelled `legion` when the agent's token does not reach the repository, and it
passes no defect on to a tree. When the problem needs a decision, a deploy
window or work much larger than the agent's own, the agent asks you in a Dispatch ask whether to
file one, rather than filing it. Answer with `File it for Legion` and the controller files it
labelled `legion`.

Do not label a child issue under a parent of its own project: it runs under its tree once the root
is admitted. An issue under a parent of another project is the top of a tree of its own, and runs
only with its own `legion` label, in its own project. The children do
the work first: an issue starts no phase of its own while Dispatch shows an open child under it,
so a parent's own work, and its pull request where it has one, is built and merged after its children's. A child filed under an
issue already at work stops that issue's phase. The issue waits, shown `in_progress`, and goes on
by itself once its children are done ([Concepts](/legion/legion/concepts/#trees-and-the-architect)).

## Ask Legion in Slack

In a Slack channel your operator connected to the project, mention the Legion app (`@Legion`) and
the project's controller answers in that thread:

- A question about what Legion is doing ("what are you working on?", "where is ACME-12?") is
  answered from the daemon's state and Dispatch.
- A request for work is filed as a Dispatch issue in the project, and the reply names it with its
  link. The issue carries the `legion` label, so Legion takes it, only when you ask Legion to do the
  work; otherwise it waits for a person to hand it over.
- A question an issue's architect owns is passed to that architect, and the reply says so; its
  answer comes on the issue.

The controller answers only the channels the operator listed, and not while it is stopped: a
mention made then gets no reply, so ask again once it runs.

## Answer the questions and approve the spec

Shortly after admission the architect claims the issue (the issue shows **Claimed by** Legion's
session), then grows your spec into a design: how the work splits, how each outcome is proven, and
the decisions it needs from you. Each open question is an **ask block** in the spec, with
options and a recommendation, and it reaches your Inbox.

1. Answer each ask block. The architect reads every answer and revises the spec.
2. When nothing is open, the architect asks you to approve the spec, with a short summary of what
   the work will do that you have not already agreed to. Approve it from the approval question in
   your Inbox or with **Approve** in the document's header.
3. If it is not right, choose **Request changes** and say why. The architect revises the spec and
   asks again.

No code is written until you approve.
The approval is for that version of the spec: if the spec changes afterwards, you are asked again.
(`gates.design` says which documents of the root issue a person approves: by default the spec, and also the issue's Verification document when the architect asks you to approve both in one request, and a deployment can add the issue's Verification document, approved the same way.
A deployment that sets `gates.design: []` turns the design gate off; then the work starts as soon as the spec is written, and nobody is asked.)

If a phase gets stuck, or the architect hits something only a person can decide, it asks you the
same way: a question in your Inbox that says what is blocked, the options, and what it recommends.

## Follow the work

The issue's status tells you which phase is running (see [What each status means](#what-each-status-means)).
The issue's events show each status change, and the architect's messages there say what changed
and why. Where the issue's steps open a pull request, it appears under the issue's external links, and its body carries the line
`Dispatch: <KEY>` pointing back to the issue.

## Review the pull request

You can read the pull request at any time, where the issue has one. Legion writes its description from a fixed
template at the step that opens it (the implementer's, on the default steps), and the later phases fill in their own lines:

- **Outcome** and **Why**: what changes for a user, and the issue it answers.
- **Proven by** and **Checks**: one line per check of the issue's Verification document, each the
  line Dispatch printed when the result was recorded — the check, when it runs, the verdict, the
  commit it ran at and the role that ran it.
- **Look at first** and **Not proven / risk**: written by Legion's reviewer, or by its implementer
  on a task whose plan has no reviewer step, naming where a wrong decision would hurt and, where
  one stands, a risk.
- Each check that runs after the merge, recorded by the role your project's `production_check`
  names — the tester, unless the setting is `off`, where no production check opens — once your
  deploy carries the change. Its line reads `not yet run` until then. On the production check's
  last look, a requirement still unobserved is `pending`, which closes the production check as not
  run, and one observed as not met is a `fail`.
  Legion keeps a separate production check for each eligible merge of the issue, including a linked pull request's merge.
- Any line your repository's own instructions derive from the paths the change touches, such as a
  checklist named for each kind of path: after the task's last step, the retro recomputes it for
  the whole change, the way those instructions say.

Legion's reviewer posts its review as the review App. While Legion's reviewer reviews a pull request in `needs_review`, a review from anyone with write access to the
repository, submitted on GitHub, counts the same way:
**Request changes** sends the work back with your comments (to the implementer, on the default steps), and an approval of
the head can end the round once Legion's reviewer has completed its round at that head. Until then
your approval waits: a review the reviewer submits after it decides the round instead, and the
reviewer's completion at the approved head with no review of its own ends the round on your
approval. A completion at another head leaves the round stuck until the reviewer reviews the head
you approved. An agent can approve on a
person's account, and nothing in the approval says so.
A review step the architect does itself, and one on an issue with no pull request, end by the verdict their agent reports, and no review on GitHub decides them.
A review from an account without write
access decides nothing, since any GitHub account can review a public repository's pull request,
and a plain comment moves nothing. Legion's handoffs are records on the Dispatch issue, never
commits, so the pull request's file list shows only the change and the merge brings no handoff
onto the default branch.

## Merge

When the task's steps have passed, the merger merges each pull request of the issue itself, a
linked one only where an approval stands at its head, while the
implementer's retro runs beside it: the pass of the last step starts the two together, and the retro
moves no work back and holds neither the merge nor the close; on a task with no acceptance step it
reports a requirement it finds unmet as a defect. An issue whose run started before the retro moved
beside the merge keeps the retro before the merge. The merger
merges as the implement App, at the head it read, which it names as the head GitHub must match. It
writes the squash commit's message itself — the pull request's title and number, and an empty
body — so GitHub's own default, which joins every commit message of the branch, never puts
Legion's internal trailers on your default branch. On a base with a merge queue it enqueues the
pull request instead.
An issue with no pull request has no merge: it moves to `done` when its retro ends.

The repository's branch protection and code-owner rules decide when it lands: a review
only you can give is waited for. Legion turns auto-merge on nowhere, approves no pull request on
your behalf and changes nobody's right to merge.

The merge does not close the issue by itself.
Once GitHub reports the pull request merged, the issue moves to `verifying`, with the status `testing`, and holds no slot.
While another pull request of the issue holds its close, it waits in `merging` instead.
It closes when each check of its Verification document passes at a basis that counts for the recorded merge, each eligible merge's production check passes where your project runs one, no issue or open child beneath it is in the workflow, no defect waits and no next change is open.
So a root with work still running beneath it waits there until the rest of its tree is done, and no child's finished work is cut off.
The issue's document `close-wait.md` says what its close waits for: Legion writes it again at each change of the wait, and its last version says when the issue closed.
A check that fails after the merge, or a failed production check, starts the next change of the same issue by itself, without another design approval.
Repository work needs a new pull request on the same branch.
A change with no own pull request and only an external record corrected can use [independent recorded results](/legion/legion/concepts/#a-next-change-without-a-pull-request).
Only a new version of the Verification document that you approve removes or rewords a check.
Where the issue's task has an acceptance step, the change was accepted before the merge (on the default steps, once the reviewer approved it): by the architect, with a comment on the issue summarizing the evidence, the issue's goal and each requirement of its spec among it, and the daemon refuses the architect's acceptance while an issue beneath it is still being worked, so a parent is accepted after its children; or, where the step names no key, by a fresh agent of the role `acceptance`.
After the merge the role your project's `production_check` names — the tester, unless the setting is `off` — checks the change in production and records what it saw as results of the issue's checks that run after the merge, with each result's line on the pull request, so look in both places.
Each look that finds the deploy missing says when it wants to look again; besides that, only the
check's bound and the retry of a look nobody reported bring it back. On its last look a requirement
still unobserved is `pending`, which closes the check as not run and leaves the issue open; after
that, each result recorded for a check without a pass brings it back once more.
After the close the tree lingers for three days (`linger_hours`, 72 by default) in case the work
resumes: its sessions are kept, and under Kubernetes its pods and their disks go at the close, and
a re-admission makes them afresh.
An issue whose retro after the close is open keeps its pod past the close, until the retro ends.
An issue whose production check is open has its pod for each look: the pod goes when the look
ends, comes back for the next look, and goes for good when the check closes.

## Stop, park or rerun

- **To stop Legion working an issue**, move it to `backlog` (or `icebox`) from the Dispatch
  dashboard. A person's move takes the tree out at once and the slots its issues held go to the next issues in line; its
  agents stop, each once the turn it is in ends, however long that takes, so a turn already under
  way finishes what it was doing. To keep Legion off it for good, also take the `legion` label off.
  Taking the label off alone does not stop a tree at work, but a root that waits on a person then
  leaves the workflow (`phase: done`).
- **To run it again**, set it back to `todo` with the label on, or approve its spec: a person's
  approval of a parked labelled issue's spec is queued by the daemon when the issue has no
  parent or a parent of another project, and the issue moves to `todo` itself; an approval that
  Dispatch carries in your name from
  an earlier one does not queue it. An approval that Legion applies after the issue's status
  changed again (it reached Legion late, or the operator replayed it) does not queue the issue
  either: set it to `todo`. The tree starts over as a new generation, from its architect.
- **To close it without a change**, tell the architect at the design gate that no change is needed;
  it closes the issue with that reason. You can also close the issue yourself from the dashboard.

The daemon sets back a status that an agent session of the tree writes on a running issue, with
one exception. The architect that owns a child can write `done`, `backlog`, `icebox` or `triage`
on that child, and the daemon takes that write as it takes a person's move: the child leaves the
workflow. Its `done` on a child whose pull request merged is set back: such a child closes by its
checks. The root's architect owns every issue of its tree, and a child's architect owns the issues
under its own issue. Every other status that a session of the tree writes is set back: a status
that moves the workflow, `todo`, any status on the root, any status that a phase worker writes, and
an architect's status on an issue that it does not own. A root keeps its own rule. Only a person's
move in the dashboard, the controller's `set_status`, or an operator's `legion issue status` takes
a running tree out, and the controller moves a root whose work is folded into another issue or no
longer needed to `backlog` or `icebox`, because it cannot close a running root `done`. When a
session outside the tree writes a status on a running root, the daemon sets it back and tells the
root's architect who wrote it. A move of your own between the workflow's own statuses —
`in_progress`, `testing`, `needs_review`, `retro`, and `todo` on a root (on a child, `todo` reruns
it) — on a running issue does not stay either: the daemon's status repair writes back the status
of the phase the issue stands in, at each boot and then every `controller_wake_interval_seconds`
(an hour by default). `backlog` or `icebox` is how you stop the work.

## What each status means

| Status | Set by | What it means for a Legion issue |
| --- | --- | --- |
| `triage` | whoever files the issue | New. A person's `legion` label is queued by the daemon: the issue moves to `todo` itself. A label a session set goes to the controller, which decides whether to admit it now or leave it to you, and parks it only when a person asked for that or its work is done, folded into another issue or no longer needed. |
| `icebox` | a person or the controller | Parked for the long term. Legion does not run it. |
| `backlog` | a person, the controller, or the architect that owns a child | Should not run now: a person asked for that, for example while it waits on a decision or a deploy. A root also goes here when its work is done, folded into another issue or no longer needed. The architect that owns a child writes `backlog` on it only when a person asked for that, or as the first step of a restart (`backlog`, then `rerun_child`), and it closes a child whose work is done, folded or no longer needed with `done`. Legion does not run it. |
| `todo` | a person, the controller, or the daemon for a person's handover | Ready. A labelled root is admitted when a slot is free and waits in line until then. A child in `todo` waits in the same line for a slot of its own, unless its first step is an acceptance, which holds no slot. A child shows `todo` only until its first phase: the move into its first step sets the status of that step's phase (`in_progress` on the default steps). |
| `in_progress` | the daemon | Admitted: the architect is writing the spec or waiting for your approval, or the planner, the implementer or a role the deployment defines is working its step. Work sent back by a failed test, a review or the fail of such a role's step returns here. A head that conflicts with its base keeps the status it has: until every step of the task has run, the agent of the task's last step of the type implementation at or before the step the issue stands at, else of its last such step (the implementer, on the default steps), merges the base forward, and then the merger does when it merges, while the issue stays in its phase. |
| `testing` | the daemon | The tester is checking the change: on the default steps, after the implementer opened the pull request and finished. After the merge the issue shows `testing` again while it stands in `verifying`, until its checks pass: its document `close-wait.md` names what its close waits for. |
| `needs_review` | the daemon | A step that reviews the change runs, where the task's plan places it (on the default steps, after the tester passed): Legion's reviewer, or the acceptance, the architect's or, where the step names no key, a fresh agent's of the role `acceptance`, which reads the evidence and accepts the change or sends it back. Your GitHub review counts while Legion's reviewer reviews a pull request; a review step the architect does itself, and one on an issue with no pull request, end by their agent's verdict. |
| `retro` | the daemon | The task's last step passed: on the default steps, the architect accepted. The issue stays here through the retro and, where it has a pull request, the merge beside it. |
| `done` | the daemon when the checks pass or at the end of the retro of an issue with no pull request, a person, or the architect that owns a child whose pull request has not merged | Finished: its last open pull request merged and the checks of the issue passed, with its production check where your project runs one ([Merge](#merge)), or the retro of an issue with no pull request ended, or a person closed it, or, for a child whose pull request has not merged, the architect that owns it closed it because its work is done, folded into another issue or no longer needed. The tree lingers, then closes. |
