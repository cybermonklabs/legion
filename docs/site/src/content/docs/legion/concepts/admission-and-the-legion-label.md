---
title: Admission and the legion label
description: Admission and the legion label.
sidebar:
  order: 7
---
<span id="admission-and-the-legion-label"></span>

Legion works only the issues handed to it with the Dispatch label **`legion`** (in any case), so it
can share a Dispatch project with people and other agents. A root issue is admitted when it carries
the label, is in `todo`, and a slot is free. A slot is one issue the daemon has started, a root or a
child, so a tree of four started issues holds four of them. The number of slots is `admission_cap`
in the daemon's configuration, four by default; an issue that finds no free slot waits in line, and
a labelled `todo` root takes its place in that line by its Dispatch priority and then in the
project board's order.

A P0 issue, one Dispatch resolves to P0 (its own priority, else the priority of the nearest issue
above it on its Dispatch parent chain that has one), needs no free slot: it starts at the next
admission pass outside the cap, and the cap counts only the issues holding a slot that are not P0.
Every other hold on a start still holds it. `admission_p0_bound` can limit how many P0 issues hold a
slot at once to a whole number from 1 to 2147483647; it has no value unless the configuration gives
one, and a person can set or clear it while the daemon runs with `legion project set-p0-bound` and
`clear-p0-bound`. At the bound, a P0 issue waits first in the line.

An issue takes a slot when the daemon starts it — a root at its admission, which starts its
architect, a child at the start of its first phase. An issue holds one of the cap's slots while it
stands in a phase that keeps one, from the moment the daemon starts it until it is done or Dispatch
takes it out of the workflow, except while it waits on another issue there.
`accepting`, `retro` and `merging` hold none (in the default steps, the phases after the review),
and a step after `accepting` whose phase keeps a slot waits for one again.
So an issue holds its slot through the other waits in a phase that keeps one: on a person, and on a
review. In `accepting`, `retro` and `merging` no phase worker writes the change, so the acceptance,
the retro and the merge run on no slot at all, and an issue there that waits on another issue has
no slot to give back.

A wait on another issue in a phase that keeps a slot is the exception: a started issue that Dispatch shows
blocked by an issue that is not `done`, or whose own first phase waits on an open child under
it, holds no admission slot.
The daemon takes its slot back and stands it in the
waiting line within its priority, among the issues whose work came back, oldest first.
Once the daemon has seen the wait end, the issue takes a free slot by itself, after every issue
of a higher priority and ahead of every issue of its own priority that has not started; under a
full cap it waits for a free slot.
The daemon sees a blocker in the same project close as a live event.
It sees a blocker in another project close only at its periodic turn's re-read:
the first turn comes about a minute after the daemon starts,
then one every `controller_wake_interval_seconds`, an hour by default.
Three started issues keep their slot although a wait
names them: a root in `awaiting_person`; a root at `admitted` whose design gate has never
opened, whose architect is writing the design; and a root that arrived from another tree
carrying the row it held there, which the line starts whatever its links say.
Such a wait is a wait by design, in any project, when nothing in the issue's own tree moves it:
a `blocked_by` link to an issue that is not `done`, in another project or in this one, run by a
Legion tree or by none, or an open child the daemon has released into the tree and runs.
A wait on an open child the architect filed and has not released is not one, because releasing
that child is the tree's own work.
A parent whose phases started and that an open child holds is different: its phase stops, and it
waits in `awaiting_children` with no slot and in no line until no child under it is open, as
"[The children do the work first](/legion/legion/concepts/trees-and-the-architect/#trees-and-the-architect)" above says.

An issue holding a slot starts its next phase whatever the cap says, and a start into `accepting`,
`retro` or `merging`, which hold none, runs at once. An issue that holds none and is owed a start
into a phase that keeps one, a child an architect has just released or a step after `accepting`
among them, waits in line while the project stands at the cap.
A slot stops
nothing either way: every worker of a waiting issue stays live in the issue's pod and answers
questions until the issue closes, and giving a slot back for a wait stops nothing either — no
claim is suspended, no session ends, no phase moves, and no Dispatch status is written.
The worker at work goes on, but every start of a phase worker of the issue into a phase that keeps
a slot, its next phase's or a restart of its current one, waits until the issue holds a slot again;
a start of `retro` or `merging` takes no slot and runs at once.
`legion state` names such an issue under `admission.waiting` and under `admission.blocked` and
never under `admission.active`, which is how you tell it from an issue a person parked, which is
in none of the three.

The line is ordered by Dispatch priority first, and `legion state` prints it in the order the
daemon promotes it: P0, then P1, P2 and P3, and then issues with no priority.
An issue waits at the priority Dispatch resolves for it (its own, or the nearest ancestor's on its
Dispatch parent chain that has one), and after P3 when Dispatch resolves none.
With an older Dispatch release that sends no `resolved_priority`, an issue waits at its own
priority, else at its tree root's, for the order of the line alone, and that fallback never makes
an issue P0.
Within one priority, the line has two parts.
First stand the issues whose work came back, oldest first by the moment it came back.
Next stand the issues that have not started, ordered by the Dispatch rank of each issue's tree
root and then its own.
An issue whose work came back goes ahead of every issue of its priority that has not started, and
never ahead of an issue of a higher priority.
A re-rank on the board moves an issue inside its priority's second part, and never ahead of an
issue of its priority whose work came back.
A priority change in Dispatch moves the issue to its new priority at the next admission pass.
A P0 start needs no free regular slot.
Priority takes no slot back from work that runs.
An issue that still waits on another issue stands at its priority and is passed over while that
wait lasts.
An issue that already holds its slot stands at its priority and resumes whatever the cap says.
The members of a re-admitted tree stay out of the line until their root's promotion, whatever
their own priority.
Every issue the workflow records carries `priority` in `legion state --json`, its own Dispatch
priority (0 for P0 to 3 for P3, or null for none).
It also carries `resolvedPriority` (the priority Dispatch resolves for it, 0 to 3 or null, absent
when Dispatch sent none) and `priorityFrom` (the issue key it inherits from, absent when the
priority is its own or none).
Each waiting issue carries `waitingLine` there: its `place` and the line's `length`, its
`priority` (the priority that placed it, 0 for P0 to 3 for P3, or null for an issue that waits
after P3), its `part` (`returned` or `starting`) and `kind`, its `partPlace` and `partLength`
within its priority and part, `holdsSlot` where it already holds its admission slot and so resumes
whatever the cap says, the key that placed it within its part (`since` when work came back, or
`rootRank`, `ownRank` and `rootKey` for an issue that has not started), and `reason`, the daemon's
own sentence for that place.
Every issue that is not working now carries
`why` beside that: a `state`, one of `claim_stopped` (a claim nothing will wake), `waiting`,
`blocked` and `unlisted` (the record holds it in the workflow and no list places it), with a
`reason` sentence. An issue holding an admission slot carries no `why` unless it
also stands in `admission.waiting` or `admission.blocked`, or a stranded claim names it: an
answered root reads `waiting`, and an issue at work whose worker runs, one `held` and a root whose ask a person has
not answered yet, which `waitingOn` answers for, read nothing. Neither does an issue the record
does not hold in the workflow. So the daemon says why an issue stands where it does, and nobody has to
work it out from the order.

An issue gets the label in one of three ways:

- **A person hands it over**, from the issue header in the Dispatch dashboard.
- **A person asks the controller to**, in a message, a Slack request, or the answer to one of its
  asks, and the controller sets the label for them.
- **A Legion agent reports a clear defect**, one whose fix needs no choice of
  yours, and the controller files it with the label.

A free slot stays free until an issue gets the label one of these ways: the controller never takes
one on its own.

A child issue needs no label: it runs under its tree once the root is admitted. Taking the label
off a waiting root takes it out of line; taking it off a running tree does not stop the tree.

A root whose architect asked you a question and now waits only on your answer keeps its slot while
it waits: once nothing else of its tree runs and the architect has taken the task it was last
given, the root moves to `awaiting_person`, holding the row it took at its admission, so the
project admits its next root only as a slot frees elsewhere. Its architect keeps its pod, reading
your comments and replies as they arrive.
Its tree stays live for its children, and `waitingOn` in `legion state` names the question and when the
wait began. Your act on any ask of the root answers it, whichever ask the wait names: your answer,
resolution, or reply that hands an open ask back to the agent; so does your approval or changes
request of the root's spec, and so does the spec's design gate standing open. The wait also ends
when nothing is asked of you any more: Dispatch retracts the question because its decision block
left the spec, a session closes it, or a session hands it back to the agent's turn. The answered
root goes into the waiting line within its priority, among the issues whose work came back, oldest
first, and so behind every issue of a higher priority and every issue of its own priority whose
work came back before it, a root's own first phase
included, and its promotion there gives the same architect session a task naming what answered it
and what is still with you. That promotion takes no further slot, since the root has held one all
along, so it resumes however full the cap is, whether or not its design gate has opened. Until the
pass that reads your answer resumes it, the root stands in the admission line as well, where
`waitingLine` on the issue gives its place and its length, its `priority`, its `kind` `answered`,
its `holdsSlot` true, and a `reason` that says a person answered it, when its work came back, the
priority it waits at and that it holds its slot already. The daemon sends
its architect nothing about that wait and resumes the root by itself on that pass,
so neither the place nor the wait is anything for you to act on. An
agent's answer or resolution of another ask answers nothing, and an act of yours from before the
wait began is one the architect already read. Taking the label off, or a person or an outside session
claiming the root on Dispatch, takes it out of the workflow instead: Legion never resumes work
another owner took. A root whose architect requested approval of its spec and registered that version waits the same way, on the design gate, until the person reviews the spec or a newer version hands the request back to the architect. A root's
wait on you is no reason for the controller to label or admit anything: a root you
handed to Legion takes its place through the waiting line.

A parked root waits on nobody. When you approve its spec, the daemon sets it to `todo` itself,
whoever parked it, when the root keeps its `legion` label and has no parent. An approval on a root
that has a parent, and one that Dispatch carries in your name from an earlier one, do not queue it.
Such an approval, a request for changes, and an answer or a reply on one of its asks go to the
controller, which reads the decision. If the controller parked the root for a hold of its own, which
it marks with a comment that begins `Parked by Legion while it waits on:`, and the decision gives
the work a next step, the controller sets the root back to `todo`, and the architect starts by
reading that decision. The controller's walk also sets such a root back to `todo`, with a comment
that cites the mark, once the hold's cause is gone or the event it waits on has happened. Every
other park, a root you parked yourself, one another agent's session parked, or one an operator
parked with `legion issue status`, stays parked until a person sets the root to `todo`, approves its
spec as above, or asks the controller to start it. The controller says so in a comment, and the
architect then starts with the decision. When the approval no longer stands for the spec's current
version, the architect asks for approval of the current one. A question alone leaves the root parked:
the controller answers it on its ask from the issue's record, or says that setting the root to
`todo` brings the architect back to answer. A reply an agent session writes on such an ask is no
decision: it stays on the ask for the person who asked, and nothing wakes.

A held root is not a parked one. Its work stopped because a worker's budget ran out
([Supervision](/legion/legion/concepts/supervision/#supervision)), and it is still in the workflow. Setting it to `todo` releases the
hold: the issue returns to the phase it was held from and that phase's worker starts again, with
no new run of the tree. A root you parked, by contrast, starts a new run when you set it to
`todo`.

