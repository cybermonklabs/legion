---
title: Search
---
## Search

A document's markdown, and so an issue's spec, passes through `search_document_text` (`20261121060636`), which removes the ask blocks and then applies `search_text`:
removed after it, a block between two runs joined them into one run that nothing broke, which the text-search parser read again from each letter, so 41,000 bytes of `a_` runs between ask blocks took 5 s per vector.
A query Postgres's query parser cannot hold, more than about 30 dashes before one word, is refused `400 INVALID_QUERY` (`searchQueryTooComplex`), since that parser holds at most 32 pending operators.
`OR` is an operator only in capitals, so `or` is a word, which the english configuration drops as a stop word, as a web search does, and an address, a host or a path that begins with it (`or@example.com`, `or.example.com`, `or/x`) stays one word.
`websearch_to_tsquery` reads an `or` in any case as `OR`, so without that rule a question in a sentence (`in a day or two`, `a layer on top of it or something`) would ask for either half of it; an `or` inside a quoted phrase stays the phrase's own word.
`websearch_to_tsquery` requires every word written beside an operator, so a question that quotes a phrase no item holds, or one whose `-word` stands beside a word no item holds, matches nothing at all.
Where a question's conditions leave out every item its narrowing and visibility keep, a search of the present reads the question's words again as plain words, since pasted text writes dashes that are no exclusion (a list's bullets, a command's flags).

The present's meaning ask and message arms test no window's project label in the statement of shape `meaning-joined`, which reads each window's project off its owner (`searchMeaningArms`).
A search takes that statement when it narrows by status, author or date window, or names projects before the label fill is done (`meaningStatementFor`); there a label test on the window's scan can make the planner read the ask arm's windows again for each candidate.
Each access test is written as a null test of its value (`searchPlanNeutral`), which the planner prices as passing nearly every row, and a meaning arm that joins its owner tests it on the joined row (`searchJoinedReadable`), not on the owner's scan, so a statement reads little more than it does without the tests (`TestTheProjectAccessTestsKeepEachStatementsPlan` holds each statement to the bound its doc states).
The `bm25` indexes a search of the present scores its keyword candidates on hold the items of projects the caller may not read too, so such a project, though none of its items is answered or counted, can move the order of the items the caller reads and which of them the lists keep.
A search at a past time reads the owner rule of a row of no project (`access.OwnedRowClause`) over the document as the cut gives it in its keyword arms, and over the present document in its meaning ask arm (`searchAsOfAskSessionNow`), which names the same session, since no write moves a document between a project and a session.
Both read the rule's own reads, of the session's ties and projects, as they stand today.
The present's meaning ask arm tests that rule above its candidate limit, over its candidates alone (`searchMeaningAskOwnerRule`), and inside its walk lets an ask of no project through: the rule's reads are no walk of an index, and inside the walk they kept it off `embeddings_cosine_ask_part`.
So an ask of no project the caller may not read can take a place among the arm's candidates, though it is never answered.

Postgres holds at most 1,048,575 bytes of lexemes and positions in one vector.
Prose stays far below that, since its words repeat, but text of words no two alike passes it well inside a document's 1 MiB:
about 700 KB of `w000001 w000002 …`, or 475 KB of UUIDs.

A comment or document meaning arm would read every vector of its kind in the search's scope, every project's for a search that names none, since no index of `embeddings` that Dispatch keeps holds those kinds' vectors.
On a production-sized corpus, the read of every project's vectors alone outlasts the meaning statement's 15 s bound (`api.SearchStatementBound`).

A historical search whose `kind` names only comments, documents or both runs through `runKeywordsOnly`, which sends `searchAsOfKeywordQuery` with its query inlined (`with q as not materialized`), so the planner costs the query's words.
With `keywords_only` it sends `searchAsOfQuery`, whose `q` is materialized, as every other keyword statement at a cut does; the two texts differ only in that opening, so they carry different statement hashes in Query Insights and `pg_stat_statements`.

Inserting the fill's row in `search_items_fill` again with `done` false makes the next boot's fill of `search_items` write every item's row.
A `bm25` index's score is a float4, which for a row still in the index's memtable is computed from the exact document length, where a text score and a spilled row use a fieldnorm-rounded length, exact only through 40 tokens:
with an average length of 300 the two differ by about 1.3% at 95 tokens and 6% at 2,500 tokens, so a spill can move a row's rank without an edit.
Reading a missing index's items some other way costs too much at production's size: on a copy of production's shape (701,617 items), the comments' newest items read through the btree index against a word none of them holds took 60.4 s, and the GIN index answered the first 2,000 matches of `dispatch` among 430,395 in 1.3 s.
Under load the background build can take over an hour, 3.6 to 5 times its idle-host time.

One index a kind keeps each kind's own best matches when another kind holds many better ones, where one index over every kind filtered a rare kind out row by row;
where the search's narrowing keeps most of what the scan hands back, the one index is the faster read, and where it keeps few, as a filter, a condition or a small project does, the scan of the one index walks deep before enough rows pass.
On production on 2026-12-17 ([the measurement](dispatch://INFRA-8556/artifact/bm25-read-paths-equality-production-txt), second runs) a search of INFRA, 46.5% of 1.02 million items, read in 0.59 to 0.68 s over the index over every kind against 1.47 to 2.82 s over the kinds' own, and a search of a project of 4.4% read in 5.6 to 17.6 s against 1.0 to 2.3 s;
the other narrowings were not measured apart, and hold back rows the scan hands back as that project's test does.
A comparison of the two reads' scores of the candidates both hold can miss a row whose index score is wrong, since such a row can drop out of the wide read's candidates: pg_textsearch 1.5.1 can drop a term from the index's score of a query of several words after a segment merge, and comment 1ac44191 scored −14.361 in the index over every kind against −17.233 from its text, so the index's ordered scan ranked it 220th where its text ranks it 15th ([the read](dispatch://INFRA-8556/artifact/bm25-missing-item-production-txt)).
The wide read's rescore of each kind's first 20 candidates (`searchBM25RescoreDepth`) corrects a wrong index score only in those 20: a row that a wrong score puts past place 20 keeps that score, and a row that it puts past place 100, as comment 1ac44191's at place 220, is not one of the scan's candidates at all.
On production on 2026-12-17, in six reads of 104 judged queries ([the lists](dispatch://INFRA-8556/artifact/infra8556-rk-lists-part1-production-txt), in four parts, and [the timing](dispatch://INFRA-8556/artifact/infra8556-rk-timing-part1-production-txt), in two, which timed 26 of the 104), the read with this rescore answered the reference top 10 in 516 of 519 lists of one kind against 454 for the read that scored every candidate from its text, and 103 of 104 merged lists against 101;
with no rescore it answered 513, and with a depth of 50 the same 516 ([the decision](dispatch://INFRA-8556/comment/9ba0feaa-9b9d-450e-bab9-ff3890b18977)).
Over the 26 timed queries, the median read with this rescore took 0.64 s against 2.32 s for the read that scored every text, 0.39 s with no rescore, and 1.00 s with a depth of 50.
2 of those 519 lists, and 1 of the merged lists, are worse than the read that scored every text:
a comment among a kind's 100 candidates, at a place from 51 to 100 of its scan (a depth of 50 does not correct it, and one of 200 does), keeps its wrong index score;
and an issue past place 200 of its scan is not read at any measured depth, which makes the one worse merged list.
On searches of the projects of 9.2% to 22.4% of the items, the same day ([the read](dispatch://INFRA-8556/artifact/infra8556-wref-part1-production-txt), in four parts, of 72 searches of LINUX, BET and OSSV), the wide read with this rescore answered the reference top 10 in 292 of 293 lists of one kind against 273 for the narrow read, and 69 of 69 merged lists against 67;
of plain searches, which take the wide path, it took 1.07 s at the median and 1.47 s at p90 against 2.58 and 4.75 s, faster in 52 of 59.
The one list worse than the narrow read's, one search's messages, held all 100 reference rows to the narrow read's 54 and 7 of the top 10, the same wrong index scores past place 20.
A search with a condition took 4.8 s at the median on the wide path against 1.9 s narrow, and so reads narrow whatever its share (`searchBM25PathFor`).
The index over every kind also picks each kind's candidates by its own score on every kind's statistics, where the kinds' own indexes pick by each kind's own statistics and the read then rescores them, so in the measurement the two reads shared only 270 to 336 of their 500 keyword candidates in four searches and 292 of 388 in the fifth, though they answered the same top 10 for 4 of the 5 and shared 17 to 20 of the top 20;
the rescore of the first 20 changes the order of a kind's candidates and not which they are.
pg_textsearch 1.5.1 tests every narrowing of a scan (the projects, the owner and access tests, the dates, the row's vector) on the rows the scan hands back, after the scan, and drives the scan deeper until enough rows pass, so a search of a small project walks the postings of its words in every other project too, and each row it passes over costs what the tests cost.
On production on 2026-12-17, in second runs of [the measurement](dispatch://INFRA-8556/artifact/bm25-read-label-is-true-production-txt) against [the small projects' read](dispatch://INFRA-8556/artifact/bm25-read-tiny-projects-v40-3-0-production-txt), [the medium projects' read](dispatch://INFRA-8556/artifact/bm25-read-medium-projects-v40-3-0-production-txt) and [the first read](dispatch://INFRA-8556/artifact/bm25-read-explain-v40-3-0-production-txt) without the test of the row's project label (`searchBM25Label`), the read of a search of a project of 594 of 1.02 million items took 0.46 to 1.13 s with the label against 9.8 to 15.2 s without it, of a phrase in a project of 20,811 items 2.0 s against 8.6 s, of a project of 44,546 items 0.67 to 1.16 s against 2.0 to 5.3 s, and of INFRA (467,337) 3.0 to 3.8 s against 2.8 to 3.7 s, each with the same rows in the same order and with the same scores.
A question that writes a condition reads each kind's rows that meet it first (`searchBM25ConditionFirst` in `api/search_bm25.go`), since pg_textsearch tests the condition, as it tests every narrowing, on the rows a kind's ordered scan hands back:
on production on 2026-12-17 a condition few rows met made the comments' ordered scan walk 324,000 to 502,000 rows and the documents' 52,000 to 85,000 ([the plans](dispatch://INFRA-8556/artifact/infra8556-operator-explain-production-txt)).
A row the reader may not read is neither answered nor counted toward a kind's cut-off of 100 rows (`TestAnUnreadableMatchNeitherAppearsNorCountsTowardTheCutoff`); it counts toward the read's gate of 100,000 candidates, which bounds the read's cost and never its answer, as INFRA-6722 spec v17's R5 lets the keyword statistics count it (`TestAnUnreadableMatchCountsTowardTheGateAndIsNeverAnswered`).
On production on 2026-12-18, after a repack of `search_items`, over the 94 operator queries real callers wrote from 14:00 to 15:00Z on 2026-12-17 ([the measurement](dispatch://INFRA-8556/artifact/infra8556-condreal2-part1-production-txt), in eight parts, second runs, the read before and this read in one transaction a query), this read took a median of 0.26 s and a 90th percentile of 1.40 s against 1.27 s and 6.09 s, 5 of the 94 took over 3 s against 27, none took more than 0.24 s longer, and the gate alone took 4.9 ms at the median and 37.8 ms at the 90th percentile.
It answered the same keyword top 10, in its order, for 93 of the 94;
the 94th holds the same ten with two neighbours swapped, read by the ordered scans on both sides.
That measurement held the limit at 5,000;
a second ([the gate read](dispatch://INFRA-8556/artifact/infra8556-gate-production-txt), 2026-12-18, second runs) read the 11 searches whose words more than 5,000 rows held (the 9 of the 94, a judged search and a real caller's search that timed out at 06:10Z) at limits of 5,000, 20,000, 50,000 and 250,000.
At 20,000 the six of 5,214 to 18,492 candidates read 0.12 to 6.73 s faster, the one that timed out in 5.46 s against 12.19 s, each with the keyword list of the ordered scans in its order, and no search read more than 0.41 s slower;
at 50,000 two read 0.65 and 0.90 s slower, and at 250,000 two read 4.06 and 4.23 s slower.
What a higher limit cost there was the scan of the words, which read `search_items` in order where many rows held them (below);
with the words read through the words function, a third measurement ([the words read](dispatch://INFRA-8556/artifact/infra8556-words2-production-txt) beside the rest of the read in [the function's read](dispatch://INFRA-8556/artifact/infra8556-func-production-txt), 2026-12-18, second runs) put the limit at 100,000:
there the nine of 5,217 to 77,737 candidates read 0.15 to 7.26 s faster than the ordered scans, a search that answered 503 (32,164 candidates) among them, in 2.60 s against 6.97 s, and the two whose words about 200,000 rows held, which still read the ordered scans, 0.23 and 0.24 s slower.
A kind past the cut-off reads by its ordered scan: a query of 229 matches, whose read took 9.9 s, spends most of it scoring 172 long texts at about 41 ms each, which the cut-off does not change.
Each kind's read by ctid tests its kind as `(s.kind = 'X') is true`, which no btree index of the kind can serve;
with bitmap scans on, the read of the few names would read the GIN index too.
The words are read by the function `search_condition_words` (migration `20261218151056_search_condition_words`, `searchConditionWordsFunction`), which sets sequential scans off, bitmap scans on and `work_mem` to 16 MB for its own statement:
PostgreSQL never inlines a function that sets a setting, so it plans that statement on its own and restores the settings when it returns, and no other statement of the read or the search runs under them (`TestTheWordsFunctionsSettingsHoldForItsStatementAlone`).
Under the read's settings, a bitmap scan, the one read PostgreSQL makes of a GIN index, and a sequential scan each count one plan node the settings turn off, which the planner counts before cost, so a scan of the words in the read's text took the cheaper of the two:
it read `search_items` in order where many rows held them, testing each row's stored vector, for a search whose words 198,765 rows held 0.30 s to count 20,001 and 0.80 s to count 50,001 (the gate read above);
and a bitmap scan of the GIN index at the server's 4 MB of `work_mem` went lossy and tested the stored vectors anyway, 0.72 s to count 50,001.
At 16 MB its bitmap stays exact, and the same count took 86 ms, 127 ms to 100,001 (the words read above):
PostgreSQL 18 keeps a bitmap exact while its estimate of 64 bytes a heap page fits `work_mem`, so 16 MB keeps about 262,000 pages exact, and `search_items` had 155,902 (`TestTheConditionWordsAreReadThroughTheGINIndexHoweverManyRowsHoldThem`).
The count reads one heap page for each page that holds a matching row, 4,862 to 53,570 pages for the 11 searches at 100,001 rows:
9 to 148 ms warm, and at the 0.687 ms a read of storage that LINUX-2878 measured for production up to 3.3 to 36.8 s cold, an upper bound, since PostgreSQL 18 prefetches a bitmap scan's pages.
Its memory is one bitmap, about 12 MiB at today's 155,902 pages, about 18 MiB while its table grows and about 36 MiB at most, where the estimate meets 16 MB (the page table's 48-byte entries in a table it doubles to grow), and its result, held at the function's 16 MB `work_mem`, about 4.7 MB at 100,001 rows, which the read keeps to its end;
it runs inside the read, after which the capped count's 16 MB, a statement of its own, can run, so a search holds at most one of the two bitmaps.
The candidates' CTE holds 49 bytes a row at the read's 4 MB, so from about 85,600 candidates to 100,001 it spills to a temporary file that each kind's read scans again;
no measured search fell in that range, the largest holding 77,737.
Each kind's own index scores on its own kind's statistics, so a read over those indexes scores every candidate on the indexes over every kind's text and name (`search_items_bm25`, `search_items_name_bm25`), which index the expressions `text || ''` and `name || ''` so that no ordered scan of `text` or `name` can choose them;
the title list also reads the name index by a Boolean scan, and the read over the index over every kind orders its text scans by that same expression.
Where at most `contracts.SearchKindDepth` names hold every word and the question's name holds at most 64 lexemes, as many as a Boolean scan of pg_textsearch 1.5.1 answers (`searchBM25BooleanOperands`), the read takes them from a Boolean scan of `search_items_name_bm25` (pg_textsearch's `@@`) rather than from the name scans, which read the names that hold any word in score order and hold back each that lacks one (`searchBM25FewTitlesScan`):
on a copy of production's shape, 701,617 items, the document name scan read 25,907 names for `write the spec for legion` to answer 3, 11.8 s from a cold cache, and the read then ran past the search's 15 s bound.
Scoring a candidate from its text reads and parses its whole text, about 108 ns a character, so a read over the kinds' own indexes scores each candidate once from its text, whichever lists hold it (`bm25_text_bm25query_score`, `searchBM25ReadSQL` in `api/search_bm25.go`):
that was 485 ms of a 500 ms read of `outbox latency` on the load test's seed, and 2,681 ms of a 2,770 ms read of `Spec Legion` in INFRA on production, 13.5 MB of text, before the read over the index over every kind.
The read of the `bm25` indexes is a statement of its own at the top level of its query, run before the capped count and the statement that ranks the page in the same REPEATABLE READ, READ ONLY transaction, so the three read one snapshot (`searchBM25ReadSQL`, `readBM25`, `countBM25`, `beginSearchScan`):
pg_textsearch 1.5.1, the version Cloud SQL offers, takes its ranked top-k path only there or in a subquery of its FROM, and the same ordered scan took 5.4 ms as a statement and 512 ms inside a CTE on a corpus of 74,500 items.
The read runs with the question as a literal and with sequential scans, bitmap scans and sorts off, set in the transaction's opening settings and set back to their defaults with the bound the read leaves (`searchParameters.readScan`, `readBM25`), since on another plan pg_textsearch answers non-matching rows at score 0 or sorts by a value one for every row;
each list of a question that ranks by a word holds only items whose vector holds one of its words.
The same settings set `default_text_search_config` to `english`, the configuration pg_textsearch requires of a Boolean scan of its indexes, which parses the left side of `@@` with that setting.
Every server Dispatch runs on must set `pg_textsearch.compress_segments` off until Dispatch requires `pg_textsearch` 1.6.0 ([Local Postgres](/legion/dispatch/server/local-postgres/) says how the local database script sets it; the Cloud SQL instance the `gcp:Dispatch` component creates sets it as a database flag, `newDispatchOwnInstance` in `packages/envoy/infra/gcp/dispatch_cloud.go`):
1.5.1's compressed posting reader reads a fixed 898 bytes from where a posting block starts, past the end of a segment whose last block starts near it, and every search and vacuum that reads such an index then fails with `XX000 Invalid logical page` until a `REINDEX` ([timescale/pg_textsearch#584](https://github.com/timescale/pg_textsearch/issues/584), fixed in 1.6.0).
A word Postgres reads as a phrase of its parts (`search_items`, `well-known`, `NAVI-1042`) is a plain word, and the same word in double quotes is the phrase.
A question that writes a `"phrase"`, a `-word` or an `OR` matches what its `websearch_to_tsquery` matches, which `search @@` tests on the candidates of every list, the meaning list's too, and it ranks by its own words whose lexeme that tsquery's positive part (`querytree`) holds, since the English stemmer read twice changes a lexeme (`univers` becomes `univ`).
Since `websearch_to_tsquery` ANDs adjacent words within each side of an `OR` and takes either side, `alpha "beta gamma"` requires alpha as well as the phrase, either side of `alpha OR beta gamma` can match, and `alpha or beta gamma` is three plain words.
A question of conditions alone reads each kind's newest items first through the btree index `search_items_kind_written_at`: on a copy of production's shape, 701,617 items, `the -spec` read 1,420 items and tested 500 of them for visibility in 12 ms to 14 ms warm and 1.1 s from a cold cache, where one numbering of every match of every kind tested all 399,689 matches in 5.4 s to 6.1 s warm.
A search of the present answers and counts no comment or message a delete has marked:
its read and its count test each post's own `deleted_at` by its primary key for each row they take (`searchBM25OwnerFilter`), and its keyword arms join only a post whose own row has no `deleted_at`, since the worker rewrites a deleted post's row from the cleared body only a tick after the delete commits and the cleared row's empty vector still meets a question of conditions alone (`the -ferry`).

The embedding queue waits 200 ms after each full batch before it reads the next, since batches sent back to back can trip a provider's rate limit even from a client that keeps to its quota.
Its claim locks each row it picks with `FOR UPDATE`, so it judges and settles a row with nothing to embed on the same text.
Postgres reads again a row that a concurrent write changed after the statement began, and a write that comes after the pick waits for the statement and then makes the row pending again with its new text.
Azure AI Foundry answers `500` to an embedding request whose input is empty, so a row whose text has nothing to embed is settled with no vector and is never sent to the model.
pgvector refuses a vector that holds NaN or an infinite value, so the queue writes no such vector and counts it as a failure of the row's own text.
The block-index tick, not the write, writes the windows of the blocks a write records, so a write holds its owner's lock for its own rows alone, and a comment's and a document's windows appear one reconciliation tick after the write rather than within it.
Only the block index decides which windows exist.
A repair that invented a window could embed text no reader can reach.
Until the configured embedder has answered an embedding, the queue's or a fixed canary text's, the coverage pass leaves another identity's vectors and dead rows as they are and logs one WARN naming the identity, the canary's error and how many of each it left, so a misnamed Azure deployment (which answers `404 DeploymentNotFound`) or a refused credential drops nothing, and a throttled canary waits too.
Embedding repair keeps checking for vectors of another identity because during a rolling deploy a process of the earlier configuration keeps embedding until it stops, and nothing else drops the vectors it commits: the scan does not select them, and search never compares them with a query vector of this identity.
Repair also records each issue's embedding inputs on every run, because until a run records them, each write of those inputs makes the refresh of the issue's coverage row build and hash the issue's text again.
The rest of the coverage pass runs only at boot, because writes reach the queue through their own triggers and the block-index tick, so an issue written with its triggers off while the process runs, as a restore or a replication apply writes it, waits for the next boot or the next write of its title or spec.

Coverage reconciliation checks source rows, including writes made with triggers disabled or under `session_replication_role = replica`.

The coverage report's bound, a `statement_timeout` of 10 s, is the database's own so that it ends the statement while its caller still waits (the coverage probe gives up at 30 s), which then gets `503 SEARCH_COVERAGE_TIMEOUT` rather than a cut connection and a `500`;
and it holds where the caller's own cancel cannot arrive: pgx answers a caller's context that ends mid-statement by sending Postgres a CancelRequest, which needs a connection of its own, and a saturated server may refuse one.

A process's embedding queue, and so its coverage pass, starts only once the process has registered, so two processes that start at once with different embedders agree on one identity.
A process that looked for the active identity before it registered would be in no live row, so two of them starting at once with different embedders, while no live process carried an identity, would each find its own active and drop the other's vectors.

A model change on Azure takes a new deployment name, since the embedder's identity names the deployment, not the model behind it.

### Ranking and paging

A search at a past time weighs each leg's own score onto one scale — the keyword leg's `ts_rank_cd` with length normalisation (flag 32), the meaning leg's cosine similarity ([`searchKeywordWeight` 1, `searchMeaningWeight` 0.4](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/search.go)) — and divides the sum by 61 (`searchFusionK` + 1), so that a sum of 1 scores 1/61, what reciprocal rank fusion gives the first row of a list, the scale `rank` is published on; a row both legs find scores the sum of both, which is above what either leg alone gives it.
In a search of the present, an issue that is itself a hit ranks directly above its highest-ranked matching document unless it already ranks higher.
Its search text includes its spec, and BM25 can rank the longer issue text below the spec document.
A query with a phrase, an exclusion or `OR` adds no issue that is not itself a hit, even with [`DISPATCH_SEARCH_ADDED_ISSUES`](/legion/dispatch/reference/configuration/) on or after broadening.
Testing those conditions would read the issue's search vector, where adding an issue otherwise reads only the owner fields its document's row already carries.
Hits that score alike are ordered by recency and id, so the order is total and consecutive `offset`s walk it once while the corpus holds still.
Of the forms a person writes an issue key in (`searchKeyForms`), only `INFRA-1042` and `infra-1042` match an issue's own vector, which holds its key as two adjacent lexemes, its project and the hyphen with the number (`'infra' <-> '-1042'`), so the statement is given the keys themselves (`q.own_keys`) and its issue arm matches an issue named by key as well as one its tsquery finds.
`number_project` is the one thing the page a person searches from decides, so the bar can search everything from an issue page and still put that issue first for its own number.
The forms are read in Go rather than by a pattern inside the statement, because the statement then matches a list of keys against the issues primary key, which an index answers, where a pattern tested over every row of `issues` is a scan of that table on every search.
For a search of the present that names a project, or several, the count is the one statement the search itself sets to a `work_mem` of 16 MB (`searchCountWorkMemSize` in `api/search.go`, `countBM25` in `api/search_bm25.go`), right before it and back to the default right after it, in one round trip, so the count's bitmap stays exact: at production's default of 4 MB it goes lossy, and the count then tests the words again on every row of each lossy block.
On production on 2026-12-17 the count was 97 to 99% of the meaning statement of a search of a small project ([the plans](dispatch://INFRA-8556/artifact/infra8556-meaning-explain-production-txt)); in second runs of the count alone, eight searches of JASON (537 items) and VLX (20,771) took 5.18 to 7.50 s, 1.56 to 2.36 s with the label first ([measurement](dispatch://INFRA-8556/artifact/infra8556-count-explain-production-txt)), and 0.17 to 0.31 s with it at 16 MB ([measurement](dispatch://INFRA-8556/artifact/infra8556-workmem-explain-production-txt)), with the same answers; 32 and 64 MB were no faster, and 8 MB was not measured.
An unfiltered search of every project by a viewer who sees most projects keeps most of the rows its count fetches and stops at 1,001 after the first blocks, lossy or not.
The meaning arms' HNSW walks, whose scan memory `work_mem` caps (pgvector 0.8.5: `work_mem` times `hnsw.scan_mem_multiplier`, least value 1, or `hnsw.max_scan_tuples`, 20,000, whichever comes first), run at the default: on production [the meaning statements of 16 searches of LINUX, BET, OSSV and VLX](dispatch://INFRA-8556/artifact/infra8556-scoped-walk-explain-production-txt) answered the same pages in the same order at 4 and 16 MB, in the same time.
`work_mem` bounds each sort, bitmap and HNSW scan of a statement, and each hash at `hash_mem_multiplier` (2) times it, not the statement, and Postgres frees a statement's nodes when it ends.
So a scoped search runs at most two nodes at 16 MB of `work_mem`, one in each of two statements: the words function's bitmap inside the bm25 read, and the count's bitmap after it; each is freed when its statement ends.
Every node of its other statements runs at the server's default: a sort, a bitmap or an HNSW scan takes at most `work_mem`, 4 MB on production, and a hash at most twice that.
A node takes only what it needs, 25 to 64 kB in production's plans, so the growth that counts is a bitmap's: PostgreSQL 18 keeps one exact while its estimate of 64 bytes a heap page fits `work_mem`, but holds each page in a 48-byte entry of a table it sizes to a power of two and doubles to grow, so a bitmap of 118,177 to 155,902 pages, the largest measured and the whole table, takes about 12 MiB, about 18 MiB while it grows, and at most about 36 MiB, where its estimate meets 16 MB.
Search's meaning statements inline `q`, the one-row query-parameter CTE, and use a custom plan for each execution, so costing can see the bound project and inactive filters even after the connection caches the prepared statement.
Measure a ranking or latency change on a copy of the production corpus, in a `builds` Job as the evaluation account, with `scripts/search-measure/copy_run.py` ([The copy run](https://github.com/cybermonklabs/legion/blob/main/scripts/search-measure/README.md#the-copy-run)).
`packages/envoy/scripts/corpus-copy.sh` restores a search corpus in that Job; for its own tests it restores a local directory that holds a dump of a seeded database.
A copy run's `export` source is a copy of the nightly evaluation export, which `corpus-copy.sh` restores against the migrations of the run's main commit; [The copy run](https://github.com/cybermonklabs/legion/blob/main/scripts/search-measure/README.md#the-copy-run) names the other sources and the account each run uses.
In the Job, `search-smoke.sh --no-snippets` prints totals and result identifiers without snippets or delete marks, and `search-latency-compare.sh`, named in the `head` build's scripts with `{main_tree}` as its argument, alternates `TestSearchLatencyOnCorpus` between `main` and `head` on the same copy (`packages/envoy/scripts/README.md`, "Measuring search on a copy of the corpus").

### Search records

The [access log](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/accesslog/accesslog.go) holds no query text, so a search's record is what says, for 90 days, what a search asked, where it came from, why it fell back to keywords and how long each of its steps took.
In the records that builds before the BM25 ranking stored, `broadened` is true for a search that ran a second search over the question's rarest words.
A record an older build stored can also hold `rarest_words` and `broadened_statement`, the steps of its second search over the question's rarest words.

`searched_at` is when a search began, and its record is stored once it has answered, up to 30 s after that answer (`searchRecordStoreTimeout`), so a read of `GET /api/v2/search-records` that pages to the end of a window ends that window at least the search's own time plus 30 s before now to miss no record still being stored.

### Snippets

`ts_headline` leaves out a token longer than 2,047 bytes on PostgreSQL 18.7 and one of 2,047 bytes or more on 18.6, so a tag of exactly 2,047 bytes is a space on 18.7 and left out on 18.6, and Dispatch reads both.
PostgreSQL's parser reads a name that joins two letters or digits with a `.`, `:` or `/` as one host, file or URL token and marks no part of it.
The gate of the second headline, cut from the text with each of those characters written as a space (`searchPartsGateSQL`), tests each of the query's stems as a substring of the text, and a stem ending in `i` with that `i` written back as `y`, since the stemmer writes a final `y` so.
The second headline's two columns (`headline_parts`, `text_parts`) are selected over the finished page row, not beside the first headline: a lateral with no from clause is another relation of the page tail's join search, which the planner pays for on every search.
Where the server's own parser cut the headline differently than Dispatch reads it, the headline is shown alone, unless its text stands at another place of the source as `ts_headline` writes it, and the tags it crosses stay as `ts_headline` wrote them: where the database's ctype reads a character of a tag otherwise (a letter that a newer Unicode added and the server's glibc does not know), or where the headline's cut of the source crosses another token that `ts_headline` leaves out.

### The near-copy check

Because the check scores no issue key, titles filed from one template, one for each issue they concern, would score as copies of each other, which `duplicateNamesAnotherIssue` prevents.
The check scores no text of fewer than `duplicateMinTerms` (3) picked terms, since a share of one or two terms is 1.0 against any issue that holds them.
The check's read runs under one bound, `duplicateGateTimeout`, on its context and as its `statement_timeout`, because with two, a read that ends between the two deadlines would refuse an unforced create while recording for a forced one that the check did not answer.
A forced create whose check does not answer records `forced` with an empty `past` on its `issue.created` event, which is how the weekly audit tells it from an override.

### The related-item check

Among the check's suggestions, up to three open issues take the places before any item of another kind, and everything a `done` issue owns comes last, since an issue is what a filer can act on and keyword search otherwise puts an issue already closed as a duplicate above the open issue it was closed into.

A check's row in `related_checks` and its rows in `write_suggestions` are written at different moments and only the check's own row is retried, so the `other_project_offers` count of `GET /api/v1/related-checks` at a window's edge can name one fewer write than the window's total:

```bash
printf 'Authorization: Bearer %s' "$(cat "$DISPATCH_TOKEN_FILE")" | curl -sf -H @- "$DISPATCH_URL/api/v1/related-checks?project=<KEY>&from=<time>&to=<time>"
```

The rows of `write_suggestions` written under the role `decision` stay as they are.

