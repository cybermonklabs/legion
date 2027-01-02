# Activity source readers

`createSources` reads the configured ClickHouse endpoint with typed parameters.
It does not supply a store hostname or a credential.
The endpoint can authenticate its caller, or the reader can use a projected token file or a configured metadata identity endpoint.

- Public Dispatch events supply issue keys, including events before the start of the retained window.
  Live session memberships in the retained window also supply issue keys.
  Only Dispatch snapshots supply titles, states, and ancestors.
  A missing snapshot gives unknown ancestors, not an empty list.
  Dispatch names an issue's ancestors nearest first, and the read appends the snapshot's parent only when the chain lacks it, so the first ancestor is the issue's parent; the writer builds the ancestor links from these parents.
  The reader uses the recorded event project or, for membership alone, the issue key's project prefix.
- Membership uses the latest live issue/session index row for each issue, host and session.
  Title, folder, parent and dated claim evidence can coexist on that row.
  Memberships with no recorded end are open, including when they started before the window.
  A membership is in the window when its stored start and end overlap it, or when its session's transcript, from batches committed before the observation, overlaps it.
  The store does not move a link's stored end when the session works on, so the stored span alone would leave out a session that is still working.
  The read model does not use a membership's start or end to place its session in time.
  Once `events.issue_sessions` has `claim_periods`, the reader reads each claim period of a root claim row, and a link whose only evidence is a claim belongs during those periods.
  Before that column exists, a claim-only link belongs from its stored start to its stored end.
  Activity excludes malformed issue keys and hostless memberships and reports both counts in issue-link coverage.
  The membership read returns those links too; the reader tells the writer each link it does not publish, why, and its stored span, and counts them with the hosts of every link.
  The writer gives the coverage read those counts and hosts from the links it read and kept; the coverage read reads no link rows itself.
  Without them (no membership read of the whole window), issue-link coverage says the rejected links and their hosts are unknown, never zero.
  A read of named sessions (`cut.sessions`) takes their links by the same rules, in parts that fit the store's form-field limit.
  Each part finds the named links' keys by session, reads each link's newest row by version, and reads the committed transcript metadata and transcript end (`transcriptTo`).
  After a generation whose writer kept its links, rejected links, transcript ends, waiting sessions' rows and claims, the writer reads only the sessions the change read names, the held ones, and those with a kept link that gained a claim, that it could not read, or whose stored span is out of the window while it knows no transcript end that decides it. Every other kept link stays while its stored span or its kept transcript end is in the window, and leaves when both are out. Past `memberKeyedSessions` (6,000) sessions it reads every link.
  A claim adds evidence to a matching issue link. Which claim-linked sessions exist depends on the store's membership index.
  A date on a claim does not turn folder or parent evidence into a time allocation.
  The reader finds title and folder evidence from the session's own title and working directory, whatever kind the store names.
  A kind the store names that this version does not know becomes the evidence word `other`, so a new kind keeps its link instead of emptying its evidence.
  A row with claim periods is claim evidence even when its kind is empty, and such a row gets no unknown-kind word, so a claim stays its only evidence.
  A kind this version does not know is a tie of its own, so the link belongs for the session's whole observed span.
  A link belongs during its claim periods only when a claim is its only evidence, and such a link with no stored period belongs from its recorded start to its recorded end.
  No live row is claim-only today, so a kind the store renames moves no hours yet.
  A membership row the reader cannot read at all is dropped and counted; the log names the count and the field the first row failed at, and the issue-link coverage names the count.
  A read that drops more than a thousand rows fails instead, because that is a change of the answer and not a bad row.
- Experiment membership uses the transcript path on the modern host and the working directory under the configured legacy root.
  The modern host, configured trial folder and experiment workspace sources apply the path and window rules to the newest surviving row of a committed batch.
  Each source takes only its own hosts' keys and applies the same rule to a named read and a whole-window read.
  Then the span view (`ACTIVITY_SPAN_VIEW`) adds each experiment pod session that carries an `experiment:` tag whose value matches the launcher's ID rule and that the transcript read did not name, as a member of the modern host with the evidence `experiment_tag`, no title and no role.
  Such a member has no transcript span, activity or intervals, so the writer gives it an observed span from its first call's start to its last call's end; every experiment count reads members through their observed spans.
  A session the transcript read names, as a member or as a note, keeps the transcript's answer; the writer also never adds a span row beside a transcript row it keeps.
  The span read is bounded by `start_time` to the window, in parts of at most six hours, and leaves out spans that reached the view at or after the observation.
  A read of what changed reads spans that started since half an hour before the previous observation, and the writer widens the span rows it kept.
  A span that arrives later, after a call longer than that or in an ingestion backlog, is found by the sweep: the first read of what changed after each whole hour also reads, for the rest of the window, the spans that arrived in the past hour of arrivals, which ends ten minutes before that whole hour. Each sweep query covers at most one hour of arrivals; after an outage the sweep reads one query for each hour it missed.
  The previous observation is the span frontier only when the previous generation's span read succeeded, as its span coverage line shows. After a refresh whose span read found no view, no read saw the spans that arrived since the last read that did, so the next read of what changed reads the spans of the whole window, in the same parts and with no sweep, and still keeps the span members earlier refreshes found.
  A member that only spans name is never held as missing: it leaves when no span read names it.
  The span count is always partial, since no source says through when the spans are complete. If the view is missing (ClickHouse 60 or 81, as after a store restore, which does not hold it), the read adds no member and the coverage says what the refresh kept: a read of what changed keeps the span members earlier refreshes found and leaves out new ones, and a whole read leaves out every span member. Any other failure fails the refresh.
- Activity counts assistant messages, compactions and tool starts in minute buckets.
  It keeps the first and last native event times in each session-minute so a display bucket can start between them.
  This preserves counts across each full minute but does not locate middle events in a sub-minute selection.
  It does not estimate activity from a session's lifetime.
- Interval reads preserve the original states and classifier labels.
  The current read returns whole-clock intervals from the latest result when it is successful.
  A read for an earlier certified revision selects that exact successful result where the store still has it.
  It reads the chosen version's intervals by its key, so the store reads no other stored version's array.
  They count stored interval tuples from the size subcolumn before loading full arrays.
  Each batch groups at most 64 session keys and 1,000,000 estimated tuples. A session larger than that budget is read alone.
  The reader returns each session's intervals together, because the store can interleave rows from the sessions in one batch.
  `events.session_batches` is ordered by host and batch. The store's projection `by_session` orders it by host, session and batch, so a read that names sessions takes only their granules; without it, the read scans its hosts' batches. ClickHouse evaluates a CTE again at each reference.
  The certification and recovery reads therefore name the session batches in one CTE that they read once.
  The recovery reads join it to the named hosts' loads.
  The certification read joins it only to the loads of those batches, by the loads' (host, batch) key, and reads the session batch rows to join by the same key.
  Both conditions sit on the join, so ClickHouse builds one set of the member batches for both, and the join's right side does not grow with the loads history when ClickHouse keeps the join order as written.
  That CTE never uses `DISTINCT`: from ClickHouse 26.12 a `DISTINCT` read is planned in the table's own order, which refuses the projection, so the recovery reads drop repeated rows with `GROUP BY`. `session-batches-projection.clickhouse.test.ts` checks in the server's query log that the certification and recovery reads take `by_session`.
  CI runs it on the store's release, ClickHouse 26.8.34.13 (`bun_test_projection_26_8`), and on the next one, 26.12.7.8 (`bun_test_projection_26_12`), and each target checks that its server runs the release it names.
  If the store refuses a batch for memory before returning any rows, the reader splits the session keys and tries each half.
  The writer's reader repeats a read the store's door refused (502, 503 or 504) or whose connection closed, if no row came back, after 5, 15, 30 and 60 seconds.
  When the last try fails that way, the reader throws `StoreUnavailableError`, which a request answers with 503 `unavailable` and `Retry-After: 2`; the error's `cause` keeps the store's own failure.
  A refusal on one session, a partial response, or another error fails the refresh and keeps the last good generation.
  The reader asks the store to send an answer only after its query ends (`wait_end_of_query`), so a query that fails after many rows answers with an error status before any row, and the login throws on every overflow, so the store never returns part of an answer as a success.
  An answer counts as whole only when its rows match the server's count in `X-ClickHouse-Summary` (`result_rows`).
  ClickHouse 26.8 sends the count even for an empty answer, and `wait_end_of_query` makes the count final before the first row.
  A missing, invalid or mismatched count fails as `StoreIncompleteError`.
  Exception text that appears in the body fails as invalid JSON, and a connection closed before the last chunk fails too.
  A missing or mismatched count does not trigger a retry, and a recovery read defers the affected sessions.
- Markers use Dispatch receipts, recorded stage visits, pull request milestones and native compactions.
  If Dispatch repeats an event identity, the marker uses the latest receipt within the observation cut.
  Only transcript compactions carry a host and session; issue-level markers make no session attribution.
  The reader marks each compaction on every issue whose membership links its session.

The event window is `[from,to)`.
Each incremental read whose lower bound is a store stamp (a load time, a Dispatch write time, a link version, an invalidation or epoch time) starts `storeVisibilityMarginMs` (15 minutes) before the previous cut.
Rows read again replace the same keys.
A change of a project's or repository's visibility writes no row, and the store's `_public` views apply it at read time, so an incremental read cannot see it.
The project visibility read (`visibleProjects`) looks up the saved issue for each kept project and one issue for each new project in `events.issue_lives_public`. For a kept project whose issue disappears, a second query searches only that project for another public issue. `visibleRepositories` names, of the given repositories, those with a workflow run in `events.ci_runs_public`.
The core writer reuses its Dispatch rows while the same projects remain visible with the same saved issues. A replacement issue or a changed project set triggers a full Dispatch read.
The store gives no upper bound on how long a write can take to become visible on the reading replica.
The session-change read names each session with a write since then and has no upper bound: batches loaded or still loading, non-usage resets in those batches, invalidations, and links written in any state.
A write after the observation that the refresh's reads see is named too, so a classifier answer it uncertifies is read again.
Reset and invalidation records also identify sessions whose previously stored rows can disappear.
The writer replaces affected session rows rather than adding counts to the prior generation.
The classifier can finish after the transcript import checkpoint advances, so the writer keeps a separate checkpoint for revisions.
When it can continue from its kept answers, it reads only the members named by the session-change read, members the classifier change read names, and members with no kept answer.
The classifier change read runs just before the revision read and names batches loaded, still loading or invalidated since the previous observation less the margin, and sessions with a result of a run the replica may have shown after the previous read, with that run, which is read only when it is newer than the kept answer.
A run's cut (the load and invalidation blocks it covers) never moves back as the run number grows, so that read finds the newest run, at or below the newest kept one, whose cut is older than the cut the classifier had taken by the margin's bound; that run started before the bound, and the classifier runs one at a time, so every earlier run ended before it, and the read names that run and every later one.
The epoch read and that run read each answer exactly one row; any other answer fails the read.
These reads name up to 2,048 sessions per statement.
The writer reads every member on the first refresh, after a classifier epoch changes, when the classifier change read finds no run that old within `revisionFloorRuns` runs, or when it cannot continue from the kept revision answers.
That read uses parts of 32,768 consecutive member keys, with the first and last `(host, session_id)` of each part bounding every scanned table.
When the store stops a part at its time or memory limit, the reader divides it until it reaches the 2,048-member range threshold and retries the smaller reads.
It reports the sessions a smallest part still cannot read in `UnreadSessionsError`.
When a new certificate is pending, the writer keeps the work measured under the earlier certificate through its own frontier.
It uses saved sums when the earlier intervals are unavailable in the store.
To find earlier work that a new input may change, it reads non-usage resets, invalidations, and newly loaded calls that started before the frontier.
An earlier call row can disappear during a merge, so the writer treats these calls as affected even when it cannot read the predecessor.
A transcript host without a held load certifies imports through its last committed load, even if the selected window ends later.
The host interval receipt reports the earlier of its last observed load and the published classifier cut.
The source reads held loads and imports and invalidations above the published global cuts per host.
It does not read the store's lag view, whose global aggregation exceeds the per-query memory cap.
Each receipt adds its own member sessions with activity in the window whose work is not counted, by cause.
That host boundary is complete only without held loads, such sessions, and inputs above the cut.
Work time uses per-session interval certification, not the host interval receipt.
At least one committed load for the session must predate the generation observation. Block zero is valid.
Its newest classifier revision must be successful, use the active epoch, and cover its latest committed load block and any invalidation block.
An input above a published cut can invalidate a session's certificate before the classifier reads it.
Each interval identifies the exact classifier revision it came from; a certificate for a different revision cannot cover that session.
An uncertified part of the window is unknown. The receipt identifies earlier work that a reset, invalidation or revised call may change.
These frontiers certify the imports the store knows about, not that every native transcript has arrived.
The generation observation bounds committed transcript imports and public Dispatch receipts.
Issue link updates, classifier rows and lag, stage visits, and pull request milestones reflect the store's current rows at refresh time.
The transcript metadata used to derive title and folder evidence for an issue link comes from a committed session row.
Dispatch, membership, stage and pull request receipts report the observation without claiming completeness.

### Session rows at the cut

A present `transcripts.sessions` row from a batch committed before the observation proves that the session existed at the cut.
`events.session_batches` records touches by session and batch and helps detect a replaced session row.
A committed touch alone gives no proof of existence, membership or visibility.
The read compares the newest surviving committed session row, the latest committed touch, and the presence of rows from batches outside the cut.

- **Exact.** The newest surviving committed row agrees with the latest committed touch, or no row outside the cut is present.
- **Approximate.** A committed row and a row outside the cut are present, but the newest committed row does not match the latest committed touch.
  Membership and visibility use the surviving committed metadata.
  When both endpoints are recorded, the reader clips them to the cut and returns the span if it overlaps the window.
- **Replaced.** A committed touch exists and all surviving rows are outside the cut.
- **Rowless.** A committed touch exists and the store holds no session row for the key.

The last two states give unknown transcript values.
A refresh may keep an affected member's prior data, with the reason and its age.
When no prior data is available, coverage gives the unknown reason by host.
Timeline skills refuses a live subagent or workflow-session list when it cannot establish a required session row.
The writer combines the transcript span with activity points and measured intervals to place the session in time.

Transcript pages bind `(host, sessionId)`, the event window, the generation observation and the `(time, id)` cursor.
Transcript entry identifiers distinguish different native rows even when their sequence and timestamp match.
Identical rows with the same native identity collapse across repeat imports, before page limits apply.
A later message append does not invalidate an older page; the new batch is outside the observation cut.
The reader rejects a page after a transcript reset or invalidation, or while the host has a held load.
The store exposes only current tool-call versions, so an in-window call from a later batch also prevents the reader from certifying the older page.
The caller signal cancels the HTTP read and row iteration.
The reader caps each live query at the whole seconds left in its request deadline.
The store may continue an aborted query until its execution limit if the deployed profile does not cancel on disconnect.

### Replica lag

The endpoint can direct separate HTTP statements to different ClickHouse replicas.
The commit in `transcripts.loads` can reach a replica before the session, message, tool, reset, usage or classifier data reaches it because the backing tables replicate separately.
Before reading the cut, the refresh samples `system.replicas` for the transcript, interval and grade tables.
It reads the replica log first, then checks for pending replication tasks, parts awaiting a check and reported lost parts.
The refresh reads `events.activity_replica_status_v1` for Dispatch, GitHub continuous integration, the issue timeline, Experiment tool days and session changes.
The lost-parts counter is cumulative, so a table that has reported a lost part remains held even after its replication queue drains.
A required table needs one status row per statement from a writable replica with a live Keeper session.
The reader requires the same backend identity on the status checks and successful store responses, including empty responses.
Refusal preserves the saved generation, its age and its change window.
Without a saved generation, the data is unavailable and the receipt gives the reason.

The Activity points read reaches `transcripts.tool_calls` through `transcripts.calls`, and the session reads use `transcripts.sessions`.
Experiment and Pulls history check their own backends before and after each part.
Timeline Skills checks the prompt table when the read includes offered skills.
When a source's replica status is unknown or unavailable, the receipt names the affected sources and gives the incomplete-results notice.
An ordinary read checkpoint can advance while status is unknown, with no verified replica stamp.
A later clean status sample alone cannot verify data kept from an earlier read.

The counters expose queued work and parts ClickHouse knows to check or has recorded as lost.
Each statement takes its own snapshot, and the counters give no inventory of the parts or rows expected for a particular committed batch.
A log pointer and maximum index of zero cannot distinguish an empty log from a first entry the replica has yet to pull.
The refresh treats that state as unknown when it sees no other evidence of lag.
Experiment reads tool days at the saved observation cut through the retained tool-day view.
If the retained tool-day status is unavailable, the history fill keeps the last good data and checkpoint.
The session-row states above account for rows that the store has since merged away.

### Cut guard

The cut guard (`cut-guard.ts`) checks each logical read that uses it at the read's observation.
Before the first statement on a host and after the last statement, it compares the host's loads committed before the cut.
A host with no such load, an open load or different committed loads between checks makes the whole read unproven.
For an open load alone the refresh reader can wait for it to commit, checking every five seconds at the same cut, up to three waits and at most until the cut is 30 minutes old or the reader is cancelled.
A session is unproven when a batch the cut did not commit holds a non-usage reset of its files or, for a read that depends on those rows, a newer row of the session or a row of one of its calls that started before the cut or has no start.
A reset deletes the earlier rows of its files from every table.
The guard reads the reset's own row, so a session batch index that has not named the reset's batch yet does not hide it, and a reset that left a file empty has its row too.
Such a call row either replaced a row the call had at the cut, also one a merge has since removed, or is the call's first row, written after the cut.
The store's rows do not tell which, so both refuse the session.
A row of a call that started at or after the cut replaces nothing the cut had.
A host that is only an issue link host has no session in the activity read, so the read publishes, and that host's coverage is unknown, never zero.

Run the focused transport controls from the repository root:

```sh
bun test packages/activity/server/sources/sources.test.ts
```

Run the SQL and loopback HTTP controls on a local `clickhouse` binary, with no store:

```sh
ACTIVITY_CLICKHOUSE_LOCAL=/path/to/clickhouse bun packages/activity/server/sources/sql-controls.ts
```

Without `ACTIVITY_CLICKHOUSE_LOCAL`, the controls run through a read-only `tq` login instead, which reaches a store.

The SQL controls replace the input relations with synthetic rows.
They execute the emitted queries without creating tables or returning production records.
The loopback HTTP controls run the writer's own reader against a local HTTP server, so the parameters the reader binds are the ones a real store receives.
The reads are of inline rows, so a read that the store's door refuses (502, 503 or 504) or holds past its timeout is tried again, at most three times in all.

Run the link control from the repository root with the same read-only login.
Supply a UTC cutoff, a project whose linked issues all have snapshots, and a different project with linked issues missing snapshots.

```sh
bun packages/activity/server/sources/sql-links-control.ts 2026-01-01T00:00:00Z STARLING WILLOW
```

Replace the fictional cutoff and project keys with values for your store.
The control compares exact issue, host, and session keys for each project and for all projects.
The 24-hour event window ends at the supplied cutoff.
The membership reference reads the live index at query time.
