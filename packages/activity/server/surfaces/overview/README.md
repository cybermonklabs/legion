# Overview

Open `/` to see the stuck work of a selected set of issue trees, one project or all projects, under one row of counts.

## The page

The page lists each open issue and pull request of the selection that no record moved for at least two hours before the read's time, and states that rule and the records that count as movement.
A line says what the item waits on, when that wait started and from which record, its last movement, and who acts next, each with the reason when the records do not show it.
The waits come from records only: a blocker or prerequisite, an open ask, a review, a missing claim, a claim whose session's transcript has no newer step, a failed check, a change request, an approval that is not in GitHub's merge queue, or the merge queue itself.
An ask waits on the person it names, else on the issue's assignee, from the ask's `asked_of` record; a hand-back or a new recipient starts the wait again.
GitHub's merge queue and auto-merge are read, a merge bot's queue is not.
A claim holder whose transcript Activity did not read is named as such, never as a stopped agent, and the line says a newer step may be missing.
The page gives no full count: it says which records it cannot show complete.
The selection's issues come from the issue snapshots, so when the issue-snapshot receipt does not prove which issues belong to the selection (absent, partial, an issue with no snapshot, a missing ancestor link, or parents that loop), the count gives that reason, and a selection with nothing recorded reads as not known, never as 0.
A failed refresh and old data are stated as plain lines above the list.
A set of experiments opens the Experiment page with the same selection, which shows their session count, host records and data age.
`/api/overview/stuck` serves the page.
It takes the scope and window parameters of Timeline, `cursor` for a later page, `observedAt` for the latest receipt time and `generation` to require a read model generation.

## The counts row

One row above the list gives the selection's counts for the selected window: the issues in scope, the issues finished, the pull requests merged, the open pull requests, the merges running in production and the sessions linked to the issues.
Each count says what it counts, and its gap stands beside it: a count whose claim is unknown reads "Not ready" with the claim's reason, and a partial count gives its number with the gap.
Details open from the count, such as the issues finished.
The row reads `/api/overview` and `/api/overview/checkin`, with the check-in's `since` at the window start; the sections below describe those routes.
The stuck list does not wait for them.

## The issue state at the cut

One refresh prepares the Overview's data: the Dispatch issue records, and the issue snapshots and issue lives with their prerequisites.
An issue's state at the cut has two sources.
The first is its latest Dispatch record at or before the cut, received by the observation time.
The second, for an issue with no such record, is its issue life in the store: its status, assignee and prerequisites are the last value of each of the life's histories at or before the cut, never the life's current value, and its title is the life's.
An issue that has Dispatch records takes nothing from its life, so at a cut before its first record it has no state.
A life has no receipt time, so each of its changes counts as received at its event time.
An issue with no state at the cut is unknown.
An issue whose creation record, or whose filing in its life, is after the cut, received by the observation time, is not yet created, and the page leaves it out.
A prerequisite is a link in the issue's record at the cut whose blocker is open in its own record at the cut.
Its date is the first record at or before the cut that holds the link since the issue last held no such link, so a later edit of the issue does not move it.

## The issue rows

The page lists only the rows of issues done in the window, from the issues finished count; `/api/overview/checkin` returns every row.
One row stands for each issue tree that moved since the checkpoint: each issue that reached done after it, and each issue that a pull request merged after it belongs to, which is the issue it was credited to when it merged, when that is known and in scope, else its first credited issue in scope.
A row gives its key and title, its own merged pull requests and the newest merge time, its own open pull requests by reason, the agent time of its tree, and the titles of its merged pull requests, the newest first, folded after the third.
Rows come most merged pull requests first, then most agent time, then newest merge, then key; the answer holds ten, and a later page holds the rest.
A row carries its own numbers only, and the counts keep the totals: an open pull request counts in the row of its first credited issue, so no two rows count the same one, and the rows together are not the Not merged total.
The agent time is the active model and tool time of the tree, between the checkpoint and the cutoff, from the Timeline's prepared rows, which the Overview reads for every row in one query.
A row stands for a tree, so the read names the root's key and every descendant's, as the Timeline's root summary does: the prepared issue ties are direct ties only, and a session tied to a descendant is not tied to its root.
A tree counts each session's measured periods once per host and session, even if the session belongs to several issues in that tree.
The Timeline applies the same counting rule, using prepared totals where an issue shares no session with the other selected issues.
A session that belongs to two of the trees counts once in each of them.
A tree the prepared rows measure nothing for gets no number, because the Timeline reads no total for it either; a zero would say that nothing was worked, which that data does not say, and the row names the figure and that reason in its own words.
When the prepared rows are not this generation's, or start after the checkpoint, the hours are not known for any tree, and the answer states that once.

## Done and Not merged

The page does not show these lists; `/api/overview/checkin` returns them, and the stuck list gives each stuck pull request its own line.
**Done** names the checkpoint, says through when its lists are read, and lists each host whose agent records can hide work.
**Not merged** puts each open pull request of the selection in one group, the largest group first.
A pull request with one record that holds it is in that record's group: a failing check on its current head, a requested change, out of the merge queue (a removal from the merge queue or a stopped automatic merge), or waits for another issue (an open prerequisite of its issue).
Else it is a draft; else, while a source is not ready, its reason is not known; else its newest review decision decides: approved, not merged yet, or no approval recorded. A decision the Pull requests surface cannot name, because the newest review record dismissed one, also leaves the reason not known, and a requested change with no record is no recorded reason.
The groups sum to the open pull requests.
A row shows the record's reason, source, time, age at the cutoff and link, all from that one record.
The Pull requests surface reads the pull request records and their review decisions.
The Overview adds the open prerequisite only when the pull request has no record of its own, and dates it from the first issue snapshot that holds the link.
A merge shows the issues it was credited to when it merged if Dispatch later moved the credit.
When a deployment read finds a build that contains a merge, the row names when the builds were read and how many of the affected programs they cover in that read.

**Done** also lists each host whose agent records are not complete through the cutoff, with the time they were read through and the receipt's detail.
The block says once that the lists leave out work done on those hosts after those times, so an empty list there does not mean that nothing was done.
A host whose records stop after the checkpoint comes first; a host whose records stop before the checkpoint is listed apart.

Each number states the time or the period it covers.

The change list uses native event times.
It lists comments, asks that are no longer open, issue state changes, claims, document creations and approvals, pull request credit changes and deployments.
An ask that is still open, and each comment in its thread, waits in a Dispatch inbox, so the Overview does not repeat them.
The list leaves out acceptance check states, comment deliveries and document versions.
Comments and documents are kept for the read model's retained window.
Issue states, asks, credit and deployments are kept for all recorded time.
The list separates new records from older summaries.
A decision request quoted from a comment is not an open Dispatch ask.

An experiment selection has sessions but no issue or pull request records, so these lists say so instead of showing zero.

## What each figure claims

Each figure takes its claim from the state of its sources at the request.
The check-in data and the work data are the Overview's own data, and one refresh prepares both.
A source that is not current never makes a figure complete.
The counts row shows an unknown count as "Not ready" with its reason, never a number or an empty list; a partial count shows its value with its gap beside it, and a complete count its value alone.
Each list states once the time it is read through.
A later page of a list keeps the claim its response gave: when that claim is not complete and differs from the first page's, its state and reason follow the rows it brought.
A source "still loading" has data complete only from a UTC day, while a first fill loads earlier days; it can also be older at the same time, and the figure then names both gaps.
A figure counts the loading as a gap only when it reads records from before that day.
The open pull requests, the open work and the states at the cut read every earlier record, so any loading day is a gap for them.
The check-in lists read from the earlier of the window start and the checkpoint.

A figure that counts the selection's issues (the issue count, issues done, the open-work counts and the blocked count, the completion series and Should move, does not), or the sessions, pull requests, changes and agent hours linked to them, is complete only when a complete `issue snapshots` receipt proves which issues belong to the selection.
A missing receipt proves nothing.
For an issue-tree selection, the read also checks that the read model's ancestor links agree with each issue's parent; when they do not, it marks the receipt partial with the reason.
The refresh marks the receipt partial itself, with a count and a reason, for issues with no retained snapshot. For an issue tree, the refresh also marks it partial, with a count and a reason, for issues whose parents never reach a top-level issue because the parents that the snapshots read say run into a loop. Each issue below such a loop counts too. A snapshot whose chain repeats an issue records such a loop, and a chain that stops at an issue in the read model can also give one, when it puts that issue's former parent under it and no snapshot read shows the issue's own move. The read adds its own count and reason for issues below an issue whose parent is unknown, because the newest snapshot that names that issue stops before a top-level issue, unless that issue is a root of the tree or every root is below it. A project or all projects picks its issues by project, so neither gap leaves its receipt and its counts incomplete; the agent hours of each row's tree still read the walk over the parents, so they are partial with either reason, as they are when the read model has no record of the walk yet.
Without that proof, such a figure is unknown at 0 and partial above it, as a recorded lower bound; "the receipt is not complete" below means this. A count of a partial claim is what the records read so far hold. Such a count can miss issues, and until a move of an issue is read, the issue still counts under the tree it left. An issue in a loop keeps no ancestor, so no tree counts it. An issue whose own snapshot the read model holds takes its parent from the newest snapshot that says it, its own included; any other issue takes it from the newest snapshot that names it, as its own issue or on its ancestor chain. That parent is the next issue on the chain, or none when the issue is the last on a chain that reaches a top-level issue; a chain of 32 ancestors, or a snapshot with no ancestor list, does not say the parent of its last issue. Activity reads no event of an issue outside the read model, and an event can be written late, so until a snapshot read says an issue's new parent (its own, or a newer one of an issue below it), the issues below it count under the tree it left, also in a count marked complete. The page states each gap once in the line under the figures, except the gap of the agent hours of the rows, which stands above the rows.

| Figure | Unknown when | Partial when |
|---|---|---|
| Issue count | No issue is recorded in the selection and the receipt is not complete | The receipt is not complete and the count has recorded issues, or the Overview's own data is behind or still loading |
| Session count | The read model has no session periods for the data it shows, no sessions were found and the membership records could not be verified, or no linked session is recorded and the receipt is not complete | The agent records of a host of the selection's sessions are not complete through the cutoff, or the receipt is not complete |
| Hosts that can hide work | The read model has no session periods for the data it shows | A host's agent records are not complete through the cutoff: each such host shows its read time and the receipt's detail |
| Merged pull requests | The pull request data is missing, or no merge was found and the Store could not verify the credit census or the receipt is not complete | The credit census may be incomplete, the pull request data is older or still loading, a linked pull request has an unknown state or kept rows from an older read, or the receipt is not complete |
| Merges live | The pull request or deploy data is missing, current production is not known for the selection, or no merge of the selection has a production answer and the Store could not verify the credit census or the receipt is not complete | The pull request data or the deploy data is older or still loading, a merge cannot be placed and the answer covers only this selection's merges, a linked pull request has an unknown state or kept rows from an older read, the credit census may be incomplete, or the receipt is not complete; a live, partly live or waiting count of 0 is then null and reads unknown |
| Issues done | The check-in data is missing, or no issue is done and the receipt is not complete | The check-in data is older or still loading, or the checkpoint is before the start of the kept comments; the Done line then says so too. Also when the receipt is not complete and an issue is done |
| The agent hours of a row's tree | The Timeline prepared no hours of this generation for the period, so no row shows a number | The receipt is not complete, or, for a project or all projects, an issue's parents never reach a top-level issue or the read model has no record of that walk yet, so it cannot prove which issues each row's tree holds; the host list already says once that a lagging host can hide work |
| The read-through line of each block | Every source of the block is missing; the reason also says when the latest refresh failed | A source of the block is not current: the line keeps the time of the current sources and names each other source with its gap. Also when the latest refresh failed |
| Not merged and its holds | The pull request data is missing, or no open pull request was found and the Store could not verify the credit census or the receipt is not complete | The credit census may be incomplete, the pull request or work data is older or still loading, a linked pull request has an unknown state or kept rows from an older read, or the receipt is not complete |
| Changes, decisions in comments and earlier summaries | The check-in data is missing, or none of them is recorded and the receipt is not complete | The check-in data is older or still loading, the checkpoint is before the start of the kept comments, or the receipt is not complete; each of their counts that is 0 is then null instead of 0 |
| Checkpoint | The check-in data is missing: the comment history is not ready, and you can still set a checkpoint | The checkpoint is before the start of the kept comments |
| Open-work counts | The work data is missing, or no open issue is recorded and the receipt is not complete; the blocked count alone is null when no open issue is blocked and the receipt is not complete | The work data is older or still loading, or the receipt is not complete |
| Completion series | The work data is missing, or no issue is done at the latest point and the receipt is not complete | The work data is older or still loading, or the receipt is not complete; it counts the same issues as the header and the open-work counts. The same rule holds for every point: when the receipt is not complete, a point's done or in-scope count of 0 is null, its row in the chart values reads "done count unknown" or "of an unknown number", the chart's tooltip reads "unknown", the chart line breaks there, and the note under the chart counts those points and gives the reason. Under a partial claim each count of a point reads "recorded" in the chart values, the tooltip and the chart's label |
| Forecast | The work data is missing, so no date shows | The work data is older: its time stands beside the forecast |
| Should move, does not | The work data is missing, the checkpoint reaches back before the oldest Dispatch issue event these records hold, or no issue is listed and the receipt is not complete | The work data is older or still loading, an issue of the selection has a record at the cut that carries no priority, or the receipt is not complete |
| Any check-in or open-work figure of an experiment selection | Always: "Experiments have no issue records", never zero | Never |

## Open work

Open work lists the open issues of the selection with their recorded prerequisites at the same cutoff: the blocked issues first, then those in progress (an open status other than triage, icebox, backlog or todo), then the rest, each by key.
The page does not show this list or the forecast; `/api/overview` returns them.
It reads the same issues as the issue count, each in its state at the cut as "The issue state at the cut" above describes.
An issue with no state at the cut is unknown: the issue count, the open-work counts and the completion series count it, but the open-work list does not show it.
An issue whose creation record, or whose filing in its life, is after the cut, received by the observation time, is left out of every figure.
A prerequisite recorded only in an issue life has no Dispatch event, so its `eventId` is `issue-life`.
A prerequisite chain alone does not establish a finish date.
Dispatch closure is not delivery.

A date shows only when a held-out test of the forecast method passes.
The test takes the issues first seen open in the 14 days before the cut, and counts one only when its range ended before the cut.
An issue that finished inside its range counts as covered; one that finished outside it, or is still open, counts as a miss.
The test needs at least 20 finished issues, and at least 70% of the counted issues covered.
Otherwise the forecast says in one line, starting "No date:", why no date shows.
The test reads only Dispatch's own records: an issue life has no receipt time, so it trains and tests nothing.

## Should move, does not

The page does not show this list; `/api/overview` returns it.
The list names the work the selection says is urgent and that nothing is moving.
An issue is on it when, at the cut, the priority Dispatch resolved for it is critical (P0) or high (P1), its status is neither done nor closed, nobody holds a claim on it, no prerequisite of it is unfinished, and it has no record after the checkpoint.
A prerequisite counts as unfinished unless its own record at the cut is done, so one whose state is not known still waits; a finished prerequisite does not keep its issue off the list.
The list reads the claim, never the assignee: Dispatch keeps an assignee on nearly every issue, so the assignee says nothing about whether anyone is moving it.
Critical work comes first, then high, and inside each the issue whose last change is oldest.
The answer states the count, and beside it the wider count of unclaimed critical and high work it selects from, so a reader sees that the list is a selection of it.
Its claim says that its count is of the issues with no change since the checkpoint, so a daily reader and a weekly reader do not read it as the same list.
The checkpoint is the request's `since`, else the start of the window.
When the checkpoint reaches back before the oldest Dispatch issue event these records hold for the selection, the list cannot tell an issue untouched since the checkpoint from one whose records reach no event that far back, so it shows no count: the claim is unknown and names that event.
That boundary is read from the data, the earliest Dispatch event the read holds, never a fixed retention span; an issue life carries no priority and never reaches the list, so it does not move it.
An issue's priority is the one Dispatch resolved for it, which is its own, else that of the nearest issue above it that has one.
Where a shown issue's own priority differs from the resolved one, the answer says so and keeps the resolved one.
An issue known only from its issue life has no priority and no claim, so it is on no part of this list.
The claim states how many issues of the selection have a record at the cut that carries no priority, since the list can miss them.
An issue with no record at the cut has no priority either, and the open-work counts already state it as unknown, so the claim leaves it out.

## Read with an agent

Read `/api/overview` with the same scope and window parameters as Timeline for the first page of open work and the selection's sessions.
Then read `/api/overview/checkin` with the same selection, the response's `receipt.generation` as `generation`, and the resolved `from` and `to`.
On that route, `since` sets an explicit checkpoint.
On both routes, `observedAt` sets the latest eligible receipt time.
Both accept UTC timestamps.
The event cutoff comes from the selected window.
The check-in's `observedAt` is the receipt cutoff of its Dispatch records, which is earlier while those records are behind; `pullsObservedAt` is the cutoff at which the pull requests and their holds were read, and a hold's age runs to it.
Send the request header `Activity-Build-Observation` with value `1` for `/api/overview/checkin` and its Done by issue continuation to include `production.observedAt` with positive placement.
That time identifies the deployment read supplied with the row.
Read each response's `claims` before using a figure or an empty section.
In `/api/overview`, `activity.issues` is null when `claims.issues.state` is `unknown`, and `activity.linkedSessions` is null when `claims.sessions.state` is `unknown`.
A positive count without a complete `issue snapshots` receipt carries a partial claim.
If no open issue is confirmed and the snapshot receipt is not complete, `work.claims.counts` gives the receipt's reason, and `work.counts` and `work.issues.total` are null.
Without a complete receipt, `work.counts.blocked` is null instead of 0, `work.history` is null when `work.claims.series` is unknown, each `total` and `done` of 0 in `work.history.points` is null, the Should move values are null when `work.claims.shouldMove` is unknown, and `counts.finished` in `/api/overview/checkin` is null when `claims.finished` is unknown.
In `/api/overview/checkin` without a complete receipt, each of `counts.changes`, `counts.comments`, `counts.stateChanges`, `counts.deployed`, `counts.summaries` and `counts.decisions` is null instead of 0, and `claims.records` is unknown when no change, decision or summary is recorded.
The list still shows recorded issues whose status is unknown.
The full source receipt stays in `receipt.coverage` under `issue snapshots`.
Read later pages from `/api/overview/checkin/page` and `/api/overview/work/page` with a section's `next` cursor and the same selection and cutoff.
Read later pages of "Should move, does not" from `/api/overview/work/should-move/page` with `shouldMove.next` and the same `since`; on `/api/overview/work`, `since` sets the checkpoint that list reads staleness from.
Continue a Not merged group with `section=notMerged` and its `reason`, and Done by issue with `section=doneByIssue`; a later page of either holds the rest of that list.
A cursor carries the rank and key of the last row shown, and its list, selection, checkpoint and cutoffs.
A cursor from another generation answers 409 `stale_generation`; one from another selection, list or group answers 400 `invalid_cursor`.
The OpenAPI document at `/api/openapi.json` describes these routes.
