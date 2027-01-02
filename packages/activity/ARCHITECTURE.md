# Activity architecture

Activity joins issue, session, and delivery evidence so an operator can see what happened in a selected scope and time window.
The browser and agent clients share a checked JSON contract.
The service holds the store credential and, for an experiment scope's own record of each experiment, an MLflow credential; it checks the caller before it sends assets or reads data.
The [Activity component note](../../.dispatch/architecture/activity.md) records the package boundary.

## Boundaries

Source readers bind query parameters and decode store rows.
The reader uses one store identity according to deployment configuration.
A caller's scope is a filter within that identity's data, not a grant to use a different identity.
The writer's record step reads MLflow with one more identity of its own (`ACTIVITY_MLFLOW_*`), only for an experiment scope's record of each experiment; no caller's request reads MLflow.
All preview callers must be authorized for the team reader's visibility.

The SQLite read model separates source latency from user requests.
The service runs each surface's `routes` handlers in a read worker process with its own read-only connection.
The main process keeps caller identity, assets, OpenAPI, `/api/preview`, the request deadline and the response, so a slow read cannot delay another request.
Read workers run in two lanes.
The model lane has `ACTIVITY_READ_WORKERS + 1` workers; each holds one read of the read model, at most `ACTIVITY_READ_WORKERS` run at once, other requests wait in a queue, and the wait counts against their deadline.
So a slow read leaves another read free to run only when `ACTIVITY_READ_WORKERS` is at least 2 (the default); with 1, a read waits for the slow one to end or pass its deadline.
The store lane has `max(1, ACTIVITY_READ_WORKERS - 1) + ACTIVITY_READ_WORKERS` workers for routes that wait on the transcript store (`readsStore`, such as the transcript page), and keeps no activity points.
Most store reads leave their worker's event loop free, so they share workers, up to eight reads on each of at most `max(1, ACTIVITY_READ_WORKERS - 1)` workers: a slow store never takes a worker from reads of the read model, and two transcript pages do not wait for each other.
A store read that then reads the read model long enough to hold the event loop (`holdsWorker`, the Experiment item and comparison routes, for seconds at the real size) takes an idle worker alone, at most `ACTIVITY_READ_WORKERS` at once and never the last worker free of them, so the reads that share workers do not wait for it.
At the deadline the request ends; if the worker has not stopped 100 ms later, the service kills it, which also stops its SQLite statement and its other reads; in the model lane the idle spare takes the next request, and in the store lane, which has no spare, the next store read can wait for the new worker.
A request past its deadline never answers 504: it answers 503 `busy` (the problem code `BUSY` under `/api/v2`) with `Retry-After: 2`, for every route, pooled or in the main process.
A worker that stops while it holds a request answers it with 503 and `Retry-After`, and the service starts another worker; the browser tries `unavailable` and `busy` reads again at most three times, and `warming` and `model_building` reads until they end.
A worker that stops before it loads the read model starts again after 1 s, and the wait doubles to at most 30 s; each lane counts its own failed starts.
The service serves once one model-lane worker has loaded the read model (a store-lane worker alone cannot read it), but `/healthz` answers 503 `warming` until every model-lane worker and one store-lane worker have loaded, so a pod first takes traffic only with its spare ready.
After that, `/healthz` says `degraded` with the count of loaded workers while some have not loaded, and answers 503 `unavailable` while none has.
When model-lane workers stop before any has loaded, the start answers `/healthz` and data requests with 503 `unavailable` and the count of tries, so nothing waits for a load that keeps failing.
At start the service listens at once and reads the read model file in order before it starts read workers, because a read of the all-projects day from a cold disk takes longer than the request deadline.
While it does, `/healthz` answers 503 `warming` with its progress, and data requests answer 503 `warming` with `Retry-After`; assets and `/api/preview` are served.
On an empty read model, such as after a reboot of a host that keeps it in memory, the writer then builds the first generation, which takes minutes.
Until it publishes, a read worker answers a data request 503 `model_building`, and the main process turns a ready `/healthz` answer and that answer into 503 `warming` with the writer's last stage (`Step 4 of 20: reading issues`), the time since the writer started and `Retry-After: 10`; the page shows these words in a banner while its reads wait.
If a refresh fails before the first generation, the read worker answers 503 `model_unavailable`, and `/healthz` answers 503 `unavailable` and data requests 503 `model_unavailable`, each with the failure's reason and when the next try runs, or that it runs now, so nothing waits on a build that failed.
The main process does this after the request's own answer, so caller identity is checked first; it reads only the read model's generation row, never its activity points, and if that read fails the request's own answer stands.
Once it sees a generation it stops reading.
A deployment keeps the read model on a memory-backed path (such as `/dev/shm`): the kernel does not drop its pages as it drops a disk file's page cache for the whole node while the pod is far below its own limit; such pages leave memory only to swap.
After each publish the writer truncates the write-ahead log (WAL), which otherwise retains the whole generation's pages in memory.
During a publish, memory must also hold the writer's temporary files and the worker processes.
For the publish transaction only, the writer raises its SQLite page cache to `publishCacheKiB` (1 GiB, `server/model/index.ts`) and restores the resting size after commit or rollback.
A worker handler keeps no in-memory state that another request needs, because each worker has its own memory.
It may write to a database that its surface owns, not to the read model, with a busy timeout, because other workers can hold the write lock.
A deadline kill rolls back the worker's open write transaction.
A surface's `mainRoutes` handlers run in the main process and may keep state between requests, such as a job.
Their read-only model lookup reads the generation, current issue projects, and saved withdrawal scope.
A main route starts its surface's child process with `spawnSurface` to read or to work longer than a request, and the service kills its children when it stops.
One writer publishes the core generation and the surface writes it keeps in one transaction.
The writer runs in a child process because a synchronous SQLite publish can block the HTTP event loop.
Before it publishes, the writer stages the rows of its reads in TEMP tables, in transactions of up to `stageBatchRows` (10,000) writes, because each commit of a TEMP write writes a TEMP journal file of about 10 KB and discards it, so a commit for each row makes a read of millions of rows wait on the disk.
No transaction is open while a read waits for its next row: the writes left at the end of a read run when the read ends or fails.
When a read fails, the rows it gave before the failure are staged, so a refresh that handles that failure keeps them; a failure to stage them is thrown in its place, with the read's failure as its cause.
When the code that handles a read's rows throws, the refresh fails, and the writes left do not run.
The service starts the writer, its read workers and surface children by running its own entry again with a mode (`--refresh`, `--read <lane>`, `--surface <name>`), through `selfCommand` in `server/self-command.ts`: in an executable from `bun build --compile` the entry is inside Bun's embedded file system and Bun passes it to the child itself, so the command leaves it out.
A worker thread starts each surface child and relays its messages.
Its script is `server/surface-launcher.ts`, which loads only the launcher in `server/surface-child.ts`: the service's entry imports all of the service's modules, and a worker that ran it would load them again for each launch, which takes hundreds of milliseconds on a loaded host.
`server/build.ts` builds that script as `surface-launcher.js` beside `activity-server.js`, and `build-preview.sh` compiles both files into the executable.
At start the service checks that this script is where the worker will load it, and refuses to start with a message that names the missing path (`checkSurfaceLauncher` in `server/surface-child.ts`).
Each read worker holds a read-only connection and reads the last committed generation while the writer publishes.
Read workers, surface children and the writer wait up to 5 s for a SQLite lock.
The main process's visibility lookup has zero busy timeout.
When the last connection closes, SQLite removes the WAL index, and the next connection to open the file rebuilds it; read workers that start together wait for that one instead of failing with `SQLITE_BUSY_RECOVERY`.
The Experiment comparison keeps its answers in the answers file `<ACTIVITY_DB_PATH>.answers`, a SQLite file that every read worker and the warm process share: the read pool kills a worker at the deadline and gives each comparison a worker of its own, so an answer kept in one worker's memory would rarely serve a repeat request.
The service deletes the file at each start, and each row holds the revision (`ACTIVITY_REVISION`) and row layout that wrote it; a process reads only rows of its own.
A row's key is the request, each field of the route's query declaration and `ACTIVITY_EXPERIMENT_PROJECT`, and the read model's commit stamp (`commitStamp` in `server/model/commit-stamp.ts`): the generation ID and `generation.commit_stamp`.
Each writer transaction that changes what a read shows within a generation (a history part, a refusal, a visibility hold, the timeline indexes) adds 1 to the stamp in that same transaction (`stampCommit`), so a reader sees a change and its stamp together, and no answer is served across a hold or a history part.
A 200 answer is kept, as the bytes the runner sent, when the stamp did not move while it was computed and each selection's store check of saved tool time succeeded or had nothing to check; a refusal, a 503 and an answer whose store check failed are never kept.
Before it serves a kept answer, the route asks the store again about each selection's saved tool cuts: when the store verifies other hosts, a privacy fence changed and every kept answer is dropped; when the check fails, the route computes the answer.
The file keeps at most 32 answers and 32 MiB, the least recently used leave first, and the first answer kept at a new stamp removes those of older stamps.
A failure of the file never fails a request: the route then computes its answer.
The warm process (`--surface experiment-answers`) recomputes, one at a time and with each of its threads at the lowest CPU priority (nice 19), the 16 most recently asked comparisons of the last 24 hours that have no answer at the current stamp, each with a limit of 5 minutes instead of the request deadline, so a comparison that answered 503 cold answers from the file on its next request; it tries a comparison that it cannot keep once for each stamp.
A failed refresh leaves the last complete generation available and records the refresh error separately.
That rule holds for the core's own reads.
When a source withdraws visibility proof, the writer records a withdrawal for each affected project separately from the publication.
Timeline withholds saved stage visits and pull openings from those projects and reports unknown coverage for the affected issue or scope.
For an issue that moved projects, the reader checks both its saved project and the project that supplied each certified mark.
The last certified checkpoint stays available for recovery.
The writer clears a project's hold when a successful refresh rebuilds or certifies its event history.
Before replacing a generation with an active legacy hold, the writer records a hold for each project in that generation.
A certified publication that excludes a held project lets readers use the remaining evidence while retaining the withdrawal identifier for saved answers.
A missing or stale receipt leaves the saved generation readable when the source has given no evidence of a visibility withdrawal.
The observation cut includes loads committed before it.
Each refresh checks the backing tables' replica status before and after reading source rows and requires the same backend for the checks and the data.
A lagging replica or a response from another backend leaves the saved data, its age and its read checkpoint in place.
When status is hidden or ambiguous, a refresh can publish changes with an incomplete-results notice and without a verified replica stamp.
When a source's status becomes available, the writer replaces the core data with a full read before it clears that source's pending recovery.
If that read keeps older rows for a held session or an unread classifier revision, the notice follows the saved rows until they are replaced or leave the window.
Each surface keeps the pending sources for its foreground reads and the notices for its history parts.
The exception is a surface whose data comes from neither the store nor the core's store data, such as the Experiment record (MLflow's readings, for the experiments the core's memberships choose): it keeps no pending source, a stored read that the check has not verified does not reset its checkpoint, and at each publication with a replica check its stored read, when it has one and no unverified history, counts as verified.
When the foreground check can verify one of those sources, only the owning surface retries from an empty checkpoint.
That surface removes a history notice when a successful foreground write replaces the saved history and the source stays available through publication.
When the Activity check still reports a Pulls history source as unavailable, Pulls can check that source using its own policy before and after reading a fresh preparation.
Both checks must prove the source on the Activity backend, and only the history notice for Pulls is cleared on that evidence.
Without a positive first check Pulls can keep its ordinary checkpoint, and loss of the evidence after the read holds the saved preparation.
A failed preparation, failed write or receipt-only write preserves the surface's previous checkpoint and notices.
The generation's replica proof requires clean checks and the absence of outstanding notices.
The writer stamps the generation when it saves the replica recovery state.
A generation published by a writer without that stamp needs a full core read and a fresh read of each saved surface before those checkpoints can be reused.
During that publication the writer carries forward any prior replica warnings for the core and for each saved surface that still needs replacement.
The [source reader guide](server/sources/README.md#replica-lag) describes the counters and the limits of the check.
A present session row from one of those batches proves the session existed at the cut.
The session batch index records touches, including resets and writes to messages and calls, so it can help identify a replaced row but cannot establish existence or membership.
When the store cannot prove the membership of a previous member, the writer keeps that member's preceding data, including when a partial merge leaves only an older committed row that cannot prove whether the member still belongs.
Coverage groups those sessions by host and reason, gives the age of the held data, and reports a host's affected sessions as unknown when no earlier data is available.
After three consecutive refreshes or an hour without proving membership, the session leaves and the writer logs its name.
A session whose exact committed row no longer meets the membership rule leaves at once.
The change read names held sessions as their batches commit so the writer can read them again.
A refresh reads each new member's whole window, so a refresh that reads only what changed adds at most `newMemberRefreshLimit` (3,000) sessions that were no members of the last generation, those with the newest work first.
The others are no members of that generation: the writer keeps the membership rows this refresh read for them (`waiting_memberships`, `waiting_membership_claims` and `waiting_experiment_memberships`, stamped with `waiting_rows_generation_id`) and reads nothing else of them; the coverage says how many are being added, and the next refreshes add them.
A session that waits this way is not a held session: a held one was a member of the last generation and keeps its data, while a waiting one has only its membership rows.
A one-off jump of new members is added at the limit less the new members of each later refresh, so the waiting sessions drain while the inflow stays below the limit.
An inflow that stays at or above the limit would keep the oldest waiting sessions out, because each refresh fills the limit with newer work.
While that coverage line is there, the Timeline says "Partial coverage", because its totals count no work of a waiting session (`sessionsBeingAddedSource` in `shared/contract.ts`).
A full refresh reads every experiment member of the window.
A refresh can reuse the last generation's Experiment membership only when that writer kept its experiment keys, unresolved candidates and waiting rows, and the membership source has the same definition.
That refresh reads the sessions the change read names, the held ones and sessions with unresolved membership or span notes.
Every other member of that generation, and every waiting session, keeps its row while its stored start and end overlap the window, because a member's row changes only with a new batch.
That read splits named sessions into parts whose form fields fit the store's limit, and each membership source reads only its own hosts.
Past `experimentKeyedSessions` (10,240), the refresh reads every member.
A source that states no definition is read whole on every refresh, and a writer that restarts with another definition refreshes at once instead of waiting for its next refresh.
A full refresh reads every issue link of the window.
A refresh after a generation whose writer kept its links, the links it rejected and the transcript ends of the sessions it read by name (`rejected_links` and `transcript_ends`, stamped with `link_rows_generation_id`), its waiting sessions' rows and its claims, reads the links of these sessions only: those the change read names, the held ones, and those with a kept link that gained a claim, that the writer could not read, or whose stored span left the window while it knows no transcript end that decides it.
Every other kept link, a waiting session's and a rejected one too, stays while its stored span or its kept transcript end overlaps the window, and leaves when both are out, because a link's row changes only with a write to it and its transcript end only with a new batch, which the change read names.
That read goes in parts whose form fields fit the store's limit; past `memberKeyedSessions` (6,000) sessions the refresh reads every link instead.
The writer gives the coverage read the window's rejected-link counts and link hosts from the links it read and kept.
The change read takes the store's writes from `storeVisibilityMarginMs` (15 minutes) before the last window's end, not from its observation, and has no upper bound: it names a session that started after that end and loaded before that observation (a session loads after it starts), a write the store's replica showed late, and a batch that committed after this refresh's observation and before the change read ran.
It also names a session whose newest batch is loading, so such a member is read, missed and held as above.
The activity read goes through the cut guard (`server/sources/cut-guard.ts`), which proves for each host and session of the read that the store's answer is the one it had at the cut.
When the only problem is an open host load, the guard checks again at the same cut until that load commits, the cut is 30 minutes old, or the read ends.
It checks again at most three times for successive open loads and reports waits in the refresh log.
When the guard refuses a host, the refresh fails and its receipt names the refused hosts and their reasons.
When it refuses sessions, the refresh discards their points of this read and keeps their points of the last generation in the window, with the time of that data: an earlier refusal's, or the last generation's observation (`cut_held_sessions`); a first refresh has none of them to keep.
The coverage says for each host how many sessions changed in the store after the cut, and of when the activity the page shows of them is, or that it is unknown when the writer has none of it.
The next refresh reads such a session again, whatever the change read names.
A failed surface preparation or write leaves that surface's last good preparation in place and the next refresh tries again.
The same applies when the surface spends more than its budget (`surfaceStepBudgetMs`, 60 s from the start of the surface phase).
A changed or unidentified backend on ordinary refresh reads fails the refresh even when a surface handled that failure.
Foreground steps prepare at the same time and read staged core data through `context.generation`.
Each write runs in a savepoint of its own, so a write that fails half way leaves its tables as they were.
Overview prepares deployment placement from the Pulls credits for the same refresh.
When both steps run, the writer keeps that placement only if it keeps the Pulls write.
The stock deployment and credit reads support observations of the rows they returned, so they leave any saved merge checkpoint fixed.
Each followed, visible repository keeps its recent delivery read position with its cached deliveries.
When that cache is evicted, the repository starts from the current recent window and looks up missing credited pull requests by number.
A whole-repository retry requires a missing credited delivery recorded with a reusable cache in the current Deploys publication.
An older writer can replace that publication without updating the retry flag, so the next refresh ignores flags from earlier publications.
Other repositories continue their recent reads from their own saved positions.
The steps of one surface are kept or dropped together: when one fails, the others are stopped.
`surface_preparations` keeps, for each surface, the generation of its last kept write, the exact time from which its data is complete, and its last failure.
A first fill larger than the budget goes in parts, newest first.
So does a write whose own cost no longer fits the budget, such as the Timeline's after a jump in members: the refresh keeps the newest part that fits and leaves the rest to the history step.
Surfaces with a history step fill older data during the writer's wait, leaving 20 seconds before the next refresh.
The partial surface whose last full turn was oldest fills first and keeps the wait until it completes or stops making progress.
A completion can leave time for the next surface.
History reads in short statements against the committed cut and reads published core data through `context.generation`.
Experiment and Pulls history check their own backend before and after fetching each part.
An explicit unknown status in the Pulls projection holds the history part even when the raw counters look healthy.
Pulls uses raw counters when a missing projection response identifies the backend that answered the counters.
The publisher commits the surface write, the checkpoint and any replica coverage together while the generation and previous checkpoint still match.
A history checkpoint write revokes the owning surface's replica stamp and the generation's replica proof, even if it leaves the checkpoint at the same time.
The transaction records an incomplete-history notice for that surface and leaves the core recovery stamp in place.
A checked history part can carry forward the matching surface stamp and an existing replica proof.
When a history source's coverage is unavailable, the writer records the notice, clears the generation's replica proof, and retries from the last certified checkpoint on a later turn.
A later append cannot recover a lost stamp or clear an existing notice.
A foreground publication carries the warning forward while the owning history remains in the read model.
At upgrade, matching saved Pulls and Experiment replica stamps that predate this check require an owning replacement because those stamps cover both foreground-only data and data with appended history.
History failure keeps current data and its age.
Coverage shows the last history error after three full turns without a part.
Stage marks are the one exception, because they are marks, not measures: the writer reads stage visits one project at a time, in parts of 32 of that project's issues, and a project whose read fails publishes without its stage marks.
The store finds stage visits by project and issue.
It builds every visit and its checks before applying the window filter, so bounding the number of issues limits work per query.
If the store stops a part at its time or memory limit, the reader halves it, down to one issue.
The halves cover the same issues without overlap.
A part yields marks only when its read completes.
One issue the store still refuses for memory is too big for that limit, so the read leaves it unread and names it; one it stopped at its time limit is tried twice more.
A read that names the issues it has no marks for publishes the marks of every other issue of the project, because those are whole; any other failure stops after an unknown part of the project, so none of its marks are published.
The coverage then says "Stage marks of <project> are missing since <time> UTC: <cause>", with the time of the first refresh that failed and the cause of the last one, such as "the store refused the read because it ran out of memory (ClickHouse 241)"; the next refresh whose read works has the marks again.
When the read named the issues it has no marks for, the note adds "<n> of <m> issues of <project> had no answer in this refresh", with "; the other issues' marks are from it" when there are other issues, because those issues are current and only the named ones wait for a store that can answer them.
The log line for that project then says what the writer stored, and names the unread issues in lines of at most 50 keys, after the publish has committed.
The note shows only in a selection that can hold that project's issues: that project, an issue scope with one of its issues, or all projects; the reader finds the note's project from `stage_marks_missing`, not from the sentence.
The reader retries only an unavailable store, so a read the store refuses costs one try; after a read finds the store not answering (past those retries), the other projects are marked missing without a read, so an outage does not hold the writer for each project in turn.
A missing measure would make numbers wrong, so every other core read keeps the rule above.
The writer repeats a store read that the store's door refused with 502, 503 or 504, or whose connection closed, before it returned a row: for the core's reads, five tries over about two minutes, at the same pinned cut; for a surface step's reads, four tries over 17 s at most, so a refusal fails only that surface inside its budget.
A read worker makes one try, so a request still answers inside its deadline; when the door refuses that read or its connection fails before a row, the request answers 503 `unavailable` with `Retry-After`, and the browser tries it again.
An issue snapshot can predate the selected window, so the writer keeps the order of each issue's newest event and newest snapshot available from the store (`issue_events`).
A retained issue can lack an ancestor path when Activity cannot establish its parent from the public history it reads.
A refresh after a generation whose writer kept them reads only the events that generation did not: those the store wrote since its observation and those issued since its window's end.
Each issue it reads keeps the newer of its kept and new answers, for its project and for its snapshot apart, and every other issue keeps its rows; a writer from before that table publishes without it, so the next refresh reads every issue's events.
Each issue's parent comes from the snapshots that name it (`issue_parents`), as its own issue or on an ancestor chain:
the next issue on a snapshot's chain, or none when the issue is the last on a chain that reaches a top-level issue.
Its ancestors (`issue_ancestors`) are its parent and its parent's ancestors.
Dispatch writes an event for an issue that moves but none for the issues below it, and Activity reads no event of an issue outside the read model, so a newer snapshot of an issue below can show a move that no event of the moved issue shows.
Snapshots are ordered by their place in the store's event order (`issue_events.snapshot_event`); of two at the same place, the greater owner key is the newer.
A chain names the ancestors nearest first, and Dispatch follows a loop of parents around it, so an issue's parent is the issue after its first place on the chain.
The store read (`issueParents`) gives each named issue's newest snapshot with its parent by it, and the newest snapshot that says its parent, from every snapshot, or after a previous refresh from the snapshots among the events that refresh reads.
The writer keeps both rows for each issue and replaces each only with a row of its kind from a newer snapshot or one that ties with it, so the rows only move forward, also over a refresh that keeps an issue.
A tie is the same snapshot read again, or, from a source with no event order, a later-read snapshot of the same issue.
A row whose newest snapshot says the parent always has a known row, since that snapshot is one that says it;
a refresh after a generation that kept a row without one, as an earlier build of this change writes, reads every issue again.
A chain of 32 ancestors, as many as Dispatch names, can stop before a top-level issue, and an older snapshot names its issue's parent with no ancestor chain.
Neither says the parent of its last issue.
An issue whose own snapshot the read model holds takes its parent from the newest snapshot that says it, its own included.
Any other issue takes its parent from the newest snapshot that names it, and that parent is unknown when that snapshot stops at the issue, even if an older snapshot said one: Activity reads no event of an issue whose snapshot the read model does not hold, so only a newer snapshot of an issue below it can show where it went.
A source with no `issueParents` read gives each issue's newest snapshot alone, through `issues`, and there a snapshot with no ancestor chain looks like a chain that ends at a top-level issue.
A move of an issue shows once the walk reads a snapshot that says the issue's new parent: its own snapshot, or a newer snapshot of an issue below it.
Until then the issue stays where an older snapshot put it, unless the read model holds no snapshot of it and a newer snapshot that stops at it makes its parent unknown.
The writer records a complete `issue snapshots` receipt only when it holds the snapshot of every issue it read.
It records the walk over the parents in its own `issue tree` receipt:
a loop in the parents that the snapshots read say makes that receipt partial with the count of the issues on and below the loop and the reason, and those issues keep no ancestor links, since going round the loop can name an ancestor that an unread move took away.
A snapshot whose chain repeats an issue records such a loop.
A chain that stops at an issue in the read model can also give one, when it puts that issue's former parent under it and no snapshot read shows the issue's own move.
Each refresh finds such a loop again until a newer snapshot reads differently.
An issue below an issue with an unknown parent keeps its ancestor links up to that issue, and the walk's receipt leaves it out.
Each read that may hold it takes the reason instead:
an issue-tree selection unless that issue is one of its roots or every root is below it, and a project or all projects for the reads below that follow the walk's links.
An issue-tree selection depends on the walk for every figure, so it takes the `issue tree` receipt into its `issue snapshots` receipt.
A project or all projects picks its issues by project, so its receipt leaves the walk out;
the agent hours of each issue's tree, and Ask's answer about a named issue and its descendants, still read the walk's ancestor links, so they take the walk's reason, or, when the read model holds no `issue tree` receipt yet, a reason that says so.
A read of an issue tree marks that receipt partial with the reason when the ancestor links disagree with the parents: an issue whose parent is in the selection is missing from it, or an issue in it has a parent outside it.
A link gets the word `claim` when a claim event of its issue by its session falls in its span, so the writer also keeps every such claim (`issue_claims`): reading a claim's session reads the event's payload, which the store's view reads for every event, so a refresh after a generation whose writer kept the claims reads only those written or issued since, the same way.
The marks of Dispatch events go the same way: a refresh after a generation reads the marks of the events written or issued since, each with all its rows in the window, and keeps the generation's other Dispatch marks in the window; pull request marks are read whole on every refresh.
Every Dispatch view of the store keeps a row by its project's visibility at the time of the read, and a visibility change writes no row, so a read of what was written since cannot see one.
The writer rebuilds `visible_projects` on every refresh using the [project visibility reads](server/sources/README.md).
A change-only read of issues, claims and Dispatch marks requires the same visible projects and the same saved issue in each.
If either changes, the writer reads those records again so the next successful publication drops newly private projects and includes older records for newly public ones.
The service reports the selected window, generation, and source coverage together.
The age of a generation is not the import age of its sources.
The Timeline indexes hold packed activity timestamps.
They carry the generation ID so a rollback writer cannot leave stale indexes active.
The reader uses the raw activity rows until the writer prepares indexes for the saved generation.
At startup each model-lane worker loads the saved generation's compact activity timestamps before it takes a request.
After a new generation publishes, each model-lane worker loads its timestamps in slices, each in its own transaction that checks the generation, while it keeps serving: a slice stops after 2,000 sessions or 8 ms, whichever comes first (within one session), the worker's event loop turns before each slice so a request that arrived during a slice runs before the next one, and a load gives up when a newer generation is published meanwhile.
The turn before the first slice matters: the 1 s check starts a load from a timer, and Bun runs an immediate queued from a timer before it reads IPC, but one queued from an immediate after it.
A read never loads timestamps itself: until its worker has them, it reads the activity rows from SQLite.
A store-lane worker and a surface child process open the read model without timestamps and read SQLite.
The Timeline surface prepares issue bucket counts for exact one-day and seven-day windows at publish time.
Other windows use the indexed points without changing the requested bucket boundaries.
A session belongs to an issue, experiment, project or all projects for its observed span: the first to the last time the generation records for it in its transcript span, its activity points and, when the generation counts its work, its counted intervals.
When a claim is its only evidence for an issue, it belongs to that issue during each claim period the store records (`claim_periods`), inside that span.
The writer stores those periods (`membership_claims`) and stamps them with the generation; a reader uses them only for the generation whose writer wrote them, so a rolled-back writer's generation falls back to the claim row's own start and end, and the next refresh of this writer is a full one.
The start and end that the store keeps with a membership row do not move when the session continues, so no window or row reads them to place the session in time.
A link enters a generation when its stored span or its session's transcript overlaps the window, so a session that works on after its stored end is still read.
`belongingPeriods` in `server/model/session-spans.ts` is the one definition of that period, and each receipt states it in `workRule`.
The writer stamps the observed spans (`session_spans`) with the generation that it publishes.
`belongingPeriods(db, generation, members, kind)` and `sessionSpans(db, generation)` give SQL that reads the spans only when that stamp is the generation that the caller reads; otherwise they throw `StaleSessionSpansError`.
Every read of the spans for a page goes through them, so a page cannot count from the spans of another generation because it did not check the stamp.
Each Timeline row counts a session once, for the period when it belongs to that row.
This rule applies to session and coverage counts, density, state totals, roles, session rows, Timeline totals, and the sessions of the host receipt.
At publish, Timeline stores each issue, experiment, project and all projects with its sessions' merged periods and its state totals per UTC hour, with work clipped to each session's measured frontier.
Its step reads every membership and work row inside the publish, before it writes any of them, because its own cost is the cost of a whole window: reading first keeps the rows it reads out of the pages its writes dirty.
The step writes the newest part that its last write's measured cost fits in half of what is left of the budget, and leaves the rest to the history step, which reaches back one UTC day in each turn of the writer's wait.
A part's bounds are whole hours, so no partial hour crosses from one part to the next, and a tie that goes on past a part's end joins the row that the newer part already holds.
`timeline_work_generation` keeps the generation of the prepared rows and the time from which they cover the window, so a read uses them only for a window that starts at or after it, and the page says "Data from <time>; earlier days are loading" until the fill is complete.
A page of issues or experiments carries that time in its cursor, because the order of its rows changes when a part lands.
A refresh that did not keep the Timeline writes the newest UTC day in the next one, and the history step fills the rest.
A read sums the whole hours of any window and decodes only the two partial hours from each session's hour changes, so no window is rounded.
A root set takes its periods from the prepared issue ties.
It uses per-issue sums for issues that share no session in the window.
For other issues it combines the session periods to count shared work once.
A role or session row applies the belonging rule at read time, as does a read without prepared rows that cover its generation and window.
A session row shows the session's observed span, not the start and end of its membership row.
A total counts a session once, so it equals its issue rows less the sessions and the work that more than one of them count.
A rolled-back writer publishes without new spans.
Until the next refresh, each read of its generation that needs the spans fails: `withSelection` answers `StaleSessionSpansError` with 503 `model_unavailable` ("The Timeline needs the next refresh before it can count sessions.").
A Timeline read checks the stamp before it reads anything else, also when it uses prepared rows.

The Timeline roles response groups the issue row's measured active effort and counts its working sessions by issue membership.
A title or claim counts as the issue's own tie.
A parent tie counts as inherited even when the subagent also shares the folder.
The panel also shows the measured work of sessions with a tie to another issue in the window.
That amount is part of the issue row, and the tree still counts the session and its work once.

The session key is `(host, session ID)`.
An issue link may hold several evidence kinds.
The reader takes a title or a folder from the session's own title and working directory, whatever kind the store names, so a store that renames a link's kind does not move the session's hours.
A kind the store names that this version does not know becomes the word `other`, which is a tie of its own, so such a link keeps its whole span.
A row whose claim periods name it is a claim row even with no kind, and belongs during those periods.
A claim-only row with no stored period belongs from its recorded start to its recorded end, inside the session's observed span, while a row that also holds `other` belongs for the whole observed span.
No live row is claim-only today, so this moves no hours yet; it starts to matter with the first row whose kind is `claim` or whose claim periods the store fills.
A row the reader cannot read at all is dropped, counted and named in the issue-link coverage, so one row never stops a refresh; a read that drops more than a thousand rows fails instead, because that is a change of the answer, not a bad row.
A title, folder, or parent link does not say when work belonged to an issue.
The writer keeps experiment membership separate from issue links.
Both populations use the same host-qualified activity and interval facts.
Modern experiment IDs come from transcript paths on the experiment host.
Legacy trial IDs come from the configured host and working directory.
Path, folder, title and parent metadata that decide membership or visibility come from committed rows.
When the store cannot prove that the retained row is the one at the cut, membership uses the newest surviving committed row and marks its metadata approximate.
Transcript spans use the newest available values clipped to the observation in that case, with their own approximate label.
An issue link needs a committed session row at the cut before it can add a member with values.
A link without such a row holds the previously published member's values at their original age, or reports the link and missing session row as unknown for its host.
The writer publishes the session labels with the same generation as its rows.
The experiment panels and the Timeline show the labels beside affected sessions and report the affected hosts in coverage beside the totals.
The experiment chooser of the scope menu reports candidates the Experiment membership read could not verify, including candidates whose session also has an issue link.
It marks its session counts partial when the span membership line is partial, as it is whenever a refresh read the span view, and gives that line's reason.
Lack of an issue link does not exclude a session from an experiment.
A bucket counts sessions with recorded activity, not agents simultaneously at work.
The source preserves counts per minute and the first and last event times in each minute.
When an unchanged session's stored points straddle the new window start within one minute, the writer rereads only the rest of that minute and replaces those points.
Filtering the previous first and last points alone can hide the new first point or change its count.
Windows shorter than a minute do not show activity density because the source can omit interior events.
State totals retain the classifier's labels.
The read model keeps no raw intervals.
For each session, state and UTC hour it stores the elapsed milliseconds and the changes inside that hour.
A read sums the whole hours in a window and decodes only the two edge hours, so any window is exact.
The writer derives time outside the classifier from each session's transcript span before it discards the intervals.
The span read classifies the session row as exact, approximate, replaced or rowless using the source rule in `server/sources/README.md`.
A gap at a window edge counts as residual when the classifier's whole result covers time beyond that edge.
The writer checks each session's classifier revision against the committed transcript inputs and active classifier epoch.
A full refresh, and one after a new classifier epoch, reads every member's revision; a refresh after a generation whose writer kept the read's answers (`revision_answers`) reads only the members a store write moved since: those with a new batch, load, reset or invalidation (`changed_sessions`), those the classifier change read names, and those with no kept answer.
The classifier change read runs just before the revision read, so a write between the session-change read and the revision read is named too.
It names a batch loaded, still loading or invalidated since the last observation less the visibility margin, and a classifier result of a run the replica may have shown after the last read: a revision is the run that wrote the result, and a run's cut never moves back as the run number grows, so it finds the newest run at or below the kept ones whose cut predates the cut in effect at that bound, which started before the bound; the classifier runs one at a time, so every earlier run ended before it, and the read names that run and every later one.
When it finds no such run within `revisionFloorRuns` runs, the writer reads every member's revision.
A session that only a run names is read when that run is newer than its kept answer; every other member keeps its answer.
A read of a session's intervals takes the one stored version it needs by its key, because the store keeps the whole interval array of every classifier run until it merges them.
The writer counts new work when the intervals match the certified revision.
An unchanged session can extend its certificate without an interval read when it already reached the previous host frontier and that frontier was inside the saved window.
A changed member can reuse its certificate when the same revision covers the requested time within its saved measurement.
An incremental publish keeps a member's measured hours when coverage still certifies them and the refresh provides no replacement rows.
While a session waits for a new certificate, the writer keeps its verified work through the earlier measured bounds.
Each saved measurement keeps its effective revision and its covered range when the writer observes a newer candidate.
It reads matching intervals for an expanded window when the store still has that revision.
When the writer recovers new work from a retained successful revision, it counts intervals through the latest host commit that revision covers.
A non-usage reset blocks recovery until a successful revision covers the reset's committed load.
The writer reads recovery work newest first and spends at most 30 seconds per refresh on its proof, size, and interval reads and staging.
Ordinary source reads do not use this budget.
After a failed recovery read, the writer keeps verified sums within their previous covered bounds and marks the session incomplete.
An older eligible result leaves that session incomplete.
The writer retries until it can read the saved revision or a newer one.
The reader reports a session being measured again when a reset or new input affects its earlier measurement.
The report gives the number of affected sessions and the hours that still use their earlier measurement.
A generation from an earlier artifact has no work sums, so the next refresh rebuilds them in full.
The migration to work sums empties the raw interval tables and clears the earlier proof column, so a rolled-back reader reports unmeasured work, not zero.
A rolled-back writer refills those tables; the next full refresh of this writer empties them again.
Other pending sessions on the same host do not disqualify a certified session.
A host's interval receipt counts member sessions with missing work or a failed recovery read in the window.
The writer stores those sessions with their cause at publish, stamped with the generation; a reader that finds another generation's stamp reports them as not known.
The receipt is complete only with no missing work or failed recovery read, no held load, and no import or invalidation above the classifier cut.
Rows and totals mark a session incomplete when a recovery read fails, when it has no certified time, or when the window extends beyond its saved measurement.
They also mark it incomplete when the window ends after certification and its last record is later than or within an hour of that time.
A host with no confirmed transcript cutoff marks each selected session's work incomplete.
Before publishing, the writer compares working hours on each closed UTC day for sessions that belong to the same project in both generations.
The Timeline reports a warning when project hours fall by more than 0.1% or when a session loses all of its recorded hours for that day.
The writer records the losing sessions and still publishes.
The Timeline shows the transcript cutoff as the time activity is measured through, and when that is before the window's end the chart legend says "Not measured after" that time.
A host whose newest record and import time are both more than half a day before the window's end leaves "measured through".
The store records imports that load data, so it infers that this host's newer imports found no records.
A host whose import time is recent still imports and is not idle, even when none of its new records is linked to an issue.
When every host of a scope is idle, none bounds "measured through": it is the window's end, so the page states no lag and shades nothing.
An idle host's transcript line in the coverage panel says since when it has no new records.
An experiment scope shows that cutoff beside each known work figure it limits.
Transcript coverage has its own cutoff because imports and interval classification advance separately.
A missing interval read does not mean zero work.
The browser plots pull request and alert marks above each lane's activity bar, never across it, one per bucket, and keeps ordinary events in the inspector; the route sends only those marks.
Issues and experiments are ordered by their active effort in the window.
At each publish, the writer stores every issue's and experiment's effort for the last day and the last 7 days (`timeline_target_ranks`; each window is stamped with the generation in `timeline_rank_windows`), so a page of those rolling windows ranks its rows without reading every target's work; another window ranks them from the work sums.
It stores each of those windows with the part that first covers it, so a window that a fill has not reached yet ranks its rows from the work sums until it does.
An opened row's roles are ordered by their active effort in the window, then by name, and come one page at a time with the number of roles, because an experiment can have thousands of roles and most of them hold little of its effort.
For an experiment's last day and last 7 days, the Timeline publishes each role's active effort with the part that first covers the window.
The roles read uses those ranks only when the generation and window bounds match.
Otherwise it ranks roles from the current work sums.
Each listed role and the issue's hours cover all of their sessions.
A pointer can open the events near a mark without overlapping click targets.
On a narrow screen, the inspector opens as a dialog so the selected issue stays in place.
A session's inspector starts reading the first transcript page when it opens, and the Transcript tab shows that same read.

## Add a surface

1. Export `routes(deps)` from `server/surfaces/<name>/index.ts`.
   Source runs discover these entries by path.
   The production build uses the same discovery rule to include the entries in the bundle.
   The bundle evaluates the entries when the surface loader runs.
   A route pairs the response schema with its handler, so the service uses the same schema for response validation and OpenAPI.
   Declare each route's accepted query fields.
   A route that does not read the selection sets `usesSelection: false`.
   The service then refuses every query field that the route does not declare.
   A route that answers only for all projects and accepts a window, such as the Experiment chooser's list, sets `usesSelection: "all-projects"`.
   The service refuses the `root`, `related`, `project` and `experiment` query fields on that route.
   A route that reads a request body declares its `requestSchema` for OpenAPI and parses the body in its handler.
   Set `experiments: true` only when the route handles an experiment selection.
   Use `deps.store(sql, params, decode, signal)` for a live query.
   Keep the SQL and its row decoder in the surface.
   Pass a `queryId` as the sixth argument when the store's query log must identify the query.
   A retried try sends the ID with `-retry<n>` added, so the log tells the tries apart.
   A route under `/api/v2` follows Dispatch's v2 rules (INFRA-2946) and is declared with `defineV2Route`, never `defineRoute`.
   It declares each query key in `query`, with the decoders in `server/v2-query.ts`; the service refuses any other key with 400 `QUERY_KEY_UNKNOWN`.
   Its handler gets the decoded `query` and the path's `{name}` segments as `params`, and no selection, URL or request.
   It lists in `problems` each code its handler may refuse with, as a `ProblemError`; a refusal under any other code answers 500 `INTERNAL`.
   Every refusal under `/api/v2` is an RFC 9457 problem (`server/problem.ts`), each 503 with `Retry-After`, and `GET /api/v2/openapi` documents each v2 route with its codes.

2. Export a default `SurfaceDescriptor` from `web/src/surfaces/<name>/index.tsx`.
   The browser build discovers these entries with a Vite glob.
   The shell owns the scope and window in the URL.
   The server resolves a rolling window sent as `hours=24` or `hours=168`.
   Opening a row from the Experiment chooser keeps the shared window, including a rolling preset or custom dates.
   Pass the first response's `receipt.window` to `onWindowRead` so the shell can show the bounds the server read.
   Declare page-specific fields on the surface's `queryParameters`.
   Use `setQueryParameters` to replace those fields without modifying the shared selection.
   Page navigation drops the previous page's fields.
   A scope change also drops fields marked `resetOnScopeChange`.
   A surface uses the shared schema to decode the service response.
   Call the `ask(selection, question?)` prop to open Ask for a row.
   The shell owns the drawer, the header button and Cmd/Ctrl+K.
   Ask's drawer lives in `web/src/surfaces/ask/drawer.tsx`, outside page discovery.

3. Export `migrations` from the server surface entry for the tables it owns.
   Give each migration a stable ID that includes the surface name.
   Do not change an applied migration.
   Add a new migration to change the schema.
   A migration whose change a file may already have under another ID names a `presentWhen` query that returns a row when the change is there; then the migration is recorded without running.

4. Export `refresh(store)` from the server surface entry.
   Return the steps that prepare the surface data, each with the surface's name as `surface`.
   Use the injected store reader in the asynchronous `prepare(cut, signal, context)` phase.
   Pass the supplied abort signal to each read, and let its abort throw: it also aborts when the step passes the budget.
   An incremental step reads changes since its own last kept read, not since the core's previous generation: the read recorded in `context.last` (the surface's last good preparation), or a cutoff the step keeps in its own tables with its kept write, so a failed refresh loses nothing.
   A step that keeps Dispatch rows also keeps, with its kept write, the projects `context.generation.visibleProjects()` named, and reads all again when they differ (`keepsRecordedVisibility` in `server/sources/visibility.ts`); a step that keeps GitHub or CI rows does the same for the repositories `visibleRepositories` finds.
   Use `context.db` to read the surface's own tables during preparation.
   Read the core's data for the cut through `context.generation`, which uses the staged generation for `prepare` and the published generation for `prepareHistory`.
   Return a synchronous function to write the prepared records to SQLite, or `{ write, completeFrom }` for one part of a fill.
   The writer runs that function in the transaction that publishes the core generation, in a savepoint of its own; write only the surface's own tables.
   The new core data and its generation stamps are visible to the synchronous writes inside that transaction.
   Do not call a source or retain the writer connection in that function; change state outside the database only in the step's `published(generation)`, which runs after the commit when the write was kept.
   A surface with `prepareHistory` uses its foreground step to refresh current and already recorded data.
   A foreground write keeps the earlier known checkpoint while history is incomplete.
   A partial write can move it later by returning `invalidates: true` when it withholds previously prepared data.
   Register at most one history step per surface.
   The step receives the current published cut and makes one checkpoint of earlier work or returns `null` when no part is ready.
   The history callback writes only its own tables.
   Return `proof` with the checkpoint after checking the Store before and after the read, including the unavailable sources, or when the part is computed from committed core inputs.
   Use `completeFrom: null` for a completed fill.
   Pass the supplied abort signal to each history read, and keep each synchronous history write within a few seconds.
   Pass the surface name to `withPage` so the reader checks the checkpoint and generation together before reading the next page.
   Cache partial pages by the checkpoint as well as the generation.
   A surface page calls `markSurfaceAge(receipt, surfacePreparation(db, name))` so its coverage notice says when its data is older or still loading; a page whose numbers come from several surfaces, such as an experiment scope's Overview, states each source's age beside the numbers it feeds with `surfaceSource` from `server/selection.ts`.
   A page that joins its tables with the core's checks that the surface's last kept write is in the receipt's generation; otherwise it computes from the current core tables (as the Timeline's prepared periods and sums do) or says that it is behind.
   A fill in parts that a page joins with the core's tables stores what each part needs with the part, or joins at read time against the current core tables, so a page never mixes generations.

5. Export `mainRoutes(deps)` from the server surface entry for routes that keep state between requests, such as a job.
   The service builds them once, in its main process, and calls `routes(deps)` only in read workers.
   `deps` holds `dispatchOrigin`, `spawnSurface` and the issue visibility metadata lookup.

6. Export `surfaceProcess` (`{ name, run(deps, channel) }`) from the server surface entry for a main route's reads and for work that outlives a request.
   A main route requests it with `deps.spawnSurface(name, receive)`, which returns a `SurfaceChild` while the launch runs on a separate thread.
   The service starts the child from its own entry file with `--surface <name>`, with its own read model, sources and store.
   The child and the main process exchange structured-clone messages over the channel.
   Killing the child also stops a running SQLite statement and hangs up its store requests.
   The service stops and reaps its children on shutdown, including a child whose launch is still in progress.
   With `background: true`, no route requests it: the service starts it once the read workers serve, starts it again when it stops, after 1 s and doubling to at most 30 s while it keeps stopping within a minute of its start, and kills it on shutdown.

A surface does not edit a shared list to register any of its entry points.
Keep core schema changes with the core writer and update all readers of the changed shape.
The `deps` of a surface's routes and of its surface process hold the service's answer cache (`answers`).
A writer path that commits rows outside a publication or a history part calls `stampCommit(db)` in the transaction of its change, so that no kept answer outlives the change.

## Requests

All times are UTC.
Windows include the start and exclude the end.
A rolling window ends at the data cut of the generation that the request reads, not at the caller's clock.
Read a selection through `withSelection` from `server/selection.ts`, or `withPage` from `server/pages.ts` for a list.
They resolve the window and read the rows in one SQLite transaction, and `receipt.window` reports the bounds read.
Read session spans and belonging periods only through `sessionSpans` and `belongingPeriods`, with the generation of the read; `withSelection` answers their refusal, and a route that must answer it in another way catches `StaleSessionSpansError` inside its read.
The server binds the scope and verifies detail membership before a live transcript read.
The Experiment tool-time route runs in the store lane and checks the retained tool data on one backend at its saved observation and the oldest saved row observation for each host.
It checks the generation and the saved cuts again before returning tool values.
An unverified host leaves its tool and cost values unknown.
The request signal carries cancellation and the request deadline to the reader.
The reader limits each live store query to the whole seconds left in the request.
When less than one second is left, it refuses to send a query.
Pass `readHostCoverage` from `server/selection.ts` the query for the receipt's member sessions in the selection transaction.
It returns transcript and interval receipts for every host of those sessions and counts their uncounted work.
It reports unknown for a host without a source receipt.
Filter a surface's own rows with `scopeFilter` from `server/selection.ts` so every surface applies one scope rule.
Name the row's own project column when the row can name an issue that has no snapshot in the read model.
A keyset continuation is tied to its route, scope, window selector, detail identifiers and generation.
A continuation from another generation returns 409 `stale_generation`; one from another selection returns 400 `invalid_cursor`.
On a generation conflict, restart the list rather than joining pages from different generations.

## Ask

Ask runs each question as a job.
`POST /api/ask`, `/api/ask/status` and `/api/ask/cancel` keep the job table in the main process.
`POST /api/ask` refuses a question that conflicts with the selected period or scope with HTTP 409.
For a valid question it requests one Ask `surfaceProcess` and returns the job immediately.
A launch request that throws returns a failed job in the POST response.
A failure learned after the launch request is accepted updates the job shown by `/api/ask/status`.
The child checks project, issue and session names against the snapshot before any model call, then plans, reads and answers.
Each of its read model reads uses one generation in one transaction, and a newer generation restarts that read once.
When Ask reads issue events or verified Dispatch events, the child saves the keys and projects named by the request alongside the resolved issue and project dependencies.
An absent named key remains in the scope used for holds.
An all-projects request remains unbounded unless the server parsed a deterministic issue focus.
In that same transaction, the child checks for holds before reading event payloads, then records the identities and field digest of the events, project witnesses and the withdrawal position.
The Dispatch proof covers every event included in the count, including rows beyond the display limit.
The answer byte limit applies only to the result.
At withdrawal, the writer records the affected issue keys and exact committed origin identities in the same transaction as the project hold.
Publication also records issue keys and committed origin identities that become covered by a hold that is still active.
Each project and identity keeps its latest record, including after restoration.
The writer advances the sequence in the same transaction as these records and retains them so the sequence can only advance.
Ask checks holds on the recorded projects and the committed current projects of named and selected issues.
It also checks every archived issue membership for those keys against the active withdrawal for its project, even when the issue now belongs to a public project or the archive predates the read.
Only certified restoration clears that hold.
A fresh read of a certified publication can use the remaining public selection after an exclusion when none of its keys match an active archived issue membership.
Replay also checks withdrawals that first applied after the read, including a hold on a project with no matched rows.
The separate replay scan over newer archive entries checks copied event origins and also tracks changes to the saved evidence.
A held project returns 503 `source_unavailable`.
An Ask child revalidates the original witnesses and the digest of the original rows against one committed read-only snapshot.
The main process checks holds before admitting the verifier and checks them again with the current snapshot after it replies.
An answer with no identifiable scope returns 409 `answer_scope_unverified`.
Missing or changed restoration proof returns 409 `answer_visibility_unverified`.
The name checks and the answer's reads are separate reads, so a publish between them can change the generation the answer reports.
Model-written SQL runs in the child on an in-memory copy of the tables that SQLite's plan for it opens.
`admit` in `server/surfaces/ask/read.ts` accepts it only when it compiles as a subquery and its plan uses only read opcodes; `readModel` admits it again before it runs.
While the generation's session spans are stale, each read of session links (the transcript route, the session-name check, a session read and the session tables of model SQL) answers 503 `source_unavailable`; the transcript coverage of the linked hosts is unknown, and a question that reads no session link still answers.
The copy keeps temporary data in memory, and the result holds at most 50 rows and about 1 MB.
Bun's SQLite does not enforce `PRAGMA hard_heap_limit`, so the main process kills a question's process when its resident memory passes 2 GiB.
Cancel and the 90 s deadline also kill the child.
`/api/ask/transcript` is a read worker route.
The agent guide is `server/agent-guide.md`, served at `GET /api`.
