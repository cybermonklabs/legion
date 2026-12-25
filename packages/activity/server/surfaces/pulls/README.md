# Pull request receipts

The Pulls refresh reads team-visible GitHub receipts and publishes them with the Activity generation.
The list and detail routes read only SQLite.

## Population

The current credit census comes from `events.issue_pull_requests_public`.
It does not depend on the activity window or the observation cutoff.
A pull request appears once, with the issues in the selection that credit it.
A project or direct root can include credit for an issue that has no issue snapshot.
A descendant needs a saved ancestor link.
Detail requires credit in the same scope.

## Clocks

The activity window selects a unit by its native GitHub time.
The window includes its start and excludes its end.
The observation cutoff selects what the store had received at that instant.
A record with no native time (an unresolved check, a dismissal) uses its receipt time for the window and counts only as unresolved.
A link affects a historical read only after the store received both sides of the link.
The census has no receipt time, so its merged or closed record shows only at the generation's own cutoff.

## Units

| Unit | Identity and native time |
| --- | --- |
| Review submission | GitHub review ID and `submitted_at`. An edit does not add a submission. |
| Review decision | An approval or change request for that review ID. A dismissal is a separate record with no native time. When the dismissal is the latest decision, the current decision is unknown. |
| Workflow attempt | Repository, run ID and attempt number, when the run names the pull request. The run start, else the creation time of attempt 1. |
| Unstarted workflow request | The same attempt while its newest receipt at the cutoff has status `requested`, `queued`, `waiting` or `pending`. It becomes a workflow attempt at the first receipt that shows another status. |
| Workflow job | Job ID in its repository, linked by its run attempt or by the same check ID in a receipt of the pull request. The job start, completion or creation time, in that order. |
| Unresolved | A check with no visible job, or any receipt with no native time. A check stays unresolved until its job is visible at the cutoff. |
| Queue action | A pull request delivery with action `enqueued`, `dequeued`, `auto_merge_enabled` or `auto_merge_disabled`, by its fact key, with its reason. It has no native time: the delivery's `updated_at` is the pull request's last update, not the time of the action. |

A count is `null` when the pull request has no dated record of that unit at the cutoff.
A count is zero when such records exist but none falls in the window.
Failed jobs count the outcomes in `failedOutcomes` (`contract.ts`).
Pull state comes from the newest native update.
The census's merged or closed record wins a tie.

## Holds

`readPullHolds` (`holds.ts`) gives each open credited pull request in the selection the one record that holds it, and lists the pull requests merged since a checkpoint.
It reads the versions visible at the cutoff.

| Hold | Record |
| --- | --- |
| Check | A workflow attempt or job on the pull request's head SHA at the cutoff, with outcome `failure` or `timed_out`. |
| Review | A change request whose reviewer has no later approval and whose review has no dismissal. |
| Queue | The latest queue action is a dequeue for `MERGE_CONFLICT`, `CI_FAILURE`, `CI_TIMEOUT` or `INVALID_MERGE_COMMIT`, or an auto-merge disable for a reason other than `Pull request was closed`. |

When several records hold a pull request, the record with the latest native time holds it.
A record with no native time uses its receipt time.
The latest queue action is the one with the latest `updated_at`, then the latest receipt, because a dequeue has the same `updated_at` as the enqueue before it.
The merge time is the census merge time at the generation's own cutoff.
At an earlier cutoff, or with no census merge time, it is the update time of the first merged GitHub pull state.
Each holds continuation binds its generation, scope, window bounds, cutoff, `since` and list.

## Speed

The refresh prepares, per pull request, a summary and hourly unit counts at the generation cutoff (`schema.ts`).
A list request sums whole hours and counts only the partial hours at the window edges from events.
A cutoff before the generation's adds the versions visible then and removes the versions received later.
So a request costs the selected pull requests and the receipts after its cutoff, not every event in the generation.
At the generation cutoff, the holds reader reads the prepared hold and merge time of each pull request.
At an earlier cutoff, it reads the hold records of the pull requests open then, through indexes on the pull request.

Each continuation binds its generation, scope, window selector, filters and cutoff.
A different generation needs a new first page.
