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

`DISPATCH_O5B_REFERENCE_BOUND=<seconds>`, a whole number from 1 to 86400, is for the untimed reference pass alone.
It requires `DISPATCH_O5B_CHANGES` unset or empty; with a change on, the server's start fails.
Every search of the present then runs under that many seconds as its statement bound and its request deadline, in place of 15 seconds.
The rarest-words step of a broadened search (`searchRarestWords`, which runs only after a query matched nothing) keeps its own 15-second bound.

The INFO line `dispatch: O5 impact prototype enabled` gains `o5b_changes`: the changes on, sorted and comma-joined (`author,batch,count,filter` for `all`), or `none`.
In reference mode it also gains `o5b_reference_bound_s=<n>`.
An untagged build checks both variables the same way, but it runs O2's statements and writes no INFO line.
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

## The helper's commands

Run this helper only against the Job-owned restored measurement database, after the driver verifies its snapshot and before it times HTTP requests.
`DATABASE_URL` is the Job's administrative DSN; it is never a command-line argument or report field.
The measured server keeps its separate non-superuser reader role.

```sh
seedspeed-impact build --reader-role "$APP_ROLE"
seedspeed-impact probe-writes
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
The trigger is the prototype's upkeep for the isolation tests, not this issue's upkeep design, and its write cost is not measured.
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

The walk, count and final page share one repeatable-read transaction's live snapshot and one request deadline, at most the existing 15-second bound.
Cancellation is an error, never a successful partial exact answer.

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
```

The threshold tests compare against exhaustive scoring of the same float8 postings, not the main `ts_rank_cd` oracle.
Their controls include a balanced winner missed by an unsafe stop, a summation-order reversal that changes the top result, live score ties, a hidden crowd, an actual 5000-to-5001 path switch, author-only rows, exact phrase/minus checks, capped counts and rollback DML of every kind.

The `TestImpactO5b...` tests run under the same two `-run '^TestImpact'` commands.
On those fixtures and controls, and on a narrow status and time filter, each change alone and all four together answer as O5 does, and the batch change's walks equal O5's walks.
They also check that with no change on the runtime sends O5's statements as O5's builders make them, that `store.ImpactSchema` is the text of `aca2a8e`, that an unknown change and a reference bound with a change on fail `api.NewDeps`, that a row made author-only after the build is found by `author` for its author alone, and that after inserts, updates and deletes through `search_items` the upkept postings equal a fresh build's.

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
