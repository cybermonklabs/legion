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
A record with no native time (an unresolved check, a dismissal, a queue action) uses its receipt time for the window.
An unresolved check and a dismissal count only as unresolved.
A link affects a historical read only after the store received both sides of the link.
A run's pull request link counts from the attempt's start, because the store keeps only the run's newest row.
A head link (see Units) counts from the later of the attempt's start and the receipt of the head record that makes it.
The census has no receipt time, so its merged or closed record shows only at the generation's own cutoff.

## Units

| Unit | Identity and native time |
| --- | --- |
| Review submission | GitHub review ID and `submitted_at`. An edit does not add a submission. |
| Review decision | An approval or change request for that review ID. A dismissal is a separate record with no native time, and it cancels only the review it names. The decision is the newest approval or change request, by native time then receipt, of a review that no visible dismissal names. With no such decision and a visible dismissal it is `unknown`, and with no decision record at all it is `null`. |
| Workflow attempt | Repository, run ID and attempt number, from the one row the store keeps for the attempt, for each pull request its run link names (below). The run start, else the creation time of attempt 1. |
| Unstarted workflow request | The same attempt while its kept row has a status in `unstartedStatuses` (`contract.ts`). |
| Workflow job | Job ID in its repository, from the one row the store keeps for the job, linked by its run attempt, or by the same check ID in a receipt of the pull request from that receipt on. The job start, completion or creation time, in that order. |
| Unknown attempt or job | From the attempt's or job's start until the receipt of its kept row, its state is unknown: the detail lists it as `attempt_unknown` or `job_unknown`, with no outcome. Its event time is its start. When its native time is another time at or before the cutoff, that time is also its event time, because the row the store held at the cutoff can carry it. The detail lists it once, at its start when that is in the window, else at its native time. Its `receivedAt` is the receipt of the kept row, which can be later than the cutoff. For coverage, its start stands for its receipt, so a source's `through` is never later than the cutoff. |
| Unresolved | A check with no visible job, or any receipt with no native time. A check stays unresolved until its job is known at the cutoff, with its state or as unknown. |
| Queue action | A pull request delivery with action `enqueued`, `dequeued`, `auto_merge_enabled` or `auto_merge_disabled`, by its fact key, with its reason. It has no native time: the delivery's `updated_at` is the pull request's last update, not the time of the action. The detail lists it as kind `queue`, with the action as its outcome, the reason as its label and the pull request's page as its link, among the records with no native time. The counts do not include it. |

The detail has two views.
The `all` view lists every record in the window that is visible at the cutoff.
The `findings` view lists only the change requests, the workflow attempts and jobs with an outcome in `failedOutcomes`, and every queue action of a kind that a queue hold counts (see Holds), not only the latest.
An unknown version has no outcome, so it is never a finding.
Each event of either view has `finding`, true for exactly the records the `findings` view lists, by the same rules (`findingAt` in `counts.ts` and `failedQueueAction` in `schema.ts`).
Both views list dated records newest first, then the records with no native time, newest receipt first.
The view is part of the continuation.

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
A row's `record` says why every count can be `null`: `not_loaded` while the refresh has not loaded the pull request, `none` when it is loaded and the store has no GitHub receipt of it at the cutoff (no pull state receipt and no other record), else `loaded`.
A known count is zero when none of its records falls in the window.
So Decisions can read zero for a pull request that has reviews but no decision, and Requests can read zero for a pull request that has attempts but no unstarted request.
When an unknown attempt is in the window by one of its event times, Attempts and Requests are `null`.
When an unknown job is in the window by one of its event times, Jobs and Failed jobs are `null`.
The read model does not keep the creation time of a unit whose link came later, so a fixed window that holds its creation and ends before its link shows a known count without it.
An attempt or job whose kept row is unstarted has no unknown time, so at a cutoff between its creation and that row's receipt a known count can miss it (usually a minute or two for an attempt, seconds for a job).
The next refresh reads it.
At the generation's own cutoff, only an attempt or job whose newest row the store received after the cut is unknown (see Refresh).
Failed jobs count the outcomes in `failedOutcomes` (`contract.ts`).
Pull state comes from the newest native update.
The census's merged or closed record wins a tie.

## Coverage

Each list, detail and holds read adds one coverage row per source, named in `pullsCoverageSources` (`contract.ts`).
The credit row runs through the census read.
It is `complete` when every credited pull request that the read covers is loaded: the whole selection for a list or holds read, also when the list filters, and the one pull request for a detail.
While one is not loaded yet, the row is `partial`, and its detail says how many of them are not loaded and that their counts are unknown.
Each other source's `through` is its newest receipt at or before the cutoff among the selection's records.
The rule is the same at every cutoff.
A source with no record in the selection at the cutoff is `unknown`.
The attempts and jobs rows say that the store keeps only the newest status of each attempt and job, and that some attempts count for no pull request.
These rows stay `partial`.

## Holds

`readPullHolds` (`holds.ts`) gives each open credited pull request in the selection the one record that holds it, and lists the pull requests merged since a checkpoint.
It reads the state and the records visible at the cutoff.
`open.unknown` counts the credited pull requests in the selection whose state at the cutoff is unknown.
They are in neither list.
A queue hold links to the pull request, because the store keeps no GitHub timeline event ID for a queue action.

| Hold | Record |
| --- | --- |
| Check | A workflow attempt or job on the pull request's head SHA at the cutoff, with outcome `failure` or `timed_out`. |
| Review | A change request whose review no dismissal names, by the same dismissal rule as the decision, and whose reviewer has no later approval. The later approval is the hold's own condition, so a pull request can read Approved from a newer reviewer's approval and still be held on an earlier reviewer's change request. |
| Queue | The latest queue action is a dequeue for `MERGE_CONFLICT`, `CI_FAILURE`, `CI_TIMEOUT` or `INVALID_MERGE_COMMIT`, or an auto-merge disable for a reason other than `Pull request was closed`. |

An unknown attempt or job has no outcome, so it never holds a pull request.
When several records hold a pull request, the record with the latest native time holds it.
A record with no native time uses its receipt time.
The latest queue action is the one with the latest `updated_at`, then the latest receipt, because a dequeue has the same `updated_at` as the enqueue before it.
The merge time is the census merge time at the generation's own cutoff.
At an earlier cutoff, or with no census merge time, it is the `merged_at` that the merged GitHub pull state receipts at the cutoff record.
The update time of a merged receipt is not the merge time: an edit after the merge sends `merged=true` with the edit's `updated_at`.
Read that way, INFRA's merges for 2026-12-16 21:00:24Z to 2026-12-23 21:00:24Z counted 5,121.
Read from `merged_at`, they count 5,082: the census's 5,079, and 3 pull requests merged in the window whose census record has no merge time.
Each holds continuation binds its generation, scope, window bounds, cutoff, `since` and list.

## Refresh

Each refresh first reads again the loaded pull requests changed since the Pulls step's own last kept preparation, and those behind.
A changed pull request has a receipt written or received after that preparation's observation, less 15 minutes for insert buffering and replication.
A pull request is also changed when its census record changed, when a changed workflow attempt names it or named it, when its recorded head is the commit of a changed `pull_request` attempt or of a changed head delivery, or when the window start passed its earliest receipt.
It reads them within the 60-second budget, newest receipt first.
A refresh never takes away what was prepared: a changed pull request that does not fit keeps its last rows and is recorded as behind in `pulls_behind`, with the observation time of the step's last kept preparation as the earliest change (`changed_at`).
The list and the detail each say how many pull requests in the selection are behind and the earliest change among them (`behind`).
Each row of either says whether it is one of them (`behind` on the row), so a reader who opens a behind pull request sees that its counts, state, decision and events are the ones last prepared.
A refresh or history part that reads one again clears its record.
A pull request's newest receipt comes from its GitHub deliveries, linked workflow attempts and jobs, using receipts at or before the observation cutoff.
A job counts through a linked attempt or when a checks delivery by the cutoff lists its job ID in the same repository.
The first refresh after a writer that omitted jobs linked only by check ID rereads the newest receipts for all credited pull requests.
The refresh loads no pull request it has not loaded before: it writes the credit census and the prepared row of every credited pull request, so one not loaded yet, a new credit included, is listed with every unit unknown.
Its write is complete from 1 millisecond after the newest receipt of a pull request not loaded, because a pull request whose newest receipt is before that time has no unit with a native time at or after it.
While the fill is not complete the core keeps the earlier checkpoint.
The core counts a checkpoint at or before the window start as complete, so while a pull request is behind or not loaded the refresh writes a checkpoint at least 1 millisecond after the window start.
When the last checkpoint is at or before the window start, the refresh sets `invalidates` so that the core keeps its later checkpoint and the next wait still runs.
Once all are loaded and none is behind, each refresh re-reads, within the budget, the pull requests loaded longest ago whose newest receipt is on the latest day among them, so a receipt the store showed too late for its refresh is repaired.

The history step works in the writer's wait between two refreshes (`prepareHistory`), one part at a time at the published cut.
Each part first reads again the pull requests behind, newest receipt first, then loads those not loaded yet, newest receipt first.
A part that the pull requests behind fill still loads the next group of those not loaded, so that its checkpoint moves earlier; with none left to load, it moves the checkpoint 1 millisecond earlier until none is behind.
Each part reads up to 400 pull requests at first, then as many as make its write take about 3 seconds, and moves the checkpoint to 1 millisecond after the newest receipt of the next pull request not loaded.
A part takes along every pull request with the same newest receipt as its last one, so each part moves the checkpoint earlier.
The last part also marks loaded every pull request with no receipt at the cutoff, without a read, because the store has no record of it to read.
A part does not start when its reads and write would not end before the wait does, and a part whose read fails writes nothing; the next wait goes on from the same checkpoint.
There is no periodic full refresh.
A store query reads at most 2,000 pull requests.
Each write recomputes the prepared values and cells of every pull request it read in one pass (`preparePulls`).

Each refresh reads the newest row the store holds of each workflow attempt and job, also when that row came after the cutoff, because once the store merges an attempt's rows, the row it held at the cutoff is gone.
An attempt or job that started by the cutoff and whose newest row came after it is unknown at the cutoff, from its start until that row's receipt, as at an earlier cutoff.
The next refresh, whose cutoff is after that receipt, reads the row as known.
A refresh reads the checks deliveries that can list a changed job from that job's creation less 60 minutes.
GitHub lists a check run only after it creates the job, and the 60 minutes cover the clocks of GitHub and of the delivery's issuer.
Each receipt query first selects the raw repository names whose lowercase form it needs.
So the primary key, which starts with the raw name, still applies, and a name stored in mixed case still matches.
The read of changed pull requests selects those names only among the deliveries it reads, not among every delivery the store holds.
The read of recorded heads filters by the lowercase name instead: a first select of names reads the deliveries a second time, which doubled the memory of the attempts query (594-729 MB against 268-356 MB per partition of four).
The workflow tables store the repository in lowercase.
A failed store read keeps the store reader's own error, so the surface's reason says why in plain words.
The writer's log prints that error with the Pulls read that failed (`read`) and the start of the store's own text (`storeText`).
A failed Pulls refresh keeps the last good Pulls tables, and the next refresh goes on from them.
The list and detail then show those tables, scoped by the current issue tree, and say from when the data is and why.
While a fill is not complete, they say from when the data is complete.

## Storage and speed

`schema.ts` keeps one row per kept receipt in `pulls_event`, clustered by pull request and event time, with no copy of its columns in another index.
An unknown version is not a row of its own: `unknown_from` on the row of its receipt marks it.
The read path builds each link from the row (`unitUrl` in `units.ts`), so no row stores a URL.
At the generation cutoff the refresh prepares each pull request's state, decision, newest receipts and first record of each kind (`pulls_pull`).
It also prepares the hold of each open or draft pull request at that cutoff (`pulls_pull.hold_*`).
The holds reader takes that hold for a pull request with no record received or superseded after the cutoff, and reads the records only of the others.
The refresh also packs the pull request's cells into `pulls_pull.cells`.
A cell holds, per 10 minutes of event time and 10 minutes of visibility time, the change of each count, the newest receipt of each source, the first and last visibility time, and the first and last event time.
An unknown version is in a cell at its start and, when its native time is another time, also at its native time, visible there from the later of the two times.
`formsOf` in `counts.ts` defines each form once, and the cells, the exact reads and the detail all take them from there.
A cell whose forms all became visible or stopped by the cutoff counts whole, and one whose forms all did so after it does not count.
In 10 minutes that the window cuts, a cell whose event times all fall inside the window counts, and one whose event times all fall outside it does not.
A list sums the cells in the window and reads rows one by one only in the 10 minutes that hold a cell across the window's edge or the cutoff.
For a pull request with a record received or superseded after the cutoff, that read also goes through all of the pull request's dated rows to find the unknown versions by their start.
A pull request with no record received or superseded after the cutoff has its prepared values at that cutoff.
For the others, only those with a state or review receipt at or before the cutoff read their state and decision records.
The list reads them for the rows of its page, and for every row only when it filters by state or text or sorts by update.
Each read worker keeps the prepared rows of the last generation and checkpoint it read, because a history part changes them only with the checkpoint.
The list and detail pass the surface to `withPage`, so a continuation from before a history part is stale.
The detail reads one pull request's rows in key order, dated rows first, and stops after one page.
For a pull request with a record received or superseded after the cutoff, the `all` view also reads all of its dated rows to find the unknown versions by their start, and sorts those.
The list sorts by its key with nulls last in both orders, then by repository and number.

Each continuation binds its generation, scope, window selector, filters and cutoff.
A different generation needs a new first page.

## Browser check

Run `bun web/src/surfaces/pulls/pulls-browser.ts [screenshot directory]` from `packages/activity` to check the Pulls page at 1280x800 and 390x844 in Chromium through `agent-browser`.
It serves the real Pulls routes over the read model that the recorded refresh responses publish (`sql-fixture.ts`), and the page from Vite.
For browser development, `bun web/src/surfaces/pulls/pulls-fixture.ts` serves the same routes and prints the URL.
Run Vite beside it with `ACTIVITY_PORT=<that port>`.
