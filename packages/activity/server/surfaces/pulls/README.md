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
A receipt at exactly the cutoff is in.
A record with no native time (an unresolved check, a dismissal) uses its receipt time for the window and counts only as unresolved.
A link affects a historical read only after the store received both sides of the link.
A run's pull request link counts from the attempt's start, because the store keeps only the run's newest row.
A head link (see Units) counts from the later of the attempt's start and the receipt of the head record that makes it.
The census has no receipt time, so its merged or closed record shows only at the generation's own cutoff.

## Units

| Unit | Identity and native time |
| --- | --- |
| Review submission | GitHub review ID and `submitted_at`. An edit does not add a submission. |
| Review decision | An approval or change request for that review ID. A dismissal is a separate record with no native time. When the newest decision record is a dismissal, the decision is `unknown`. With no decision record, it is `null`. |
| Workflow attempt | Repository, run ID and attempt number, from the one row the store keeps for the attempt, for each pull request its run link names (below). The run start, else the creation time of attempt 1. |
| Unstarted workflow request | The same attempt while its kept row has a status in `unstartedStatuses` (`contract.ts`). |
| Workflow job | Job ID in its repository, from the one row the store keeps for the job, linked by its run attempt, or by the same check ID in a receipt of the pull request from that receipt on. The job start, completion or creation time, in that order. |
| Unknown attempt or job | From the attempt's or job's start until the receipt of its kept row, the detail lists it as `attempt_unknown` or `job_unknown`, with no outcome. Its `receivedAt` is that start, not a receipt. |
| Unresolved | A check with no visible job, or any receipt with no native time. A check stays unresolved until its job is known at the cutoff, with its state or as unknown. |
| Queue action | A pull request delivery with action `enqueued`, `dequeued`, `auto_merge_enabled` or `auto_merge_disabled`, by its fact key, with its reason. It has no native time: the delivery's `updated_at` is the pull request's last update, not the time of the action. |

The store keeps only the newest row of each workflow attempt and job, so before that row's receipt the state of an attempt or job is unknown.
That time starts at the creation of attempt 1, the run start of a later attempt, or the creation, else the start, of a job.
An attempt's run link names the pull requests its kept row lists.
When the row lists none and the attempt's event is `pull_request`, the link names the one pull request of the repository whose opened, synchronize or reopened delivery recorded the attempt's commit as its head at or before the run's creation, by GitHub's update time (`runs` in `source.ts`).
Tested on the attempts whose kept row lists one pull request, over the 192 hours to 2026-12-25 09:00Z, this head rule names the listed pull request for 134,759 of the 134,777 it links (99.99 %).
In the other 18, GitHub created the run for the pull request the rule names, which closed before a successor opened on the same branch.
With two or more such pull requests, or none, the attempt and its jobs count for no pull request, so a count can be lower than the real number.
Over the same 192 hours, 7,434 of the store's 143,135 `pull_request` attempts kept a row that lists no pull request.
The head rule links 7,337 of them, and 97 stay unlinked: 34 with two or more pull requests at the commit, 63 with none.
An attempt of another event whose kept row lists none counts for none, as 2,071 of 68,885 `pull_request_target` attempts did.

## Counts

A count is known once the pull request has a record that makes it known at the cutoff:

| Count | Known once the pull request has |
| --- | --- |
| Reviews | a dated review submission |
| Decisions and change requests | a dated review submission or decision |
| Attempts and requests | a dated attempt, request or unknown attempt |
| Jobs and failed jobs | a dated job or unknown job |
| Unresolved | any record |

Before that, the count is `null`.
A known count is zero when none of its records falls in the window.
So Decisions can read zero for a pull request that has reviews but no decision, and Requests can read zero for a pull request that has attempts but no unstarted request.
When an unknown attempt is in the window, Attempts and Requests are `null`.
When an unknown job is in the window, Jobs and Failed jobs are `null`.
At the generation's own cutoff no unknown version is visible.
Failed jobs count the outcomes in `failedOutcomes` (`contract.ts`).
Pull state comes from the newest native update.
The census's merged or closed record wins a tie.

## Coverage

Each list, detail and holds read adds one coverage row per source, named in `pullsCoverageSources` (`contract.ts`).
The credit row is complete through the census read.
Each other source's `through` is its newest receipt at or before the cutoff among the selection's records.
The rule is the same at every cutoff.
A source with no record in the selection at the cutoff is `unknown`.
The attempts and jobs rows say that the store keeps only the newest status of each attempt and job, and that some attempts count for no pull request.
These rows stay `partial`.

## Holds

`readPullHolds` (`holds.ts`) gives each open credited pull request in the selection the one record that holds it, and lists the pull requests merged since a checkpoint.
It reads the state and the records visible at the cutoff.

| Hold | Record |
| --- | --- |
| Check | A workflow attempt or job on the pull request's head SHA at the cutoff, with outcome `failure` or `timed_out`. |
| Review | A change request whose reviewer has no later approval and whose review has no dismissal. |
| Queue | The latest queue action is a dequeue for `MERGE_CONFLICT`, `CI_FAILURE`, `CI_TIMEOUT` or `INVALID_MERGE_COMMIT`, or an auto-merge disable for a reason other than `Pull request was closed`. |

An unknown attempt or job has no outcome, so it never holds a pull request.
When several records hold a pull request, the record with the latest native time holds it.
A record with no native time uses its receipt time.
The latest queue action is the one with the latest `updated_at`, then the latest receipt, because a dequeue has the same `updated_at` as the enqueue before it.
The merge time is the census merge time at the generation's own cutoff.
At an earlier cutoff, or with no census merge time, it is the update time of the first merged GitHub pull state.
Each holds continuation binds its generation, scope, window bounds, cutoff, `since` and list.

## Refresh

Each refresh first reads again the loaded pull requests changed since the Pulls step's own last kept preparation.
A changed pull request has a receipt written or received after that preparation's observation, less 15 minutes for insert buffering and replication.
A pull request is also changed when its census record changed, when a changed workflow attempt names it or named it, when its recorded head is the commit of a changed `pull_request` attempt or of a changed head delivery, or when the window start passed its earliest receipt.
It reads them within the 60-second budget, newest receipt first: one that does not fit is removed from the tables and loads in a later refresh, so the page never shows it out of date.
A pull request's newest receipt at the cutoff comes from its GitHub deliveries, the attempts linked to it and their jobs.
Until every credited pull request is loaded, the refresh then reads the others, newest receipt first, as many as its prediction of the reads and the write leaves room for in the budget, less 10 seconds.
It returns a write complete from the start of the UTC day after the newest receipt of a pull request it has not loaded.
A pull request whose newest receipt is before that day has no unit with a native time on or after it, so the counts are complete from that day.
A pull request not loaded yet, a new credit included, is listed with every unit unknown.
Once all are loaded, each refresh re-reads, within the budget, the pull requests loaded longest ago whose newest receipt is on the latest day among them, so a receipt the store showed too late for its refresh is repaired.
There is no periodic full refresh.
A store query reads at most 2,000 pull requests.
The write recomputes the prepared values and cells of every pull request it read in one pass (`preparePulls`).

Each refresh reads the newest row of each workflow attempt and job among the rows received by the cutoff.
So two refreshes at one cut read the same rows, before and after the store merges them.
A refresh reads the checks deliveries that can list a changed job from that job's creation less 60 minutes.
GitHub lists a check run only after it creates the job, and the 60 minutes cover the clocks of GitHub and of the delivery's issuer.
Each receipt query first selects the raw repository names whose lowercase form it needs.
So the primary key, which starts with the raw name, still applies, and a name stored in mixed case still matches.
The read of recorded heads filters by the lowercase name instead: a first select of names reads the deliveries a second time, which doubled the memory of the attempts query (594-729 MB against 268-356 MB per partition of four).
The workflow tables store the repository in lowercase.
A failed store read names its query; the writer's log prints that error with the store's text, and the surface's reason says why in plain words.
A failed Pulls refresh keeps the last good Pulls tables, and the next refresh goes on from them.
The list and detail then show those tables, scoped by the current issue tree, and say from when the data is and why.
While a fill is not complete, they say from which day the data is complete.

One limit remains.
A job can be linked to a pull request only through a check, with a start later than every receipt of that pull request.
Such a job can make that pull request's day one day too early.

## Storage and speed

`schema.ts` keeps one row per kept receipt in `pulls_event`, clustered by pull request and event time, with no copy of its columns in another index.
An unknown version is not a row of its own: `unknown_from` on the row of its receipt marks it.
The read path builds each link from the row (`unitUrl` in `units.ts`), so no row stores a URL.
At the generation cutoff the refresh prepares each pull request's state, decision, newest receipts and first record of each kind (`pulls_pull`).
It also packs the pull request's cells into `pulls_pull.cells`.
A cell holds, per 10 minutes of event time and 10 minutes of visibility time, the change of each count, the newest receipt of each source, the first and last visibility time, and the first and last event time.
A cell whose forms all became visible or stopped by the cutoff counts whole, and one whose forms all did so after it does not count.
In 10 minutes that the window cuts, a cell whose event times all fall inside the window counts, and one whose event times all fall outside it does not.
A list sums the cells in the window and reads rows one by one only in the 10 minutes that hold a cell across the window's edge or the cutoff.
A pull request with no record received or superseded after the cutoff has its prepared values at that cutoff.
For the others, only those with a state or review receipt at or before the cutoff read their state and decision records.
The list reads them for the rows of its page, and for every row only when it filters by state or text or sorts by update.
Each read worker keeps the prepared rows of the last generation it read, because a generation's rows never change.
The detail reads one pull request's rows in key order, dated rows first, and stops after one page.
The list sorts by its key with nulls last in both orders, then by repository and number.

Each continuation binds its generation, scope, window selector, filters and cutoff.
A different generation needs a new first page.

## Browser check

Run `bun web/src/surfaces/pulls/pulls-browser.ts [screenshot directory]` from `packages/activity` to check the Pulls page at 1280x800 and 390x844 in Chromium through `agent-browser`.
It serves the real Pulls routes over the read model that the recorded refresh responses publish (`sql-fixture.ts`), and the page from Vite.
For browser development, `bun web/src/surfaces/pulls/pulls-fixture.ts` serves the same routes and prints the URL.
Run Vite beside it with `ACTIVITY_PORT=<that port>`.
