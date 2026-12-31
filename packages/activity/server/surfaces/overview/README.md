# Overview

Open `/` to see the stuck work of a selected set of issue trees, one project or all projects.

## The page

The page lists each open issue and pull request of the selection that no record moved for at least two hours before the read's time, and states that rule and the records that count as movement.
A line says what the item waits on, when that wait started and from which record, its last movement, and who acts next, each with the reason when the records do not show it.
The waits come from records only: a blocker or prerequisite, an open ask, a review, a missing claim, a claim whose session's transcript has no newer step, a failed check, a change request, an approval that is not in GitHub's merge queue, or the merge queue itself.
An ask waits on the person it names, else on the issue's assignee, from the ask's `asked_of` record; a hand-back or a new recipient starts the wait again.
GitHub's merge queue and auto-merge are read, a merge bot's queue is not.
A claim holder whose transcript Activity did not read is named as such, never as a stopped agent, and the line says a newer step may be missing.
The page gives no full count: it says which records it cannot show complete.
A failed refresh and old data are stated as plain lines above the list.
For a set of experiments the page lists nothing and says why: issue and pull records do not establish which work belongs to an experiment.
`/api/overview/stuck` serves the page.
It takes the scope and window parameters of Timeline, `cursor` for a later page, `observedAt` for the latest receipt time and `generation` to require a read model generation.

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
