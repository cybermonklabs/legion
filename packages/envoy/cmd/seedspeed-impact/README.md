# Seeded impact measurement prototype

`seedspeed-impact` builds the O5 postings used by this export's present-search HTTP handler, and then O5b's extra objects beside them.
It chooses no production scorer.
Its only posting upkeep is O5b's trigger on `search_items` (see "O5b's objects" below).
Search at a past time and the related-item check retain their existing statements and scorers.

## Scorer mode

A Dispatch server runs O5 only in a binary built with the `seedspeedimpact` build tag:

```sh
go build -tags seedspeedimpact -o "$OUT/dispatch-o5" ./cmd/dispatch
```

The tag sets a constant (`api/search_impact_mode_on.go`), which `register` copies once into the server, so the mode cannot change while the server runs.
No environment variable or setting selects it.
An untagged build (`api/search_impact_mode_off.go`) runs O2's statements exactly as before, with or without the prototype's schema in its database.
`go version -m <binary>` names the tag (`-tags=seedspeedimpact`) of a tagged build.

A tagged server writes one INFO line when it is constructed, with message `dispatch: O5 impact prototype enabled` and attributes `scorer=seedspeed-impact-o5` and `build_tag=seedspeedimpact`.
A measurement labels a run O5 only when its server wrote that line.
A tagged server whose database lacks the prototype's functions fails each search of the present (SQLSTATE 42883, answered 500); it never falls back to O2.
A test selects its server's mode itself (`testServerOptions.impactSearch`), whatever the build.
`seedspeed-impact` itself needs no tag.

## O5b: four changes, each switched on alone

O5b is O5 with four changes that a run can turn on one at a time.
The same tagged binary runs O5 and O5b.
With no change on, it runs O5's statements exactly: the same SQL text, the same arguments, in the same order.

`DISPATCH_O5B_CHANGES` selects the changes.
The server reads it once, when it builds its dependencies (`api.NewDeps`), and keeps it for its life.
Unset or empty means no change.
Otherwise it is a comma list of `count`, `author`, `batch`, `filter` or `all`.
Any other token, an empty one included, fails the server's start.

An O5b-only run uses `--o5b-commit` without `--o5c-commit`.
`DISPATCH_O5B_REFERENCE_BOUND=<seconds>` sets that cohort's finite reference bound, in whole seconds from 1 to 86400.
Every search of the present then runs under that many seconds as its statement bound and its request deadline, in place of 15 seconds.
`DISPATCH_O5B_REFERENCE_BOUND=unbounded` selects the O5c cohort's untimed zero-change O5 reference.
It sets PostgreSQL's transaction-local `statement_timeout` to literal `0` and adds no request-context deadline.
It preserves the caller's cancellation and the enclosing process or Job lifetime.
Either reference setting requires `DISPATCH_O5B_CHANGES` and `DISPATCH_O5C_CHANGES` unset or empty, or the server's start fails.
The unbounded reference's search also refuses an inconsistent setting before it sends SQL.
`store.StatementTimeoutSetting(0)` still means 1 ms and is not used to disable the timeout.
The rarest-words step of a broadened search (`searchRarestWords`, which runs only after a query matched nothing) keeps its own 15-second bound.

The INFO line `dispatch: O5 impact prototype enabled` gains `o5b_changes`: the changes on, sorted and comma-joined (`author,batch,count,filter` for `all`), or `none`.
A finite reference also names `o5b_reference_bound_s=<n>`.
An unbounded reference instead names `o5b_reference_bound=unbounded` with no numeric deadline.
An unset reference setting names neither attribute.
An untagged build checks these settings too, but runs O2's statements and writes no INFO line.
A test sets its server's changes itself (`server.o5b`) before its first request.

Each change keeps O5's answer: the ids, their order, `total`, `reachable` and `total_capped`.

- **count.**
  For a query whose every match must hold each of its positive words (no OR), the count walks one word's postings in `o5_impact_ordered` key order, list after list for each project and ranked kind, and checks each walked row with O5's own arms, filters, live joins and visibility.
  It stops in the statement that reaches the 10,001st visible match: the first statement reads at most 10,001 postings, and each later one at most the larger of what the count still needs and twice the limit before it, so a request runs a few such statements at most.
  The first statement also reads, once, the rows no posting list holds: rows with no project, rows with a project that are author-only now, and rows of `o5b_unposted` that are neither.
  With the walked rows, these are every row of `search_items` that can hold the word, each once, so the count is O5's.
  A query of several words reads O5's own `rarest` counts first, not after the count; where its rarest word has at most 5,000 GIN matches it keeps O5's count, which GIN reads at once for so rare a word.
- **author.**
  The author-only leg reads the rows with no project (through `o5b_search_items_no_project`) and the rows whose node is author-only now (through `graph_nodes_author_only` and `o5b_search_items_node`), instead of every GIN match of the query.
  These are exactly the rows of O5's `impactAuthorSource`, read from live state, so a row made author-only after the build is found for its author.
  The leg then runs O5's arms, visibility and order unchanged.
- **batch.**
  O5's walks, one per readable project and ranked kind, run side by side, one round at a time.
  In a round, every posting read the walks' passes need goes in one `posting-batch` statement, and every walk's ids go in one `query-best-batch` statement, which ranks each walk's rows apart.
  Each walk keeps O5's lists, round-robin passes, threshold and strict stop, so it reads the same postings and keeps the same best rows as O5's walk; only the number of statements changes.
- **filter.**
  For a set `status`, `updated_since` or `until`, the change first counts the rows of the ranked kinds that pass the filter, at most 5,001 of each kind: by time first, through `o5b_issues_updated`, `o5b_search_items_written` and the `o5b_*_written` indexes in each kind's written-time order, and then by status, through `o5b_issues_status` and each kind's issue-key index.
  Where at most 5,000 rows pass, it counts and ranks those rows alone, with O5's arms; every visible match the filter passes is one of them, so the count is O5's.
  On O5's posting branch it ranks only the rows O5's author leg or walks can reach (no project, author-only now, or a posting of a query word in a readable project), so each kind's best rows are O5's.
  Above 5,000 the request runs the other changes' path.

These cases stay on O5's path:

- The count change keeps O5's count for a query with an OR, with no positive word, or with an operator or modifier other than `&`, `!` and the phrase operators in its tsquery, and for a query of several words whose rarest word has at most 5,000 GIN matches.
- The filter change leaves a request with no status or time filter, or with more than 5,000 rows passing every filter it tried, to the other changes.
- The author and batch changes have no such case.

## O5c: merged walks and a rarest-word driver

`DISPATCH_O5C_CHANGES` is a comma list of `walk`, `driver`, `count` or `all`.
Unset or empty leaves O5 and O5b unchanged.
When O5c is on, its base is O5b with `author` and `filter` on and `batch` and `count` off.
`api.NewDeps` reads this once, refuses unknown tokens, and refuses both change variables set together.
The startup INFO line gains `o5c_changes`, sorted and comma-joined (`count,driver,walk` for `all`), or `none`.
An O5c server also names its effective O5b base as `o5b_changes=author,filter`.

The cohort driver's `--o5c-commit <full SHA>` starts the reference from that O5c child, not either frozen baseline.
It sets only `DISPATCH_O5B_REFERENCE_BOUND=unbounded` for the reference and requires startup proof of that mode, `o5b_changes=none` and `o5c_changes=none`.
The driver adds no HTTP-client deadline to the reference requests and refuses any explicit `--o5b-reference-bound` with `--o5c-commit`, including the old default of 1800 seconds.
`run.json` names the child commit of the reference and of each O5c arm, but no build label.
`reference/index.json` names the reference's commit and build label.
`builds.json` names the build label of the reference and of each O5c arm, and ties the child's source archive to the binary hash they share.
An unfinished or invalid reference supplies no expected answer and no timed speed credit.
Timed O5, frozen O5b_all and every O5c arm retain 15 seconds.
The work-screen exporter runs its native uncapped count diagnostics before the timed cells, outside every timed search and outside the expected-answer reference.
Each exporter call keeps its own 1800-second statement bound and context deadline, and the driver ends a call's process after 1920 seconds.
The O5c forecast keeps the measured reference-window estimate, but records no finite reference-phase or total ceiling.
`forecast-o5c --job-bound <seconds>` compares the whole estimate plus its margin (`--margin`, 0.25 by default) with the Job's actual bound.
The Job bound defaults to 86400 seconds and cannot exceed that value.
An estimate that fits is not a completion guarantee.

- **walk:** one score-ordered walk per kind merges each positive word's lists across the readable projects.
  A round reads the next 128 postings of each merged word/kind list, and one check statement checks the candidates of every kind.
  The unseen-score bound is the sum of the merged frontiers, in the scorer's lexeme order.

- **driver:** a conjunction walks only its rarest required positive word.
  Exact postings counts over the readable projects and requested kinds choose that word, not its position in C order; equal counts choose the first word in C order.
  The statement also reads each other word's greatest impact per kind.
  A one-positive-word query skips this aggregate: there is no driver choice or other-word maximum to discover.
  The unseen-score bound substitutes the driver frontier for that word's greatest impact and adds the other words' greatest impacts, in the scorer's lexeme order.
  This driver walk is merged across projects even when `walk` is off.
  It also handles conjunctions below O5's GIN cutover; it keeps O5's treatment of rows outside the posting lists on that branch.
  Driver selection and its cached counts remain over readable projects.
  If the GIN-compatible walk also reaches stored projects outside that cache, it extends a copy of the non-driver maxima with the first ordered posting per extra project, word and requested kind, without counting those lists.
  A row stored in an unreadable project can be visible through its moved live issue, so those extra maxima are required for a safe bound.

- **count:** one lazy statement walks that same driver word's postings and checks every candidate's complete match, filters, visibility and live access.
  It stops at the 10,001st visible row, rather than at the end of a bitmap or a fixed batch.
  It reads O5b's disjoint outside-list source once: no-project rows, rows author-only now, and the remaining unposted rows.
  The independent own-key arm is counted once.
  The count walks every stored project in the request's scope, then checks the live issue's access, so a stale stored project cannot grant access after an issue moves.

The new check statement keeps every kind's match and predicates but computes no `o5_score`.
It joins each candidate to `search_items` by primary key behind `OFFSET 0`, so the planner cannot replace that lookup with a full-word GIN bitmap.
It reads an issue-owned item's project directly from the joined live issue.
Rows without an issue keep the existing project/document/conversation access rule.
The author leg still computes author-only scores on demand; the posting check excludes those rows even for their author.

Primary-key lookups read the other positive and negated lexemes; the driver impact already returned by `drive` is reused.
With one positive word and no negated word, the driver path needs no lookup statement.
Positive stored impacts, including zeros for absent terms, are added left to right in C lexeme order.
The complete tsquery is still checked: finding a negated phrase's words alone does not decide whether their positions exclude the row.
Both bounds stop strictly below the 100th visible score.
The complete candidate group tied at that score is checked together, including hidden rows, before the unchanged page statement applies PostgreSQL's recency/id ordering and depth cut.
The walker drops retained rows below a rising cutoff, but keeps the complete boundary group; a large tied group can therefore require a large read.

O5b's filter-first path runs before these walks.
With no required positive word, an OR, or a tsquery modifier that `o5bEveryWordRequired` refuses, the driver is not used and the count is O5's own count.
Without `driver`, a multiword query at O5's GIN cutover still takes O5's GIN ranking path.
Without `walk` or an applicable `driver`, ranking retains O5's project/kind walks.
No O5 statement, O5b switch behavior or `store.ImpactSchema` changes.

### O5c request counters

Only a noted O5c search adds these fields to the existing `dispatch: request` INFO line; O5, O5b and unrelated requests add none.
The API notes work on return, including error/timeout, and a broadened run adds its work to the same request.
Both search handlers initialize a noted zero before authentication and validation, so a stop-word answer or a handler error has the same fields.
Middleware refusals that never reach these handlers retain their old output: they ran no O5c work and are not benchmark answers.
The recorder copies typed values under its mutex; there is no generic attribute hook or per-posting logging.
Zero values and false fallback are emitted.

| Attribute | What it counts |
| --- | --- |
| `o5c_changes` | The sorted set for the request |
| `o5c_postings_read` | Rows returned by the drive statement's index seeks, before the per-kind merge cuts to 128; not the terms aggregate or count statement |
| `o5c_lookups` | Completed primary-key probes returned by `lookup`, including absent keys but not the carried driver impact |
| `o5c_rows_checked` | Input candidate rows of `check` and `tied`, including rejected rows and a tied row checked again |
| `o5c_rounds` | Ranking rounds, shared across active kinds |
| `o5c_statements` | O5c terms, drive, lookup, check, tied and count statements sent; retained O5/O5b statements are not included |
| `o5c_tied_group` | Sum over kinds of the full candidate groups tied at the 100th visible score, including hidden rows; zero for a kind with fewer than 100 visible rows |
| `o5c_count_rows_checked` | Candidates examined by the native count, including rejected and outside-list rows; no fallback/filter count rows |
| `o5c_count_fallback` | True if this request took O5's own count; false for the native count or O5b filter-first count |

For cost per lookup, divide `lookup` time by `o5c_lookups`.
For cost per row, divide the combined `check` and `tied` time by `o5c_rows_checked`.
Those two statements differ only in their marker, so `pg_stat_statements` can combine their query ids; a duration-logged trace can distinguish their individual executions.
Keep terms preparation time separate: it reads exact posting counts and, when the walk needs extra stored projects, index-ordered maxima without recounting those projects.

## The helper's commands

Run this helper only against the Job-owned restored measurement database, after the driver verifies its snapshot and before it times HTTP requests.
`DATABASE_URL` is the Job's administrative DSN; it is never a command-line argument or report field.
The measured server keeps its separate non-superuser reader role.

```sh
seedspeed-impact build --reader-role "$APP_ROLE"
seedspeed-impact probe-writes
seedspeed-impact probe-writes --with-trigger
```

`build` accepts only an existing role spelled with 1–63 ASCII letters, digits or underscores, starting with a letter or underscore.
Its first transaction is O5's build, unchanged (`store.ImpactSchema`): it atomically replaces only `public.o5_impact_postings` and creates or replaces its own `o5_impact`, `o5_lexemes`, `o5_score` and `o5_refresh` functions.
Neither of its transactions adds a migration or changes a canonical source row.
It grants the reader role SELECT on the prototype table and EXECUTE on the three read functions.
The write function runs with the caller's privileges, not its owner's privileges.
The reader role receives no posting-write grant.

### O5b's objects

Once O5's build has committed, `build` creates O5b's objects (`store.ImpactO5bSchema`) in a second transaction, which holds `search_items` against writes until it commits.
Nothing may write `search_items` between the two commits, so the Job runs `build` before it starts a server.
Every object is named `o5b_*`; none changes an O5 object.

- `o5b_unposted (kind, item)` lists every `search_items` row with no posting: a row with no project, a row whose node was author-only when its postings were written, and a row with no lexeme. The count change reads it. The reader role gets SELECT on it.
- `o5b_postings_upkeep` is an `after insert or update or delete` row trigger on `search_items`. It runs O5's own `o5_refresh` for the written row, in the transaction that writes `search_items`, and keeps that row's `o5b_unposted` entry. A row that is author-only or has no project gets no posting, exactly as O5's build leaves it. An update that changes a row's kind or id refreshes the old key too, and a change of project moves the row's postings.
- `o5b_postings_truncate` is an `after truncate` statement trigger on `search_items` that empties `o5_impact_postings` and `o5b_unposted`.
- `o5b_search_items_node (node_kind, node_id)` and `o5b_search_items_no_project (kind, id) where project_key is null` serve the author change.
- `o5b_search_items_written (written_at)`, `o5b_issues_updated (updated_at)`, `o5b_issues_status (status)`, `o5b_comments_written`, `o5b_asks_written` and `o5b_messages_written` (each on `coalesce(edited_at, created_at)`) and `o5b_comments_issue (issue_key)` serve the filter change.

Both trigger functions run as the role that ran `build`, so the reader role gets no posting-write grant.
The trigger is the prototype's upkeep for the isolation tests, not this issue's upkeep design.
The `probe-writes --with-trigger` command measures its write cost separately.
A change of `graph_nodes.visibility` alone writes no `search_items` row, so it moves no posting; every read checks the live visibility, as O5's reads do.
O5's statements test each filter inside an OR over a column of their materialized `q`, which an index cannot serve, so the filter indexes are not expected to change O5's plans; O5's EXPLAIN plans on this database show whether one did.

On success each command prints exactly one JSON object to stdout.
Both commands exit nonzero on failure and print no success report.

`build` reports actual row counts and PostgreSQL relation sizes, plus elapsed wall time through the build's commit, and O5b's extras apart under `o5b_extra`:

```json
{"stage":"impact-built","rows":123,"source_items":10,"table_bytes":8192,"index_bytes":32768,"elapsed_ms":42.5,
 "o5b_extra":{"objects":[{"name":"o5b_unposted","kind":"table","table":"o5b_unposted","bytes":8192},
  {"name":"o5b_unposted_pkey","kind":"index","table":"o5b_unposted","bytes":16384}],
  "triggers":["o5b_postings_upkeep","o5b_postings_truncate"],"functions":["o5b_postings_upkeep","o5b_postings_truncate"],
  "unposted_rows":2,"elapsed_ms":12.5}}
```

The numbers above illustrate the shape; they are not measurements, and a real report lists all eleven O5b relations in `objects`.
`source_items` includes every restored search item, including items excluded from postings.
`table_bytes` is `pg_table_size`, including TOAST and relation auxiliary storage; `index_bytes` is `pg_indexes_size` over both indexes.
The build duration includes DDL, refresh DML, index creation, ANALYZE, measurement reads and commit, but not the subsequent reader grants.
`elapsed_ms` is O5's build alone, as before.
`o5b_extra.elapsed_ms` is the extras' own transaction, through its commit; each object's `bytes` is `pg_table_size` for the table and `pg_relation_size` for an index; `unposted_rows` is the rows `o5b_unposted` holds.

`probe-writes` refreshes one deterministically selected sample per searched kind: the lowest-id public item of the kind with at least two lexemes.
That item is not a representative or typical item of its kind, and the report says so in `sample`.
It removes the vector's first lexeme and adds two probe lexemes to the refresh input, without changing the source vector or source text.
It executes the same refresh DML as the full build, measures actual inserted, updated and deleted posting rows, then rolls back the entire transaction before reporting.
`lexemes` is the selected item's distinct lexeme count before the change:

```json
{"stage":"impact-write-probes","rollback":true,"source_text_changed":false,"sample":"deterministic: the lowest-id public item of each kind with at least two lexemes; not representative or typical","kinds":{"issue":{"kind":"issue","item":"MEAS-1","lexemes":4,"inserted":2,"updated":3,"deleted":1,"elapsed_ms":0.8},"document":{"kind":"document","item":"<id>","lexemes":4,"inserted":2,"updated":3,"deleted":1,"elapsed_ms":0.8},"comment":{"kind":"comment","item":"<id>","lexemes":4,"inserted":2,"updated":3,"deleted":1,"elapsed_ms":0.8},"ask":{"kind":"ask","item":"<id>","lexemes":4,"inserted":2,"updated":3,"deleted":1,"elapsed_ms":0.8},"message":{"kind":"message","item":"<id>","lexemes":4,"inserted":2,"updated":3,"deleted":1,"elapsed_ms":0.8}}}
```

These example values are also illustrative.
A kind with no such item is an error, not a silently omitted probe.
These are rollback posting-refresh measurements, not production write-path measurements or evidence of online upkeep.

`probe-writes --with-trigger` calls `store.ProbeImpactTriggerWrites`.
It refuses a missing or disabled `o5b_postings_upkeep` trigger, changes the same deterministic samples' vectors through `search_items`, and measures the UPDATE plus its trigger per kind.
A before/after posting comparison measures inserted, updated and deleted rows outside that timing.
It rolls back the source vectors, postings and unposted entries before reporting.
Its report keeps the per-kind `kinds` map and adds `trigger=o5b_postings_upkeep` and `source_vector_changed=true`, with `stage=impact-trigger-write-probes`, `rollback=true` and `source_text_changed=false`.
This measures prototype trigger upkeep, not a proposed production upkeep protocol.
Ordinary `probe-writes` remains O5's direct-refresh probe with its original report.


## Retrieval and exactness

Only items with a project whose graph node is not author-only enter postings.
The ordered btree is `(lexeme, project_key, kind, impact DESC, item)`.
The primary key `(kind, item, lexeme)` supplies exact random-access impacts.
One float8 saturation function computes every built term and every on-demand author-only term.
Both retrieval paths add terms left to right in C-sorted positive lexeme order, including the same zero terms.

A one-word query walks ordered postings for each project and kind.
A multiword query uses GIN exactly when the rarest positive word's GIN count, capped at 5001, is at most 5000.
That path-selection count may include unreadable items; it never supplies the answer count.
Other multiword queries use round-robin sorted access and random-access scoring.
The stop is strict: the ordered sum of all list frontiers must be below the worst retained score.
Equality continues the walk so live recency and id can decide every score-boundary tie.
Batch-local deduplication and bounded top-100 sets avoid retaining a corpus-sized visited-id set or sorting the whole corpus in the server process.

All candidate paths reuse the search arms' existing live joins, filters, project-access rules and visibility predicates before their depth is counted.
Every candidate must match the complete PostgreSQL tsquery, including phrase positions, exclusions and OR.
Author-only items use the live GIN arm and on-demand saturation for their author alone.
Items without a project also retain a live GIN arm because they cannot enter project postings.
Explicit issue keys, fusion, issue placement, offset/limit and count response fields keep the existing search machinery.
The count reads at most 10001 visible matches and includes the usual key and placement behavior.
Meaning-only matches are counted once, even when the keyword match falls below candidate depth.

In timed arms, the walk, count and final page share one repeatable-read transaction's live snapshot and one request deadline, at most the existing 15-second bound.
Cancellation is an error, never a successful partial exact answer.

The O5c native equality tests have one test-only exception for the expected answer, not for a candidate or a regular server call.
`impactO5cAnswer` first runs the zero-change O5 control with the normal 15-second bound.
Only a search-timeout error permits one further execution of O5's own statements with `statement_timeout = 0` and no added request deadline.
That reference runs `readImpactSearch`, the pipeline the bounded path runs, with the same repeatable-read live snapshot semantics.
It keeps the test context's cancellation and the native Job's bound, and runs outside the candidate's timed assertion.
Any reference error fails the step; an unfinished control leaves the step unmet, never an empty or partial expected answer.
Every O5c candidate setting keeps 15 seconds and is never retried after a timeout.
The test logs the bounded timeout and the actual untimed control elapsed time with the test name and query.
Only the untimed reference opens a traced pool on the same database, and it closes that pool when it returns; the original pool and every candidate remain unchanged.
For each executed `seedspeed-impact:<stage>` marker, it logs `ended` (every statement that ended, failed ones included), `elapsed_sum`, `elapsed_max`, `errors` (the failed subset) and `err` (the last error), without SQL text or arguments.
These are pgx/client statement spans, including preparation, row reading and scanning, not pure server execution durations.

O5's own build leaves the postings static; O5b's build adds the upkeep trigger above, so the postings and `o5b_unposted` follow every later write of `search_items`.
Live visibility revocations are enforced at read time.
The full dynamic hidden-rows qualification has observer controls that add public items after setup; this prototype does not claim that qualification or D1 qualification.
A full option must implement its own online posting upkeep and pass that qualification separately.

## Focused checks

Run builds and tests in the parent's dedicated native build Job, not the shared issue pod.
Use the parent's owned test database and sequential commands with `GOGC=25`, `-p 1`, and caches under its scratch directory.

```sh
go build -p 1 -o "$OUT/dispatch" ./cmd/dispatch
go build -p 1 -tags seedspeedimpact -o "$OUT/dispatch-o5" ./cmd/dispatch
go build -p 1 -o "$OUT/seedspeed-impact" ./cmd/seedspeed-impact
go vet -p 1 ./internal/dispatch/api ./internal/dispatch/store ./cmd/seedspeed-impact
go vet -p 1 -tags seedspeedimpact ./internal/dispatch/api
go test -p 1 -count=1 -parallel=2 -timeout 30m -v -run '^TestImpact' ./internal/dispatch/api
go test -p 1 -count=1 -parallel=2 -timeout 30m -v -run '^TestImpact' ./cmd/seedspeed-impact
go vet -p 1 ./internal/dispatch/accesslog
go test -race -p 1 -count=1 -timeout 10m -v -run '^TestImpactO5c' ./internal/dispatch/accesslog
```

The threshold tests compare against exhaustive scoring of the same float8 postings, not the main `ts_rank_cd` oracle.
Their controls include a balanced winner missed by an unsafe stop, a summation-order reversal that changes the top result, live score ties, a hidden crowd, an actual 5000-to-5001 path switch, author-only rows, exact phrase/minus checks, capped counts and rollback DML of every kind.

The `TestImpactO5b...` tests run under the same two `-run '^TestImpact'` commands.
On those fixtures and controls, and on a narrow status and time filter, each change alone and all four together answer as O5 does, and the batch change's walks equal O5's walks.
They also check that with no change on the runtime sends O5's statements as O5's builders make them, that `store.ImpactSchema` is the text of `aca2a8e`, that an unknown change and a reference bound with a change on fail `api.NewDeps`, that a row made author-only after the build is found by `author` for its author alone, and that after inserts, updates and deletes through `search_items` the upkept postings equal a fresh build's.

`TestImpactO5c...` adds each O5c setting to the answer checks, exact stored-impact scoring, rarest-word selection, native/uncapped counts, fallback request counters, cross-project threshold and ties, and trigger-on write probes.
`TestImpactO5cHiddenRows` reuses the same two carried hidden-row bodies as `TestImpactO5bHiddenRows`.
Each setting also runs hidden greatest-impact rows, 10,001 hidden rows first in key order, a hidden boundary tie, and an issue moved to an inaccessible project, with an after-index observer control for each.

The untimed reference rule above preserves the expected-answer checks without weakening a candidate's bound or changing any hidden-row fixture, assertion, observer control or step.

`TestImpactUnboundedReference...` checks explicit mode selection, conflict refusals, transaction-local timeout disabling, unchanged bounded candidates, no added context deadline and caller cancellation.

The four request-recorder race tests are `TestImpactO5cRequestCounters`, `TestImpactO5cZeroAndFailedRequestCounters`, `TestImpactO5cUnrelatedAndDetachedRequests` and `TestImpactO5cConcurrentRequestCounters`.
`TestImpactO5cEarlySearchResponsesNoteZeroCounters` checks stop-word and validation responses through both actual handlers, and checks that ordinary, O5 and O5b request lines keep their old output.
`TestImpactO5cGINDriverBoundsStoredProjectsAfterAnIssueMovesIn` keeps readable-project driver selection while a stale posting's unreadable stored project supplies a moved visible winner and boundary tie on O5's GIN branch.


## Component plan export

O5 is a multi-statement search.
`searchKinds(0).statements().keyword` is the unchanged O2 statement and must not be reported as an O5 plan.
An injected diagnostic adapter in `package api` can use the pure runtime builders in `internal/dispatch/api/search_impact_plan.go`.
No helper needs to run the common-word search to discover its SQL.

First resolve the request's parameters as the handler does, including its own keys, acting credential, viewer and filters.
`impactPrepareSQL` with `impactPrepareArguments(p)` returns the effective tsquery text and its ordered positive lexemes.
That scalar statement reads no corpus table.
Pass those two returned values to the pure constructor `r := impactReadForQuery(p, tsq, words)`.

The runtime components, the marker each executed statement opens with, and their exact argument builders are:

| Component name | Marker | SQL | Bound arguments | When |
| --- | --- | --- | --- | --- |
| `prepare-query` | `/* seedspeed-impact:prepare */` | `impactPrepareSQL` | `impactPrepareArguments(p)` | Every O5 run |
| `visible-count-cap10001` | `/* seedspeed-impact:count */` | `r.countStatement()` | `r.args` | Every O5 run |
| `positive-word-count-cap5001` | `/* seedspeed-impact:rarest */` | `r.rarestStatement()` | `append(append([]any(nil), r.args...), word)` | Once per positive word for multiword queries with a nonzero visible count |
| `gin-top100` | `/* seedspeed-impact:gin */` | `r.bestStatement(impactMarkGIN, "search_items s")` | `r.bestArguments()` | GIN branch |
| `author-gin-top100` | `/* seedspeed-impact:author-gin */` | `r.bestStatement(impactMarkAuthorGIN, impactAuthorSource)` | `r.bestArguments()` | Posting branch |
| `readable-projects` | `/* seedspeed-impact:projects */` | `r.projectsStatement()` | `r.args` | Posting branch |
| `ordered-posting-batch` | `/* seedspeed-impact:posting */` | `impactPostingsSQL` | `list.postingArguments(project, kind)` | Repeated per positive word, readable project and requested kind |
| `random-access-rank-batch` | `/* seedspeed-impact:query-best */` | `r.bestStatement(impactMarkQueryBest, impactBatchSource)` | `r.bestArguments(kind, ids)` | Repeated while walking posting batches |
| `fusion-placement-page` | `/* seedspeed-impact:page */` | First return from `impactPageStatement(p, selection, vector, identity, scope)` | Second return from the same call | Every O5 run |
| `o5b-count-walk` | `/* seedspeed-impact-o5b:count */` | `r.o5bCountStatement(first)` | `append(append([]any(nil), r.args...), word, projects, kinds, frontiers, lasts, take)` | `count` on and the count change applies; once or more per request, the first with `first` true |
| `o5b-count-projects` | `/* seedspeed-impact-o5b:count-projects */` | `o5bCountProjectsSQL` | `word` | Before the first count walk of a request that names no project |
| `o5b-author` | `/* seedspeed-impact-o5b:author */` | `r.o5bAuthorStatement()` | `r.bestArguments()` | `author` on, posting branch, in place of `author-gin` |
| `o5b-posting-batch` | `/* seedspeed-impact-o5b:posting-batch */` | `o5bPostingBatchSQL` | The arrays of each list's `postingArguments(project, kind)`: lexemes, projects, kinds, frontiers, last items | `batch` on, posting branch, in place of `posting`; as many times a round as the walks' passes need |
| `o5b-query-best-batch` | `/* seedspeed-impact-o5b:query-best-batch */` | `r.o5bQueryBestBatchStatement()` | `r.bestArguments(kinds, ids, walks)` | `batch` on, posting branch, in place of `query-best`; once a round |
| `o5b-filter-candidates` | `/* seedspeed-impact-o5b:filter-candidates */` | `r.o5bFilterCandidatesStatement(driver)` | `r.args` | `filter` on and a status or time filter set; once for each filter tried, time first |
| `o5b-filter-count` | `/* seedspeed-impact-o5b:filter-count */` | `r.o5bFilterCountStatement(driver)` | `r.args` | Filter path, in place of `count` |
| `o5b-filter-best` | `/* seedspeed-impact-o5b:filter-best */` | `r.o5bFilterBestStatement(driver, postings)` | `r.bestArguments()` on O5's GIN branch; `r.bestArguments(r.words, projects)` on its posting branch | Filter path with a nonzero count, in place of `gin`, or of `author-gin` and the walks |
| `o5c:terms` | `/* seedspeed-impact-o5c:terms */` | `o5cTermsSQL`; `o5cMaximaSQL` for extra walk projects | `[r.words, readable_projects]`; `[r.words, extra_projects, requested_kinds, driver_word]` for maxima | Exact readable-project driver counts and cached per-kind maxima; extra stored-project maxima use first ordered entries, not counts; skipped for one positive word |
| `o5c:drive` | `/* seedspeed-impact-o5c:drive */` | `o5cDriveSQL` | `[words, kinds, frontiers, last_items, projects, 128]` | One merged ranking read per round for every active word/kind list |
| `o5c:lookup` | `/* seedspeed-impact-o5c:lookup */` | `o5cLookupSQL` | `[kinds, ids, positive_then_negative_words, known_driver_or_empty, known_driver_impacts]` | Other stored impacts and absence checks for fresh candidates |
| `o5c:check` | `/* seedspeed-impact-o5c:check */` | `r.o5cCheckStatement(o5cMarkCheck)` | `r.bestArguments(kinds, ids, scores)` | One live check per ranking round |
| `o5c:count` | `/* seedspeed-impact-o5c:count */` | `r.o5cCountStatement()` | `append(slices.Clone(r.args), driver_word, scoped_projects)` | Native count switch with an applicable required word |
| `o5c:tied` | `/* seedspeed-impact-o5c:tied */` | `r.o5cCheckStatement(o5cMarkTied)` | `r.bestArguments(kinds, ids, scores)` | Whole boundary tied group before the final depth cut |
| `o5c:outside` | `/* seedspeed-impact-o5c:outside */` | `r.bestStatement(o5cMarkOutside, source)` | `r.bestArguments()` | Retained author/no-project leg; original GIN branch also includes public unposted rows |
| `o5c:outside-count` | `/* seedspeed-impact-o5c:outside-count */` | `r.o5cOutsideCountStatement()` | `r.args` | Untimed reference diagnostic only |

Each marker is the statement's first line, and each full token ends in ` */`, so no marker matches another as a prefix.
A statement log of an untimed request (`log_statement = all` with unlimited parameter logging) therefore attributes every executed O5 statement, with its actual bound arguments, by marker, backend pid and order.
A visible count of 0 skips every branch statement, and `page` still runs.
Otherwise a one-word query, and a multiword query whose rarest positive word's capped count exceeds 5000, take the posting branch, which emits `author-gin`, `projects`, then `posting` and `query-best` statements.
A query with no positive word, and a multiword query at or below the cutover, take the GIN branch, which emits one `gin` statement and neither `posting` nor `query-best`.
A query the first run matches nothing for runs the whole sequence again for its broadened words, after the request's existing `rarest_words` step.
The statements the surrounding `runSearch` machinery issues carry no O5 marker.

O5b's changes alter that sequence only where they are on.
With `filter` on and a status or time filter set, `filter-candidates` runs first; where it counts at most 5,000 rows, `filter-count`, O5's `rarest` (several words), O5's `projects` (posting branch) and `filter-best` replace every other branch statement.
With `count` on, a multiword query emits O5's `rarest` statements before the count; the count change then emits `count-projects` and one or more `count` walks, or O5's `count`.
With `author` on, `author` replaces `author-gin`; with `batch` on, `posting-batch` and `query-best-batch` replace `posting` and `query-best`.
Every other statement, `page` included, is O5's.

`r.args` is `[tsquery, project-or-projects, own_keys, status, author, since, until, credential-json, viewer-json]`.
`bestArguments` clears `own_keys` because the final page's independent key arm adds them.
The batch appends its kind at parameter 10 and its item-id array at parameter 11.
The ordered posting arguments are `[lexeme, project, kind, frontier-float8, last-item]`.
For a first batch use `list := impactList{word: word}`; its frontier is positive infinity.
For a continuation supply the actual or explicitly sampled `last`, `started` and word fields.

Transaction setup is `searchScanSettings(searchKeywordScan, bound)`, or `searchScanSettings(searchMeaningScan, bound)` for the combined tier, followed by `impactSnapshotSQL`.
The runtime sends the scan settings in one joined Exec and ends with ROLLBACK.
The meaning-scope decision remains `impactMeaningScope` in `search_impact.go` and `embeddingProjectKeysFilled` in `search.go`; its existing savepoint/progress-row statements are not an O2 ranking statement.
The surrounding request's key lookup, numnode check, optional broadening-word selection, post marks and display reads remain the existing `runSearch` machinery.

The final page's candidate arrays and visible count come from `impactSelection`.
A pure export cannot know a walk's eventual branch, cursors, candidate ids, scores or count without executing it.
If a diagnostic adapter supplies sample values, every plan record must identify those values as sampled component bindings, give their source, and not call them a captured execution trace.
The keyword tier supplies a nil vector; the combined tier supplies its real embedding, identity and selected meaning scope.
The public random-access lookup inside `o5_score` is the primary-key SELECT in `store.ImpactSchema`; an EXPLAIN of the enclosing PL/pgSQL call does not expose that nested plan.

For JSON reports, credential/viewer byte slices represent JSON rather than base64 values.
Positive infinity also needs an explicit float8 representation, such as a typed `"Infinity"` value, because JSON has no infinity number.
The adapter must restore those parameter types before binding an EXPLAIN.
Component records must include their source symbol, branch condition, exact SQL, typed arguments, binding provenance and scan settings.

### O5c exact reference export

An injected exporter in `package api` can use the native builders without running a timed search.
Its resolved `searchParameters` must have the same own keys, project scope, requested kinds, status/time/author filters, actor and viewer as the request.
For a server `s`, `pool := s.deps.Store.Pool` supports `pool.Begin(ctx)` and `pool.QueryRow(ctx, sql, args...).Scan(...)`.
Open a transaction, apply `impactSnapshotSQL`, and use `r, err := newImpactRead(ctx, tx, p)`.
That helper runs only `impactPrepareSQL` with `impactPrepareArguments(p)` and then calls the pure `impactReadForQuery(p, tsq, words)` constructor.

The following calls run outside timed searches on the same snapshot.
Each exporter call keeps the separate bounds described above:

```go
var fullVisible, outside int64
err = tx.QueryRow(ctx, r.o5cReferenceCountStatement(), r.args...).Scan(&fullVisible)
err = tx.QueryRow(ctx, r.o5cOutsideCountStatement(), r.args...).Scan(&outside)
projects, err := r.o5bReadableProjects(ctx, tx)
work := &o5cWork{}
terms, err := r.o5cTerms(ctx, tx, projects, work)
driver := terms[o5cRarest(terms)].word // only when r.words is nonempty and the guard passes
```

Check each error before the next call.
The first builder is O5's own count with only `limit 10001` removed, not an approximation of visibility.
The second counts the exact disjoint outside-list candidates in request scope and requested kinds, before match/access filtering.
That source includes newly author-only posted rows; counting `o5b_unposted` alone is insufficient.
Terms return exact counts, never capped, and choose the driver over readable projects and requested kinds.
For the count's work bound, count that driver's postings in the request's stored project scope without visibility filtering; the native count discovers those project keys through `r.o5bCountProjects(ctx, tx, driver)`.
The readable and stored scope project sets agree on the seeded public snapshot.
The reference helper statements do not change the server's fallback or switch settings.

