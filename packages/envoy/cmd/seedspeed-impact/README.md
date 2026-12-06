# Seeded impact measurement prototype

`seedspeed-impact` builds the static O5 postings used by this export's present-search HTTP handler.
It chooses no production scorer and implements no online posting-maintenance worker.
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

Run this helper only against the Job-owned restored measurement database, after the driver verifies its snapshot and before it times HTTP requests.
`DATABASE_URL` is the Job's administrative DSN; it is never a command-line argument or report field.
The measured server keeps its separate non-superuser reader role.

```sh
seedspeed-impact build --reader-role "$APP_ROLE"
seedspeed-impact probe-writes
```

`build` accepts only an existing role spelled with 1–63 ASCII letters, digits or underscores, starting with a letter or underscore.
It atomically replaces only `public.o5_impact_postings` and creates or replaces its own `o5_impact`, `o5_lexemes`, `o5_score` and `o5_refresh` functions.
It adds no migration and changes no canonical source row.
It grants the reader role SELECT on the prototype table and EXECUTE on the three read functions.
The write function runs with the caller's privileges, not its owner's privileges.
The reader role receives no posting-write grant.

On success each command prints exactly one JSON object to stdout.
Both commands exit nonzero on failure and print no success report.

`build` reports actual row counts and PostgreSQL relation sizes, plus elapsed wall time through the build's commit:

```json
{"stage":"impact-built","rows":123,"source_items":10,"table_bytes":8192,"index_bytes":32768,"elapsed_ms":42.5}
```

The numbers above illustrate the shape; they are not measurements.
`source_items` includes every restored search item, including items excluded from postings.
`table_bytes` is `pg_table_size`, including TOAST and relation auxiliary storage; `index_bytes` is `pg_indexes_size` over both indexes.
The build duration includes DDL, refresh DML, index creation, ANALYZE, measurement reads and commit, but not the subsequent reader grants.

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

The postings remain static after the Job builds them.
Live visibility revocations are enforced at read time, but a later public text write does not refresh its postings.
The full dynamic hidden-rows qualification has observer controls that add public items after setup; this static prototype does not claim that qualification or D1 qualification.
A full option must implement online posting upkeep and pass that qualification separately.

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

Each marker is the statement's first line, and each full token ends in ` */`, so no marker matches another as a prefix.
A statement log of an untimed request (`log_statement = all` with unlimited parameter logging) therefore attributes every executed O5 statement, with its actual bound arguments, by marker, backend pid and order.
A visible count of 0 skips every branch statement, and `page` still runs.
Otherwise a one-word query, and a multiword query whose rarest positive word's capped count exceeds 5000, take the posting branch, which emits `author-gin`, `projects`, then `posting` and `query-best` statements.
A query with no positive word, and a multiword query at or below the cutover, take the GIN branch, which emits one `gin` statement and neither `posting` nor `query-best`.
A query the first run matches nothing for runs the whole sequence again for its broadened words, after the request's existing `rarest_words` step.
The statements the surrounding `runSearch` machinery issues carry no O5 marker.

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
