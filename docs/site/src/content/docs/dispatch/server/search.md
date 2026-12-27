---
title: Search
---
## Search

Remove ask blocks before `search_text` breaks underscore runs: removing them afterward can join runs that PostgreSQL rescans from each letter.
Outside quoted phrases, PostgreSQL reads `or` in any letter case as an operator; Dispatch reserves that reading for uppercase `OR` so prose questions do not become disjunctions.
Colon-bearing words and `--flags` are quoted before `websearch_to_tsquery` reads them so their punctuation does not split them or become an operator.
A condition that no text meets leaves an operator query with no match, although pasted bullets and flags often write one by accident, so a search of the present that finds nothing visible retries the positive words without the conditions.
Do not rely on broadening to search a single-dash flag: the excluded word is not one of the retry's ranking words.
The separate `/api/v1/search/results` path makes a build older than that route refuse a narrowed search rather than silently return unnarrowed results during a rolling release; a build that serves the route but predates the `kind` filter still drops `kind`.

Use `dispatch search: broadened read ended at its bound` warnings to count broadened reads that reach their bound.
Their search records do not distinguish that timed-out retry from a retry that found nothing.

Keep `searchPlanNeutral`'s null-test form where it wraps an access predicate: PostgreSQL prices a `coalesce` or a `case` there as passing half the rows, which can replace owner lookups by primary key with whole-table reads.
In the joined meaning statement, a project-label test on an ask window can make the planner reread windows for each candidate.
Test access there on the joined row, not on the owner's scan, so that the statement reads little more than it does without the tests.
Unjoined ask and message arms check a readable project label before fetching the owner so a restricted reader does not read an unreadable owner again.
Keep the issue-owner access check after `meaning_issue_nearest`: a vector's project label alone must not authorize an issue.
In a search of the present, the owner rule for projectless ask candidates stays outside the vector walk because its own reads can prevent use of `embeddings_cosine_ask_part`.
An unreadable projectless ask can therefore use a candidate place there without being returned.
Where a search at a past time applies the owner rule, it uses the session's ties and projects of today.
Its meaning ask arm reads the present document, which names the same session, because no write moves a document between a project and a session.
Project-scoped keyword scans rely on stored project labels, so a move of an item or its owner must queue each affected item in `search_items_queue` in the same transaction: searches of its new project miss an item until the worker relabels its row.
Use a post's own write time for `updated_since`: its issue's `updated_at` advances on events elsewhere on the issue.
The BM25 indexes share statistics across readable and unreadable projects, so filtering access does not isolate ranking from unreadable text.
Each kind's own index scores on that kind's statistics alone, so scores that must compare across kinds come from the indexes over every kind once those are built.
A row that the reader may not read never counts toward a kind's cut-off (`SearchKindDepth`), so the answer shows nothing of it.
It does count toward `searchBM25ConditionCandidateLimit`, which bounds the cost of the read and not its answer.
That limit is where production's reads stopped gaining: at a higher one, scoring the candidates took longer than the ordered scans.
Each scan tests a row's own project label before it looks up the row's owner, so a row of another project costs one comparison.

PostgreSQL holds at most 1,048,575 bytes of lexemes and positions in one vector.
Text with distinct words can reach that bound before it reaches the document-size limit.
`public.issues` reserves heap space with `fillfactor` so an update can keep its new row version on the old version's page.
The target guarantees no page's free space and does not repack existing pages.
A first update on a packed page can move the row and add GIN entries even when its search vector is unchanged.
With `fastupdate = off`, those entries go directly into the index.
A HOT update needs room on the old page and must not change a column used by a non-summarizing index, including an index expression or predicate.
Summarizing indexes such as BRIN are exempt from that indexed-column restriction, and a HOT update adds no GIN entry.

A comment or document meaning arm would have to scan its kind's vectors because no vector index that a search reads holds either kind.
At production scale, a scan of every project's vectors alone exceeds `api.SearchStatementBound`.

Inserting the fill's row in `search_items_fill` again with `done` false makes the next boot's fill of `search_items` write every item's row.
A `bm25` index's score is a float4, which for a row still in the index's memtable is computed from the exact document length, where a text score and a spilled row use a fieldnorm-rounded length, exact only through 40 tokens:
with an average length of 300 the two differ by about 1.3% at 95 tokens and 6% at 2,500 tokens, so a spill can move a row's rank without an edit.
Do not replace a missing search index with an unrestricted scan: reading a kind's newest rows can exceed the search bound at production scale.
The indexes of `search_items` build outside migrations because a production-sized build would hold readiness for many minutes.
pg_textsearch 1.5.1 holds interrupts during its serial heap scan, so a cancel or a terminate takes effect only when the scan ends.
A pod stopped during that scan can leave its backend finishing the index build.
Search readiness is cached after the fill and indexes become ready because that fill is not undone and those indexes are not dropped while the process serves.
The search-items fill starts a pass and each kind at one item because it has not measured those items' cost yet, and a worker batch waits behind its shared lock.

pg_textsearch 1.5.1 applies narrowing tests after its ranked scan, so a small project's search can walk postings from other projects before enough rows pass.
Per-kind indexes avoid walking other kinds' postings; an index over every kind is faster once the searched projects hold more than a small share of the rows (`searchBM25WideShare`).
The first read of a search with a condition, and each read of one filtered by status, author or time, uses each kind's own index whatever share its projects hold: a search with a condition took 4.8 s at the median over the wide index on production, against 1.9 s.
After repacking `search_items`, measure whether `searchBM25RescoreDepth` is still needed: the repack removes the HOT-chain defect that can corrupt multi-word index scores.
Rescoring cannot recover a candidate that an incorrect index score leaves outside the scan's limit.
On production, a rescore of the first 20 answered the reference top 10 in 516 of 519 lists, as a rescore of 50 did, and took 0.64 s at the median against 1.00 s; with no rescore, 513 lists were right.

Keep operator-condition candidates in one shared CTE: reading the condition separately for each kind repeats a phrase's heap recheck over the same candidates.
The condition-word scan has `searchConditionWordsBudget` because cold heap reads can take much longer than warm counts; an incomplete count must fall back to ordered scans.
PostgreSQL 18 estimates 64 bytes per heap page for an exact bitmap, so 16 MB covers about 262,000 pages rather than an arbitrarily large table.
The materialized candidate CTE can spill under `work_mem`, and each kind reads those candidates again.
Keep the kind's ctid lookup written as `(s.kind = 'X') is true` so a btree on kind does not turn it into another kind-wide scan.
`search_condition_words` needs its own settings because the surrounding BM25 read disables bitmap scans, the access path PostgreSQL uses for GIN.
PostgreSQL does not inline a function that sets configuration parameters, and restores those settings when the function returns.
The BM25 expression indexes on `text || ''` and `name || ''` keep ordered scans of bare `text` and `name` from choosing the all-kind indexes.
The Boolean name scan avoids walking many partial name matches to find the few names that contain every ranking word.
Its operand bound is `searchBM25BooleanOperands`, which reflects pg_textsearch 1.5.1's Boolean-scan limit.
Stored word counts avoid reparsing a long candidate's whole text to score it.
Keep the ranked BM25 read at the query's top level or in a `FROM` subquery: pg_textsearch 1.5.1 does not take its ranked top-k path inside a CTE.
The literal query and scan settings also avoid pg_textsearch plans that return nonmatches at score zero or sort on one constant score.
Boolean scans require `default_text_search_config = english`.
Every server that loads pg_textsearch below 1.6.0 must set `pg_textsearch.compress_segments` off ([Local Postgres](/legion/dispatch/server/local-postgres/)).
Version 1.5.1 can read beyond the end of a compressed posting segment and fail searches and vacuum with `XX000 Invalid logical page` until a `REINDEX` ([the upstream defect](https://github.com/timescale/pg_textsearch/issues/584)).
Cloud SQL's extension list gives no version of pg_textsearch, so read the one that a database holds: the boot line `dispatch: keyword search ranks with BM25` carries it as `pg_textsearch`, and `SELECT extversion FROM pg_extension WHERE extname = 'pg_textsearch'` answers it.
Dispatch's tests run against 1.5.1.
Do not stem operator-query lexemes twice: the English stemmer can turn `univers` into `univ`.
Deleted comments and messages need their own delete-mark check because the keyword worker runs after the delete commits, and an empty vector can still match a query of exclusions.
Conditions-only searches of the present read newest items through the btree index so they need not number and test every matching row for visibility.
The BM25 read, capped count and page statement share a repeatable-read snapshot so a concurrent write cannot give them different views of the corpus.

The embedding queue pauses between full, unthrottled batches because back-to-back calls can trip a provider's rate limit even within its quota.
Claim and settle a blank row under the same row lock so a concurrent text change cannot be settled as blank.
PostgreSQL rereads a row that a write changed after the claim's statement began; a later writer waits for the claim's lock and then queues its new text.
Azure AI Foundry can answer `500` to an empty embedding input, which needs no vector.
pgvector refuses NaN and infinite values, so a non-finite response must not be stored as a successful vector.
The block-index tick, not the write, writes the windows of the blocks a write records, so a write holds its owner's lock for its own rows alone, and a comment's and a document's windows appear one reconciliation tick after the write rather than within it.
Only the block index decides which windows exist.
A repair that invented a window could embed text no reader can reach.
Block windows give a passage late in a long document its own vector rather than relying on one vector for the whole text.
Before the active identity's repair drops another identity's vectors or retries its nonblank dead rows, the configured embedder must answer successfully, through the queue or a canary.
Otherwise a bad deployment name or credential could remove the only available vectors.
Embedding repair keeps checking for other identities because a process with the earlier configuration can keep embedding during a roll, and the scan does not select its completed vectors.
Repair records issue inputs again so coverage refreshes need not rebuild and hash unchanged issue text.
A recorded source can falsely match after an in-place spec edit only if its row version wraps back to the recorded `xmin` while the title and content hash stay unchanged.
An issue written with its embedding triggers disabled waits for the next boot or a title or spec write to repair its embedding text.
Coverage repair runs separately from queue draining so a large repair does not stop the queue embedding rows already added.
The queue's two loops each take a connection mark of their own (`poolguard.ForConcurrentRead`), because the pool refuses a second connection to a caller whose mark says that it holds one, and loops that shared a mark would refuse each other while either had a cursor open.

Counts run even without an embedder because counted writes do not depend on embedding being configured.
Coverage deltas avoid making every write contend on the same counter row.
The recount checks source rows to include writes made with triggers disabled or under `session_replication_role = replica`; window kinds are counted from their embedding rows, not rebuilt from owners.
The window recount's index predicates and regex form keep blank-text tests out of the heap read; changing them requires rebuilding the matching indexes.
Group window classes by kind position rather than kind so grouping cannot use the order of a kind index.
The report names unindexed kinds separately so a reader does not mistake them for covered kinds with nothing left to embed.
Keep the window-kind regex without a common fixed prefix so a btree on kind cannot select the recount's rows.
Do not choose that plan from table statistics: hash equality within a row and stale visibility estimates can select scans that recheck every window's text.
Coverage reads disable sort, parallel workers and JIT so estimates do not introduce a sorted aggregate, a slower parallel plan or compilation work absent from their measurements.
Index scans remain enabled because oldest-wait probes need the first matching index entry.

The coverage report uses the database's own statement timeout so it can return `503 SEARCH_COVERAGE_TIMEOUT` before its probe gives up.
A caller's cancellation alone is insufficient: pgx sends a CancelRequest on a separate connection, which a saturated server can refuse.
While the pass context remains live, a coverage-report failure does not fail the repair pass because its preceding repairs are already committed.

A queue must start after its process registers so processes starting with different embedders agree on one active identity rather than dropping each other's vectors.
A process with a different identity can return keyword-only results without a degradation mark because search compares only vectors of its own identity.
After an identity change, meaning search finds only text embedded under the new identity until the queue catches up; the absence of a degradation mark does not prove complete coverage.

A model change on Azure takes a new deployment name, since the embedder's identity names the deployment, not the model behind it.
Background embedding shares one token bucket across processes because a provider's quota belongs to the account or deployment, not one process.
With different ceilings, the shared bucket refills no faster than the larger ceiling; this does not turn a token bucket's burst allowance into a strict per-minute cap.

The keyword-history fill holds one process's renewable duty hold so the writer observes that process's answer-read latency.
After a batch it rests as long as the batch ran to limit the fill to half of one backend's time.
The fill rereads a held event horizon because a transaction that rolls back sends no notification.
A missed hold-release notification costs at most one standby retry; a dead holder is replaced only when its hold expires.
The keyword-history fill's lease-pool reservations keep a batch from waiting behind requests and its hold renewal from waiting behind a batch.

Coverage fold and recount take one transaction-scoped lock so a fold cannot add deltas to a base the recount is replacing.
The counts' final fill marker commits with the last group's count so an interrupted fill cannot advertise complete counts.
Keep the coverage bitmap budget large enough to avoid lossy rechecks of blank-text predicates, rather than relying on estimates of the embedded share.
Coverage repair takes no pass lease because the two configurations in a rolling release must each run their own repair rather than let the older process stand in for the newer one.

### Ranking and paging

An issue's text and its vector include its spec, so a search finds an issue with a terse title by what its spec says, and BM25 can rank the longer issue text below the spec document.
Hits that score alike are ordered by recency and id, so that consecutive offsets walk the order once while the corpus does not change.
Adding an issue that is not itself a hit is disabled for broadened reads, and for operator queries because checking the issue's conditions would require reading its search vector.
Go normalizes issue-key forms so the statement can join by the `issues` primary key instead of testing a pattern against every issue.
Keep the page's project in `number_project`, not `project`, so a bare issue number can prefer that project without narrowing the search to it.
Past-time search scales fused scores of hits not promoted by key by `searchFusionK + 1` to retain the published `rank` scale.
Without a filter, and with words to rank by, it leaves out deleted posts by an anti-join on the partial index of deleted ids, so that it ranks the matches without a read of each matched post's row: 38,588 matched comments took 1.7 s of a first run to read.

The scoped count and the condition-word function use a higher `work_mem` budget because a lossy bitmap must recheck query words on heap rows.
The measured scoped counts do not improve at 32 or 64 MB over 16 MB; 8 MB is unmeasured.
Meaning-read measurements at 4 and 16 MB return the same pages, in the same order and time, so they do not justify raising the meaning statements' budget.
Measure an all-project count that is filtered, or whose reader sees few projects, before extending that higher budget to it.
An unfiltered count for a reader of most projects reaches its cap early when its words are common, so it needs no higher budget.
The count runs after the BM25 read ends, so that one read transaction holds one of the two large bitmaps at a time.
A bitmap can take more memory than PostgreSQL's estimate, because its page table doubles as it grows.
For a reader who cannot see every project, the count tests the visible text of a generated status comment and not its stored text, which can name what the reader may not see.

[`work_mem`](https://www.postgresql.org/docs/18/runtime-config-resource.html#GUC-WORK-MEM) is a per-operation memory budget, not a hard allocation limit or a limit on a statement's total memory.
Hash operations use `work_mem` times `hash_mem_multiplier`; pgvector iterative scans use `work_mem` times `hnsw.scan_mem_multiplier`.
The count's matching-row cap does not bound the work of building its bitmap.

Search's meaning statements inline `q`, the one-row query-parameter CTE, and use a custom plan for each execution, so costing can see the bound project and inactive filters even after the connection caches the prepared statement.
The past-time keyword statement for comments and documents alone inlines `q` too unless the caller asked for `keywords_only`, so Query Insights lists it under another statement hash than the other past-time statement.
In a search of the present, a walk of a vector index that ends short of its limit while more rows match is replaced by an exact sort, so that it never gives fewer candidates than an exact read.
Its window arms look up each owner by primary key, so that the join does not compare every window with every owner.
Measure a ranking or latency change on a copy of the production corpus, in a `builds` Job as the evaluation account, with `scripts/search-measure/copy_run.py` ([The copy run](https://github.com/cybermonklabs/legion/blob/main/scripts/search-measure/README.md#the-copy-run)).
The API test's synthetic corpus does not measure production scale.

### Ranking without pg_textsearch

A PostgreSQL that does not offer the extension `pg_textsearch`, as Aurora PostgreSQL does not, ranks the keyword half of a search with PostgreSQL's built-in text search.
[Dispatch's architecture record](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/ARCHITECTURE.md) says why the database alone decides the ranking, with no setting for it.
Dispatch refuses to start on a database that holds the extension while its server does not load the library, because every read and write of `search_items` would fail there.
The built-in read ranks every match with no cap, so a search with many matches can pass the statement's bound and answer `503 SEARCH_TIMEOUT`.
Keep the access rule inside the built-in read, before its limit, so that a row the reader may not read changes nothing in the answer.
PostgreSQL limits one vector to 1 MiB, so a document whose body leaves no room for its name is scored by its body alone.

### Moving a database to BM25

A database that ranks with the built-in text search moves to BM25 once its server loads `pg_textsearch`:

1. Install `pg_textsearch` on the server and add it to `shared_preload_libraries`.
   Below version 1.6.0, also set `pg_textsearch.compress_segments` to off.
   On Cloud SQL, set the database flag `cloudsql.enable_pg_textsearch` to `on`.

2. Restart the server, then restart Dispatch.
   Where Dispatch's login may not create the extension, the boot logs the statement `CREATE EXTENSION pg_textsearch`: an administrator runs it in Dispatch's database, then restarts Dispatch once more.

3. Wait for `dispatch: keyword search ranks with BM25`.
   Until every search index is built, a search of the present answers from the built-in read and carries `degraded: indexes_building`, or the mark that its meaning half already set.

With `pg_textsearch` below 1.7.0, a database that moved with items in it needs one [repack of `search_items`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#repacking-search_items-after-a-bm25-index-build) once its indexes are built.

To stop using BM25, stop Dispatch and run `DROP EXTENSION pg_textsearch CASCADE` while the server still loads the library.
Then take the library out of `shared_preload_libraries`, restart the server and start Dispatch.

### Search records

Use search records for query text and fallback diagnosis because the access log deliberately omits query text.
In a record that a build from before the BM25 ranking stored, `broadened` marks a second search over the question's rarest words, whose steps are `rarest_words` and `broadened_statement`.
The `fallback_reason` `embed_timeout` also marks a search that ended its embedding to keep `searchEmbedWaitReserve` for the page statement.
Replace invalid UTF-8 and NUL in recorded query and client text because PostgreSQL text cannot store them.
Keep result text out of the record and bound its query text so a record stays within its storage budget.
When paging search records to a window's end, keep that end at least the search's duration plus `searchRecordStoreTimeout` before the read, because records are inserted after answers.
Keep `searchRecordsWindowMax` small, because each page counts every record of its window.
Retry an opened-hit report that arrived before its search record under a new key so a stored `404` is not replayed.

### Snippets

`ts_headline` leaves out a token longer than 2,047 bytes on PostgreSQL 18.7 and one of 2,047 bytes or more on 18.6, so a tag of exactly 2,047 bytes is a space on 18.7 and left out on 18.6, and Dispatch reads both.
PostgreSQL can treat dotted names and paths as whole tokens and leave their parts unmarked.
The second-headline gate checks a stem's final `i` as `y` too because English stemming can make that change.
Compute the parts headline after pagination because an earlier lateral relation adds join-planning work to every search.
A database locale that reads tag characters differently can prevent source placement, so a snippet can retain `ts_headline`'s representation of those tags.

### The near-copy check

Because the check scores no issue key, titles filed from one template, one for each issue they concern, would score as copies of each other, which `duplicateNamesAnotherIssue` prevents.
The check uses equality below `duplicateMinTerms` because sharing one or two picked terms can otherwise score 1.0.
The check's read runs under one bound, `duplicateGateTimeout`, set both on its context and as the `statement_timeout` of its statements.
Forced creates and unforced creates share one near-copy read so the recorded override cannot disagree with the refusal an unforced create would meet.
Keep a nudge out of `title_matches`: released clients describe that member as a near copy the filer forced past.
A forced create whose check does not answer records `forced` with an empty `past` on its `issue.created` event, which is how the weekly audit tells it from an override.
A create that goes in because its refusal could not be recorded writes its row under the refusal's id, because that refusal's row can have committed unseen.
Changes to `pickRelatedTerms` or the scoring statement require recalibrating `duplicateRefuseScore` and `duplicateNudgeScore` against frozen history exported by `packages/envoy/scripts/near-copy-replay.sh`.
Issue-key lexemes are excluded so a spec is not refused for citing an issue it ruled out.

### The related-item check

The related-item check prefers open-issue owners because a filer can act on them; otherwise keyword search can rank an issue closed as a duplicate above the open issue it was closed into.

Near the edge of a time window, `other_project_offers` can differ by a write from what the window's checks show, because offer rows and check rows are written separately and only check rows are retried.
The related-item and near-copy checks build their text with `search_document_text`, as the stored document vectors were built, so that the two compare like with like.
The related-term frequency budget bounds the sum of the terms' counted frequencies; the related-item check looks up at most `relatedProbeLimit` terms with no statistics, counts each one that an item holds as 1, however many hold it, and leaves out the others.
A term-statistics pass applies the queued changes because a count of every item again costs far more, so both must give the same counts.
Count every queued change that a term-statistics pass's snapshot sees before the pass moves `refreshed_at`, because the check takes each older item as counted and subtracts it.
The `missing` message remains beside `outcome` so older clients can still distinguish a check not made from a search that found nothing.
The cross-project grace stays inside the meaning stage's deadline so a slow cross-project search cannot cost the check its own-project meaning result.

