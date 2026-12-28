---
title: Using Legion
description: Hand an issue to Legion, answer its questions and approve its spec, review and merge its pull request, and read what each Dispatch status means.
sidebar:
  order: 3
---

This page is for the person whose issue Legion works: you write the issue, answer the architect's
questions, approve the spec, and review the pull request. Everything happens in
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
so a parent's own pull request is built and merged after its children's. A child filed under an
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
and why. The pull request appears under the issue's external links, and its body carries the line
`Dispatch: <KEY>` pointing back to the issue.

## Review the pull request

You can read the pull request at any time. Legion's implementer writes its description from a fixed
template when it opens the pull request and again at its handoff, not after each result, and the
later phases fill in their own lines:

- **Outcome** and **Why**: what changes for a user, and the issue it answers.
- **Proven by**: the run that shows the change works.
- **Checks**: one line that names `dispatch results --issue <KEY>` and the pull request's full head
  commit, in place of a line per check. That command prints each check of the issue's Verification
  document with its results: the check, when it runs, the verdict, the commit it ran at and the
  role that ran it.
- **Look at first** and **Not proven / risk**: written by Legion's reviewer, or by its implementer
  on a task whose plan has no reviewer step, naming where a wrong decision would hurt and, where
  one stands, a risk.
- Each check that runs after the merge, in that same read, recorded by the role your project's
  `production_check` names — the tester, unless the setting is `off`, where no production check
  opens — once your deploy carries the change. The read shows it with no result until then. On the
  production check's last look, a requirement still unobserved is `pending`, which closes the
  production check as not run, and one observed as not met is a `fail`.
  Legion keeps a separate production check for each eligible merge of the issue, including a linked pull request's merge.
- Any line your repository's own instructions derive from the paths the change touches, such as a
  checklist named for each kind of path: after the task's last step, the retro recomputes it for
  the whole change, the way those instructions say.

Legion's reviewer posts its review as the review App and separately reports its task verdict in Dispatch.
Use GitHub to give any review the repository requires from you.
The task's independent evidence records the exact revisions checked and which work the reviewer attested.

## Merge

The merger acts on the pull request its task names when the required checks and evidence stand.
It submits the exact head it read, using the repository's merge method or queue.
The retro can run alongside the merger.

The repository's branch protection and code-owner rules decide when it lands: a review
only you can give is waited for. Legion turns auto-merge on nowhere, approves no pull request on
your behalf and changes nobody's right to merge.

Dispatch records each planned merge's delivery.
The issue closes after its required work is delivered, each applicable check passes, Dispatch shows each issue beneath it `done` at every depth (a child or grandchild in `icebox`, `triage` or `backlog` still holds the close, and a cancel is `done` with a reason), and no defect or request remains open.
A production check, when configured, applies to each actual merge.
Dispatch records a check failure after delivery as a defect for the next change of the same issue.
A change with no own pull request and only an external record corrected can use [independent recorded results](/legion/legion/concepts/#a-next-change-without-a-pull-request).
Only a new version of the Verification document that you approve removes or rewords a check.
Where the plan names architect acceptance, that task judges its assigned revisions against the goal, requirements and checks.
After the merge the role your project's `production_check` names — the tester, unless the setting is `off` — checks the change in production and records what it saw as results of the issue's checks that run after the merge; `dispatch results --issue <KEY>`, which the pull request's `Checks` line names, shows them.
Each look that finds the deploy missing says when it wants to look again.
The named time, the check's bound and the retry of an unreported look start looks.
The checking session stays reachable between looks, including after the issue closes or its tree starts lingering.
Role-topic messages, direct Envoy messages and human comments or answers routed by Dispatch reach that session.
Its pod stays while it waits.
Such a message changes no look, next-look time, bound or verdict.
On its last look a requirement still unobserved is `pending`, which closes the check as not run and leaves the issue open; after that, each result recorded for a check without a pass brings it back once more.
After the close the tree lingers for three days (`linger_hours`, 72 by default) in case the work
resumes: its sessions are kept, and under Kubernetes its pods and their disks go at the close, and
a re-admission makes them afresh.
An issue whose retro after the close is open keeps its pod past the close, until the retro ends.
An open production check keeps its checker's session live and the issue's pod with it.
When its last check closes, the issue's ordinary close removes any remaining pod.

## Stop, park or rerun

- **To stop Legion working an issue**, move it to `backlog` (or `icebox`) from the Dispatch
  dashboard. A person's move takes the tree out at once and the slots its issues held go to the next issues in line; its
  agents stop, each once the turn it is in ends, however long that takes, so a turn already under
  way finishes what it was doing. To keep Legion off it for good, also take the `legion` label off.
  Taking the label off, as a person or the controller, stops a tree at work in the same way; a root
  that still waits in line only leaves the line.
  The stop reaches every issue beneath the stopped one that Dispatch shows open, at every depth and
  in every project, a child that runs as a tree of its own included; an issue Dispatch shows `done`
  is passed over. Each issue it reaches stays stopped and holds no slot until its own move to
  `todo`: yours, the controller's on a stopped child that is not a tree root, or the daemon's `todo`
  when you approve a stopped root's current primary spec. A stop that arrives late, or again, does
  not stop an issue that its own `todo` already resumed.
- **To run it again**, set it back to `todo` with the label on, or approve its spec: a person's
  approval of a parked labelled issue's spec is queued by the daemon when the issue has no
  parent or a parent of another project, and the issue moves to `todo` itself; an approval that
  Dispatch carries in your name from
  an earlier one does not queue it. An approval that Legion applies after the issue's status
  changed again (it reached Legion late, or the operator replayed it) does not queue the issue
  either: set it to `todo`. The tree starts over as a new generation, from its architect, whether
  or not its work merged; Legion reads no merge from GitHub to decide it. The `todo` resumes that
  issue only: each issue the stop reached beneath it waits for its own `todo`.
- **To close it without a change**, tell the architect at the design gate that no change is needed;
  it closes the issue with that reason. You can also close the issue yourself from the dashboard.

Dispatch commits the issue status. On admission the daemon requests `in_progress`. When the
issue's work is done, or its architect calls `close_root`, the daemon asks Dispatch for verified
close. Dispatch checks delivery, results, defects and asks, and refuses `CLOSE_CHILD_OPEN` while
any issue beneath it, at every depth, is not `done`. If Dispatch refuses the close, the architect
gets the reason.

An authorized status change stands, including while the issue is in `verifying`. Moving a running
issue to `done`, `backlog`, `icebox` or `triage` stops its workflow. The controller can pause
verification with `backlog` or `icebox` without discarding the agreed checks. Move the issue to
`todo`, or to another status in the workflow, to resume the same verification with that Dispatch
status.

## What each status means

| Status | Set by | What it means for a Legion issue |
| --- | --- | --- |
| `triage` | whoever files the issue | New. A person's `legion` label is queued by the daemon: the issue moves to `todo` itself. A label a session set goes to the controller, which decides whether to admit it now or leave it to you, and parks it only when a person asked for that or its work is done, folded into another issue or no longer needed. |
| `icebox` | a person or the controller | Parked for the long term. Legion does not run it. |
| `backlog` | a person, the controller, or the architect that owns a child | Should not run now: a person asked for that, for example while it waits on a decision or a deploy. A root also goes here when its work is done, folded into another issue or no longer needed. The architect that owns a child writes `backlog` on it only when a person asked for that, or as the first step of a restart (`backlog`, then `rerun_child`), and it closes a child whose work is done, folded or no longer needed with `done`. Legion does not run it. |
| `todo` | a person, the controller, or the daemon for a person's handover | Ready. A labelled root is admitted when a slot is free and waits in line until then. A child in `todo` waits in the same line for a slot of its own, and shows `todo` only until its first phase: the move into its first step sets it to `in_progress`. |
| `in_progress` | Legion on admission, or an authorized status writer | The architect or one or more of the issue's tasks can be working. |
| `testing` | an authorized status writer | Testing or verification. Read the task records for current work. |
| `needs_review` | an authorized status writer | Review or acceptance. Read the task records for current work. |
| `retro` | an authorized status writer | Merge or retro. The retro can continue after close. |
| `done` | Dispatch or an authorized closer | Read the closure record for the outcome. Verified close records current delivery and passing checks. Manual close and cancellation create neither. |
