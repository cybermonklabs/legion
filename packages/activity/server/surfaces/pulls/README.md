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
The observation cutoff selects the evidence available at that instant.
Review receipts, workflow jobs and check observations become available after both receipt and store write.
Receipt and store write times may equal the cutoff.
GitHub REST review provenance is visible from the time Activity obtained the response.
The reported REST submission time, the Activity observation time and the receipt time are separate.
If a saved refresh lacks review write times, earlier cutoffs leave its reviews and their verdicts unresolved.
The saved verdict and receipt remain available at that refresh's own cutoff.
The list and detail read the intersection of the requested window and the last successful Pulls window, at or before that refresh's observation.
The receipt shows the bounds read and reports partial coverage if Pulls clipped the window.
A request outside the saved window returns `416 window_unavailable`.
A record with no native time (a check observation, a job of unknown completion time, a dismissal or a queue action) uses its receipt time for the window.
An unresolved check and a dismissal count only as unresolved.
A link affects a historical read only after the store received both sides of the link.
A run's pull request link counts from the attempt's start, because the store keeps only the run's newest row.
A head link (see Units) counts from the later of the attempt's start and the receipt of the head record that makes it.
The census has no receipt time, so its merged or closed record shows only at the generation's own cutoff.

## Units

| Unit | Identity and native time |
| --- | --- |
| Review submission | GitHub review ID and `submitted_at`. An edit does not add a submission. The detail's `reviewProvenance.githubRest`, when available by the cutoff, gives the exact review's reported commit and submission time. The original webhook head and whether the reviewed commit matched it are unknown. |
| Review decision | An approval or change request for that review ID. A dismissal is a separate record with no native time, and it cancels only the review it names. The decision is the newest approval or change request, by native time then receipt, of a review that no visible dismissal names. With no such decision and a visible dismissal it is `unknown`, and with no decision record at all it is `null`. The normalized review supplies the verdict. Approval of the current head needs evidence of the head at delivery and its match to the reviewed commit. |
| Workflow attempt | Repository, run ID and attempt number, from the one row the store keeps for the attempt, for each pull request its run link names (below). The run start, else the creation time of attempt 1. |
| Unstarted workflow request | The same attempt while its kept row has a status in `unstartedStatuses` (`contract.ts`). |
| Workflow job | Job ID in its repository, linked by its run attempt or by the same check ID and revision on the pull request. A terminal job uses `completed_at` as its native time. Its start, receipt and store write stay separate. |
| Unknown attempt or job | The retained record leaves the earlier state unknown from its start until the first available evidence. The detail lists `attempt_unknown` or `job_unknown` without an outcome. The unknown form of a job never supplies its completion time. Its `receivedAt` is the receipt of the retained row, which can be later than the cutoff. For coverage, the unknown form uses its start. |
| Check observation | A pull request's check identified by repository, pull request number, check ID and revision. A listing stays unresolved until a terminal check or a job for that identity supplies a verdict. The latest terminal check visible at the cutoff supersedes a running job for that identity. The observation has no completion time. A terminal workflow job can establish that time when it becomes available. |
| Queue action | A pull request delivery with action `enqueued`, `dequeued`, `auto_merge_enabled` or `auto_merge_disabled`, by its fact key, with its reason. It has no native time: the delivery's `updated_at` is the pull request's last update, not the time of the action. The detail lists it as kind `queue`, with the action as its outcome, the reason as its label and the pull request's page as its link, among the records with no native time. The counts do not include it. |

The detail has two views.
The `all` view lists every record in the window that is visible at the cutoff.
The `findings` view lists the change requests, workflow attempts, jobs and check observations with a failure or timeout, and every queue action of a kind that a queue hold counts (see Holds).
An unknown version has no outcome, so it is never a finding.
Each event of either view has `finding`, true for exactly the records the `findings` view lists, by the same rules (`findingAt` in `counts.ts` and `failedQueueAction` in `schema.ts`).
Both views list dated records newest first, then the records with no native time, newest receipt first.
The view is part of the continuation.

The store can merge away the earlier version of a workflow attempt or job.
Before the retained version is available, a running or completed job has unknown state from its creation or start until job or check evidence becomes available.
An attempt uses the creation of attempt 1 or the run start of a later attempt for that interval.
An attempt's run link names the pull requests its kept row lists.
When the row lists none and the attempt's event is `pull_request`, the link names the one pull request of the repository whose opened, synchronize or reopened delivery recorded the attempt's commit as its head at or before the run's creation, by GitHub's update time (`runs` in `source.ts`).
A kept row can name a successor that opened on the same branch after the run was created for an earlier pull request.
The head rule uses the head recorded at the run's creation, so a successor that opened later is outside that lookup.
With two or more such pull requests, or none, the attempt and its jobs count for no pull request, so a count can be lower than the real number.
An attempt for another event with no listed pull request also counts for none.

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
A terminal check or job received in the window with unknown native completion time also leaves these counts `null`.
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
| Check | A workflow attempt, job or terminal check observation on the pull request's head at the cutoff, with outcome `failure` or `timed_out`. |
| Review | A change request whose review no dismissal names, by the same dismissal rule as the decision, and whose reviewer has no later approval. The later approval is the hold's own condition, so a pull request can read Approved from a newer reviewer's approval and still be held on an earlier reviewer's change request. |
| Queue | The latest queue action is a dequeue for `MERGE_CONFLICT`, `CI_FAILURE`, `CI_TIMEOUT` or `INVALID_MERGE_COMMIT`, or an auto-merge disable for a reason other than `Pull request was closed`. |

An unknown attempt or job has no outcome, so it never holds a pull request.
When several records hold a pull request, the record with the latest native time holds it.
A record with no native time uses its receipt time.
The latest queue action is the one with the latest `updated_at`, then the latest receipt, because a dequeue has the same `updated_at` as the enqueue before it.
The merge time is the census merge time at the generation's own cutoff.
At an earlier cutoff, or with no census merge time, it is the `merged_at` that the merged GitHub pull state receipts at the cutoff record.
The update time of a merged receipt is not the merge time: an edit after the merge sends `merged=true` with the edit's `updated_at`.
Each holds continuation binds its generation, scope, window bounds, cutoff, `since` and list.

## Refresh

Each refresh first reads again the loaded pull requests changed since the Pulls step's own last kept preparation, and those behind.
A changed pull request has a receipt written or received after that preparation's observation, less 15 minutes for insert buffering and replication.
A pull request also changes when its credit changes, when a changed workflow attempt names it or named it, or when its recorded head is the commit of a changed `pull_request` attempt or changed head delivery.
When the window start moves, the refresh also checks the receipt times between the two starts and uses the saved coverage to find affected pulls.
It rebuilds loaded units for those pulls even if their newest receipt stays the same.
It reads them within the 60-second budget, newest receipt first.
A changed pull request that does not fit keeps its last rows and is recorded as behind in `pulls_behind`, with the previous preparation's observation as the earliest change (`changed_at`).
The list and the detail each say how many pull requests in the selection are behind and the earliest change among them (`behind`).
Each row of either says whether it is one of them (`behind` on the row), so a reader who opens a behind pull request sees that its counts, state, decision and events are the ones last prepared.
A refresh or history part that reads one again clears its record.
A pull request's newest receipt comes from its GitHub deliveries, linked workflow attempts and jobs, using receipts at or before the observation cutoff.
A check links a positive job ID with the same revision in the same repository when the check is received in the window and written by the observation cutoff.
The linked job can move the newest receipt only after its receipt and store write.
The refresh saves the newest map with its eligibility version, window bounds and observation.
An older writer clears that proof when it rewrites the map.
The refresh rebuilds the whole map and discards unproved loaded units if there is no compatible preparation.
It refuses a newest answer that omits a requested pull or gives it twice.
The refresh writes the credit census and prepared rows even for pulls waiting to load, which are listed with their units unknown.
The checkpoint is one millisecond after the latest receipt among pulls still behind or waiting to load, with a minimum of one millisecond after the window start.
The refresh replaces the old checkpoint with the one it can prove, including when it must retract coverage.
Once all pulls are loaded and none is behind, a refresh at a later observation re-reads, within the budget, the pulls loaded longest ago whose newest receipt is on the latest day among them.
This recovers receipts the store showed too late for an earlier refresh.

The history step works in the writer's wait between two refreshes (`prepareHistory`), one part at a time at the published cut.
Each part first reads again the pull requests behind, newest receipt first, then loads those not loaded yet, newest receipt first.
A part that reads only some of the pending pulls can keep the same checkpoint if another pending pull still sets that boundary.
Each part advances the saved history revision, which also invalidates cached rows and continuations.
It reads up to 400 pull requests at first, then sizes parts for about three seconds of writes.
It reads pulls without a confirmed receipt as well, since a post-observation workflow row can still show an unknown unit.
A part does not start when its reads and write would not end before the wait does, and a part whose read fails writes nothing; the next wait goes on from the same checkpoint.
Listed queries read at most 2,000 pull requests per batch.
Each write recomputes the prepared values and cells of every pull request it read in one pass (`preparePulls`).

The writer looks up exact review IDs for the credited pull requests it reads in a refresh or history part.
It uses the Activity service credential in `ACTIVITY_GIT_TOKEN_FILE` and keeps successful observations by repository, pull request and review ID.
These optional reads use a separate short budget.
A skipped or unsuccessful read leaves the REST fields unknown and the recorded verdict and receipt time available.

Each refresh reads the newest workflow attempt and the newest available workflow job.
If the store has already replaced the job row available at the cutoff, the writer keeps the later job with an unknown state until its write becomes available.
A terminal check already visible at the cutoff can prove the result during that time.
The change read looks for changed jobs using all check links eligible in the window.
Each receipt query first selects the raw repository names whose lowercase form it needs.
So the primary key, which starts with the raw name, still applies, and a name stored in mixed case still matches.
The read of changed pull requests selects those names only among the deliveries it reads, not among every delivery the store holds.
The read of recorded heads filters by the lowercase name because selecting raw names first makes the attempts query read the same deliveries twice, increasing its memory use.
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
Among the routes, only the detail reads `pulls_review_rest`, by exact review ID for the returned page and at its observation cutoff.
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
Each read worker keeps the prepared rows for the last generation and history revision it read.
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
