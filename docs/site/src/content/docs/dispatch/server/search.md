---
title: Search
---
## Search

<<<<<<< base
Remove ask blocks before `search_text` breaks underscore runs: removing them afterward can join runs that PostgreSQL rescans from each letter.
Outside quoted phrases, PostgreSQL reads `or` between two terms as an operator in any letter case; Dispatch reserves that reading for uppercase `OR`, except on PostgreSQL 17 after a non-ASCII space, so that a prose question does not become an operator query.
A bare word with a colon inside it is quoted before `websearch_to_tsquery` reads it so that the colon does not split it, and a word that starts with `--` so that its dashes do not become an operator, unless the word directly follows a closing quote or, for the colon, ends in `(` or `()`.
PostgreSQL's query parser holds at most 32 pending operators, so a query with more than about 30 dashes outside a phrase before one word, standing apart from it, is refused.
A condition that no text meets can leave an operator query with no match, although pasted bullets and flags often write one by accident, so a search of the present that finds nothing visible retries its ranking words, where it has any, without the conditions.
Do not rely on broadening to search a single-dash flag: the retry ranks by the excluded word only where the query also writes its stem without the dash.
The separate `/api/v1/search/results` path makes a build older than that route refuse a search narrowed by more than `project` rather than silently return unnarrowed results during a rolling release; a build that serves the route but predates the `kind` filter still drops `kind`.

Use `dispatch search: broadened read ended at its bound` warnings to count broadened reads that reach their bound or that an administrator cancels.
Their search records do not distinguish that timed-out retry from a retry that found nothing.

Keep `searchPlanNeutral`'s null-test form where it wraps an access predicate: PostgreSQL prices a `coalesce` or a `case` there as passing half the rows, which can replace owner lookups by primary key with whole-table reads.
In the joined meaning statement, a project-label test on an ask window can make the planner reread windows for each candidate.
Each arm that walks windows and joins their owner tests access on the joined row, not on the owner's scan, so that the statement reads little more, for a reader who may read most rows, than it does without the tests.
In a search of the present, unjoined ask and message arms check a row's project label, where it has one, before fetching the owner so a restricted reader does not read an unreadable owner again.
Keep the issue-owner access check after `meaning_issue_nearest`: a vector's project label alone must not authorize an issue.
In a search of the present, the owner rule for projectless ask candidates stays outside the vector walk because its own reads can prevent use of `embeddings_cosine_ask_part`.
An unreadable projectless ask can therefore use a candidate place there without being returned.
The meaning ask arm of a search at a past time reads the present document, which names the same session, because no write moves a document between a project and a session.
Project-scoped keyword scans rely on stored project labels, and nothing moves an item or its owner to another project.
Use a post's own write time for `updated_since`: its issue's `updated_at` advances on events elsewhere on the issue.
The BM25 indexes share statistics across readable and unreadable projects, so filtering access does not isolate ranking from unreadable text.
Each kind's own index scores on that kind's statistics alone, so scores that must compare across kinds come from the indexes over every kind once those are built.
A row that the reader may not read never counts toward a kind's cut-off (`SearchKindDepth`).
It does count toward `searchBM25ConditionCandidateLimit`, which bounds the cost of the read.
On production, with that limit nine searches of 5,217 to 77,737 candidates read 0.15 to 7.26 s faster than by the ordered scans, and two whose words about 200,000 rows held 0.23 and 0.24 s slower.
In a search of the present that names a project, each kind's scan tests a row's own project label before it looks up the row's owner, so a row of another project usually costs one comparison.
The capped count does so too, except for status comments where the reader may not read every project: eight counts at 4 MB took 5.18 to 7.50 s without that and 1.56 to 2.36 s with it.

PostgreSQL holds at most 1,048,575 bytes of lexemes and positions in one vector.
Text with distinct words can reach that bound before it reaches the document-size limit.
`public.issues` reserves heap space with `fillfactor` so an update can keep its new row version on the old version's page.
The target guarantees no page's free space and does not repack existing pages.
A first update on a packed page can move the row and add GIN entries even when its search vector is unchanged.
With `fastupdate = off`, those entries go directly into the index.
A HOT update needs room on the old page and must not change a column used by a non-summarizing index, including an index expression or predicate.
Summarizing indexes such as BRIN are exempt from that indexed-column restriction, and a HOT update adds no GIN entry.

A comment or document meaning arm would have to scan its kind's vectors because no vector index that an arm may read holds either kind.
At production scale, a scan of every project's vectors alone exceeds `api.SearchStatementBound`.
||||||| f6f9f244
Migration 0010 added stored generated `search` columns.
Migrations `0057`–`0061` made them plain columns that a `BEFORE INSERT OR UPDATE` trigger per table fills (`issues_search`, `artifact_versions_search`, `comments_search`, `asks_search`, `messages_search`), so no application code writes or refreshes a search vector.
Every indexed text, headline, and duplicate-title comparison passes through `search_text` (0056), which puts a space after every sixteenth underscore-joined segment.
A document's markdown, and so an issue's spec, passes through `search_document_text` (`20261121060636`), which removes the ask blocks and then applies `search_text`:
removed after it, a block between two runs joined them into one run that nothing broke, which the text-search parser read again from each letter, so 41,000 bytes of `a_` runs between ask blocks took 5 s per vector.
The document and issue triggers, the related-item check and the duplicate check each call it, so the text each compares with a stored vector is built as every vector written since that migration was.
A query is not normalised and is limited to 1,000 characters.
A query Postgres's query parser cannot hold, more than about 30 dashes before one word, is refused `400 INVALID_QUERY` (`searchQueryTooComplex`), since that parser holds at most 32 pending operators.
A search of the present ranks its keyword half over `search_items`: by BM25 where the database holds the extension `pg_textsearch` (Keyword search of the present, below; `internal/dispatch/api/search_bm25.go`), and by PostgreSQL's built-in text search where it does not, or is still moving to BM25 ([Ranking without pg_textsearch](#ranking-without-pg_textsearch); `internal/dispatch/api/search_builtin.go`).
The keyword half of a search at a past time (`as_of`) matches what the question's `websearch_to_tsquery` matches, which ANDs adjacent words within each side of an `OR` and takes either side, and ranks each kind by `ts_rank_cd` (A search at a past time reads the keyword table, below; `internal/dispatch/api/search_as_of.go`); its meaning half is not held to the question's words.
The operator forms a person writes — a `"phrase"`, an `OR`, a `-word` — use PostgreSQL's `websearch_to_tsquery` at either time, and the answer names the ones it read (`query.operators`).
Only `OR` in capitals is an operator.
Before PostgreSQL reads the question, Dispatch protects colon-bearing words such as `https://example.com/path`, double-dash flags such as `--force`, and lowercase or mixed-case `or` words from being split or read as operators (`searchWebsearchText`).
An address, host or path that begins with lowercase `or` (`or@example.com`, `or.example.com`, `or/x`) stays one word.
These rewrites do not change text inside a phrase the person quoted.
`websearch_to_tsquery` requires every word written beside an operator, so a question that quotes a phrase no item holds, or one whose `-word` stands beside a word no item holds, matches nothing at all.
Where a search of the present finds that its question's conditions leave out every item its narrowing and visibility keep, its bm25 read reads the question's words again as plain words, in the same transaction, on the path that reading chooses, and where that second read finds items the answer says `query.broadened: true` (`readBM25`).
That read is a question of plain words: any word matches, BM25 ranks them, and no phrase, `OR` or `-word` holds an item back, since pasted text writes dashes that are no exclusion (a list's bullets, a command's flags); an excluded word ranks nothing, and the answer's snippets are cut by the words it read, any of them, so no snippet marks an excluded word as a match.
It runs inside a savepoint under half of what the first read left of the bound, so the count and the page keep the other half: a second read Postgres ends at that bound is rolled back to the savepoint, the savepoint is released, the search answers the first read's empty result, not broadened, rather than `503 SEARCH_TIMEOUT`, and it writes one warning, `dispatch search: broadened read ended at its bound`, with the search's record id (`search_id`), its `search_key` and the timeout the read had (`timeout_ms`), and none of the question's words; the record shows that answer as an ordinary empty read, so the warning is what counts how often the half is too little.
A question whose conditions some item meets, a question of plain words, and a question of conditions alone (`the -ferry`) run the one read; they, a question whose second read finds nothing too, and every search at a past time, whose keyword legs require each word of every question, answer `query.broadened: false`.
The meaning half of a broadened answer is held to no word either, so a meaning hit of it may hold none of the question's words.
The dashboard's search bar marks no operator form in use on a broadened answer and says under its hits "No item met the phrase, -word or OR as written, so those conditions were dropped.", and `dispatch search` prints the same line (`SEARCH_BROADENED_NOTICE`): it names the conditions dropped, not the words each hit holds.

Three filters narrow every leg of a search beside `project`, each in the arm itself rather than over the page, so a filtered search reads its own matches as deep as any other search reads (`searchRowFilters`):
`status` is the status of the issue a row belongs to, and a row whose kind has no issue — a project document, and a comment or ask on one — matches no status at all;
`author` is the actor that wrote the item the row names, matched on its id (a person's login or a session's id), an issue's and a document's being their creator;
and `updated_since` (RFC 3339) is when the item itself was last written, not when anything on its issue moved, since an issue's `updated_at` moves whenever anything on it does.
The answer carries the filters it applied (`filters`), as it carries how it read the words.

A search carrying `number_project`, `status`, `author`, `updated_since` or `keywords_only` is sent to `GET /api/v1/search/results`, which answers exactly what `GET /api/v1/search` answers and is served by the same handler.
It has a path of its own because a build released before those members answers it `404 no route`, where it answers `GET /api/v1/search` with the members dropped: unnarrowed rows under the filters a person chose, which is the wrong answer rather than a refusal, and the two builds of a rolling release serve at once.
`GET /api/v1/search` still reads all ten members and `as_of` (the four it declares, and six more: those five and `kind`), so a page served by an earlier release that sends a filter there is still answered narrowed; what moved is the declared contract, and so every generated client, which offers those six and `as_of` on the results route alone.

**A search answers only items of the projects its caller may read.**
Every arm of every search statement, the keyword arms and the meaning arms, of the present and at a past time alike, holds its rows to the projects the caller's credential may read now: `access.Resolve` over the request's live credential, bound once as the statement's `q.viewer` and tested by `access.ProjectClause` (`searchReadable`, `internal/dispatch/api/search.go`).
A search or related check without a resolved viewer fails before it reads, rather than silently answering no project results (`requireSearchViewer`).
The author rule (`refs.VisibleEnd`) compares a node reserved for its author with the actor a write records, which carries no credential and holds no project, so the two are read apart: the recorded actor for the author rule, the live credential for the projects.
Each arm tests its own row's project inside its own select, beside its project scope and before its candidate limit, so an item of a project the caller may not read takes no place in a meaning arm's candidates, in a page, in `total` or in `reachable`, and a search at a past time reads what it would read were that project never written.
The issue arm's walk tests the project label each vector carries and takes labelled vectors alone.
In an unscoped search, if the walk neither fills its candidate limit nor exhausts the labelled rows, a separate branch reads unlabelled vectors through their issue and tests that issue's project before its own limit (`meaning_issue_unlabelled`).
A full or exhaustive walk reads no unlabelled vector.
The ask and message arms drop a window whose label names a project the caller may not read before they read its owner (`searchLabelReadable`), so a reader of fewer projects does not read every owner twice when a walk its projects no longer fill falls back to its exact read.
Each test is written as a null test of its value (`searchPlanNeutral`), which the planner prices as passing nearly every row, and a meaning arm that joins its owner tests it on the joined row (`searchJoinedReadable`), not on the owner's scan, so a statement reads little more than it does without the tests (`TestTheProjectAccessTestsKeepEachStatementsPlan`, on a corpus of a few thousand rows a table, fails a statement that reads more than a quarter more shared buffers than without the tests, plus 64, in all or of a growing table, and a BM25 read that reads a growing table whole or through an index scan with no condition).
The issue arm also tests, over the issues it reads by key above its limit, each issue's own project, so no answer rests on a vector's label alone.
A search naming several projects binds only those of them the caller may read (`projectArgument`), so it reads none of the rows of the others; one naming none the caller may read binds them as named, and every arm answers nothing.
A search at a past time reads the caller's access as it stands today, never the access tables at the cut.
Each answering transaction resolves the caller's grants again and reads number-derived issue keys through that same transaction before assigning named-key ranks.
A keyword fallback or hedge resolves those keys in its own transaction, so it uses no row-derived key order from the earlier gate read or another attempt.
The `bm25` indexes a search of the present scores its keyword candidates on (Keyword search of the present, below) hold the items of projects the caller may not read too, so such a project, though none of its items is answered or counted, can move the order of the items the caller reads and which of them the lists keep.
A row of no project, a comment or an ask on an agent conversation's file, passes by its owner's rule (`access.OwnedRowClause`, the rule `access.ItemOwnerClause` states, over the owner the arm has joined: `searchOwnedReadable`): to the conversation's own session whatever project is private, and to the readers the session and content rules admit (`access.PartyClause`).
A search at a past time reads that rule over the document as the cut gives it, and the rule's own reads, of the session's ties and projects, as they stand today.
The present's meaning ask arm tests that rule above its candidate limit, over its candidates alone (`searchMeaningAskOwnerRule`), and inside its walk lets an ask of no project through: the rule's reads are no walk of an index, and inside the walk they kept it off `embeddings_cosine_ask_part`.
So an ask of no project the caller may not read can take a place among the arm's candidates, though it is never answered.
A personal token reads what its own list lets it read, and that list names no project at this release, so it reads no private project, its own person's among them.

Search covers issue titles, the latest settled document text, comments, asks (questions, option labels and descriptions, free-text answers and the options an answer chose), and messages.
The document arms' selection rules are described in [the search implementation](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/search.go).
An issue's vector includes its key, title and latest primary document, so words found only in its spec can still find it.
The [migration that adds the spec to it](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261105145242_issues_search_spec.up.sql) owns the vector's weights (`issue_search_vector`) and says why `ts_rank_cd`, which ranks every keyword arm of a search at a past time, ranks a word in an issue's key or title above one in its spec.
A search of the present reads the same key, title and spec as one text of `search_items`, which BM25 scores as one text with no weight, and gives an issue whose key and title hold every word the question ranks by a place in its title list too (Keyword search of the present, below).
The spec is read as the document arm reads that same document, through `search_document_text`.
A new spec version refreshes the issue's keyword index and schedules embedding work.
The [embedding queue package](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/embedqueue) defines enqueueing.
An ask hit's excerpt is cut from that same indexed text (the question, then `ask_search_suffix`), never from the options' raw JSON, and the hit carries `ask`, where the ask stands when the search ran:
`open`, `answered` with its latest answer, or `resolved` with its resolution and, when anyone answered it, the last answer it had, which for an ask that document settlement retracted while it was answered is read from its `ask.answered` events, since its row keeps none.
Live document text takes up to the 2 s settle delay to appear in search results.

Every trigger builds its vector with `search_vector` (0087; the issues trigger's through `issue_search_vector`, `20261105145242`, which bounds the key, the title and the spec joined and cuts the spec's half alone).
Postgres holds at most 1,048,575 bytes of lexemes and positions in one vector.
Prose stays far below that, since its words repeat, but text of words no two alike passes it well inside a document's 1 MiB:
about 700 KB of `w000001 w000002 …`, or 475 KB of UUIDs.
`search_vector` indexes a text whole when its vector fits, and otherwise the longest of its first half, quarter, eighth, … that fits, cut between two words, so keyword search finds such a document, comment, ask or message by the whole words in that opening part and not by the words after it;
a text with no whitespace before the cut is found by none of its own.
An issue's key is always indexed whole.
Meaning search, where an embedder is configured (below), ranks by the embedding of a window of neighbouring blocks, not by the text's search vector, so it can still return such a text for a query whose words the vector does not hold, and it names the block of the window that ranks highest for the query (`block_id` on the hit).

**A search of the present finds comments and documents only by their words, and ranks them with the meaning of their own windows.**
Comments and documents have no vector index of their own kind, as issues, asks and messages have (migrations `20261206023335` to `20261206023337`).
A comment or document meaning arm would read every vector of its kind in the search's scope, every project's for a search that names none, since no index of `embeddings` that this build keeps holds those kinds' vectors: `embeddings_cosine`, the graph over every kind's vectors, is one a process of this build drops (`store.RetiredIndexes`, below), and no search statement reads `meaning_vectors`' per-project graphs; on a production-sized corpus the read of every project's alone outlasts the meaning statement's 15 s bound (`api.SearchStatementBound`).
Until those kinds have their own indexes, present-time search and the related-item check leave their meaning arms out (`searchMeaningUnindexedKinds` in `internal/dispatch/api/search.go`).
They find issues, asks and messages by meaning and words, but comments and documents by words alone: one that shares no word with the query is not found until those kinds have an index of their own.
Each comment and document its kind's keyword arm keeps takes its meaning term from its own windows (`searchOwnWindowLegs`): the cosine of its nearest window at or above the floor, weighted as a meaning hit's, and that window's best block as `block_id`, which a document hit's `href` links as `#b-<block>`.
It takes those candidates in keyword-rank order and reads their windows through each window's owner, within a budget of vectors for each kind (`contracts.SearchOwnWindowDocumentWindows`, `contracts.SearchOwnWindowCommentWindows`).
A window counts, for the term and for the budget, only where the reader may see every block it covers, by the same check that decides which covered block a hit names, so a hidden block changes nothing that reader's search answers.
That check reads the rows of windows the reader may not see beside the budget's, though never their vectors.
A candidate whose visible windows do not fit in what earlier candidates of its kind left, and every later candidate of the same kind, scores on its words alone and carries no `block_id`, so an issue, ask or message matched by meaning can rank above it; each kind has its own walk and budget, so a document that does not fit stops no comment's term.
Which candidates take the term depends on the query, the corpus and the reader alone, never on `offset` or `limit`, so the pages of one query over an unchanged corpus walk one order.
A match within the budget scores and names the block its kind's meaning arm would give it, wherever that arm kept its nearest window and the reader may see every block of it.
The [answerer's searches](/legion/dispatch/server/answering-a-question/) use these same present-time statements (`goingSearch`), so they too find comments and documents by their words alone and rank them so.
A search of the present without `keywords_only` whose `kind` names only comments, documents or both runs this meaning statement when one of the process's meaning slots is free, under that slot; while every slot is held it answers by its keyword statement with no embedding call, unmarked when all keyword indexes are built and marked `degraded: indexes_building` otherwise, where any other such search waits for a slot (below).
On a server with no embedder, it and every other search without `keywords_only` that runs a statement are answered `degraded: embedder_unavailable`, save a search at a past time of comments and documents alone (below).

**A search at a past time finds comments and documents by their words alone.**
At a cut (`as_of`), their keyword legs remain unchanged and their meaning arms do not run.
Their hits have no own-window meaning score and no `block_id`.
A historical search whose `kind` names only comments, documents or both runs through `runKeywordsOnly`, which sends `searchAsOfKeywordQuery` with its query inlined (`with q as not materialized`), so the planner costs the query's words, as the meaning statement such a search ran before inlined them.
With `keywords_only` it sends `searchAsOfQuery`, whose `q` is materialized, as every other keyword statement at a cut does; the two texts differ only in that opening, so they carry different statement hashes in Query Insights and `pg_stat_statements`.
It makes no embedding call, takes no meaning slot and answers with no degraded marker, even where no embedder is configured.
Issues, asks and messages still match by words and meaning.

No statement of this build reads `embeddings_cosine`, the graph over every kind's vectors, and a process of this build whose roles include `worker` drops it once it serves ([Retired indexes](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#retired-indexes)).
The build before it, the reader release, already ran no past-time comment or document meaning arm, so no process that serves beside this one during a roll reads the graph.

**A search that finds every meaning slot held waits up to 2 s for one, and searches by keywords alone where none comes free.**
A process runs at most four query embeddings and meaning statements at once, each under one of its four meaning slots (`meaningSearchSlots`), and a search with `keywords_only` takes none.
A search that finds all four held waits up to 2 s for one (`meaningSlotWait`), in the order the searches came; where none comes free, it runs its keyword statement alone (`runKeywordBusy`) and answers its hits marked `degraded: "embedder_unavailable"`, as when no query embedding came back, or `503 SEARCH_BUSY` with `Retry-After: 1` where that statement found nothing, since its meaning half never ran and its result is unknown.
A search of the present whose `kind` names only comments, documents or both waits for no slot (above), and the answerer's searches wait for one within their own deadline.
[Search records](#search-records) says how a search's record and its request line name this fallback.

The [issue heap migration header](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261205093459_issues_fillfactor.up.sql) owns the fillfactor rationale, HOT/GIN behavior and measurements.

**A search at a past time reads the keyword table.**
The [store's keyword-table contract](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md) describes the versioned text, the fill's reach, `store.TextVersionsAt` and its `search` and `match_search` columns.
The [spec-vector migration header](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261202072449_search_text_versions_spec.up.sql) owns the narrowing and rollback procedure.
`GET /api/v1/search` and `GET /api/v1/search/results` [search at a past time](/legion/dispatch/server/reads-at-a-past-time/#search-at-a-cut) through the relation.

**The search table holds every searchable item, and a search of the present reads it.**
`search_items` (migrations `20261201082431` and `20261201082432`) holds one row for each item the five keyword arms search, kept current by a [worker](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/search_items.go).
A search of the present reads the table for its BM25 keyword half, for its count and for the conditions a question's operators write, through its search indexes (below); a search at a past time reads the keyword table instead (above).
The [store's contract](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md) describes the rows and their writers.
=======
Migration 0010 added stored generated `search` columns.
Migrations `0057`–`0061` made them plain columns that a `BEFORE INSERT OR UPDATE` trigger per table fills (`issues_search`, `artifact_versions_search`, `comments_search`, `asks_search`, `messages_search`), so no application code writes or refreshes a search vector.
Every indexed text, headline, and duplicate-title comparison passes through `search_text` (0056), which puts a space after every sixteenth underscore-joined segment.
A document's markdown, and so an issue's spec, passes through `search_document_text` (`20261121060636`), which removes the ask blocks and then applies `search_text`:
removed after it, a block between two runs joined them into one run that nothing broke, which the text-search parser read again from each letter, so 41,000 bytes of `a_` runs between ask blocks took 5 s per vector.
The document and issue triggers, the related-item check and the duplicate check each call it, so the text each compares with a stored vector is built as every vector written since that migration was.
A query is not normalised and is limited to 1,000 characters.
A query Postgres's query parser cannot hold, more than about 30 dashes before one word, is refused `400 INVALID_QUERY` (`searchQueryTooComplex`), since that parser holds at most 32 pending operators.
A search of the present ranks its keyword half over `search_items`: by BM25 where the database holds the extension `pg_textsearch` (Keyword search of the present, below; `internal/dispatch/api/search_bm25.go`), and by PostgreSQL's built-in text search where it does not, or is still moving to BM25 ([Ranking without pg_textsearch](#ranking-without-pg_textsearch); `internal/dispatch/api/search_builtin.go`).
The keyword half of a search at a past time (`as_of`) matches what the question's `websearch_to_tsquery` matches, which ANDs adjacent words within each side of an `OR` and takes either side, and ranks each kind by `ts_rank_cd` (A search at a past time reads the keyword table, below; `internal/dispatch/api/search_as_of.go`); its meaning half is not held to the question's words.
The operator forms a person writes — a `"phrase"`, an `OR`, a `-word` — use PostgreSQL's `websearch_to_tsquery` at either time, and the answer names the ones it read (`query.operators`).
Only `OR` in capitals is an operator.
Before PostgreSQL reads the question, Dispatch protects colon-bearing words such as `https://example.com/path`, double-dash flags such as `--force`, and lowercase or mixed-case `or` words from being split or read as operators (`searchWebsearchText`).
An address, host or path that begins with lowercase `or` (`or@example.com`, `or.example.com`, `or/x`) stays one word.
These rewrites do not change text inside a phrase the person quoted.
`websearch_to_tsquery` requires every word written beside an operator, so a question that quotes a phrase no item holds, or one whose `-word` stands beside a word no item holds, matches nothing at all.
Where a search of the present finds that its question's conditions leave out every item its narrowing and visibility keep, its bm25 read reads the question's words again as plain words, in the same transaction, on the path that reading chooses, and where that second read finds items the answer says `query.broadened: true` (`readBM25`).
That read is a question of plain words: any word matches, BM25 ranks them, and no phrase, `OR` or `-word` holds an item back, since pasted text writes dashes that are no exclusion (a list's bullets, a command's flags); an excluded word ranks nothing, and the answer's snippets are cut by the words it read, any of them, so no snippet marks an excluded word as a match.
It runs inside a savepoint under half of what the first read left of the bound, so the count and the page keep the other half: a second read Postgres ends at that bound is rolled back to the savepoint, the savepoint is released, the search answers the first read's empty result, not broadened, rather than `503 SEARCH_TIMEOUT`, and it writes one warning, `dispatch search: broadened read ended at its bound`, with the search's record id (`search_id`), its `search_key` and the timeout the read had (`timeout_ms`), and none of the question's words; the record shows that answer as an ordinary empty read, so the warning is what counts how often the half is too little.
A question whose conditions some item meets, a question of plain words, and a question of conditions alone (`the -ferry`) run the one read; they, a question whose second read finds nothing too, and every search at a past time, whose keyword legs require each word of every question, answer `query.broadened: false`.
The meaning half of a broadened answer is held to no word either, so a meaning hit of it may hold none of the question's words.
The dashboard's search bar marks no operator form in use on a broadened answer and says under its hits "No item met the phrase, -word or OR as written, so those conditions were dropped.", and `dispatch search` prints the same line (`SEARCH_BROADENED_NOTICE`): it names the conditions dropped, not the words each hit holds.

Three filters narrow every leg of a search beside `project`, each in the arm itself rather than over the page, so a filtered search reads its own matches as deep as any other search reads (`searchRowFilters`):
`status` is the status of the issue a row belongs to, and a row whose kind has no issue — a project document, and a comment or ask on one — matches no status at all;
`author` is the actor that wrote the item the row names, matched on its id (a person's login or a session's id), an issue's and a document's being their creator;
and `updated_since` (RFC 3339) is when the item itself was last written, not when anything on its issue moved, since an issue's `updated_at` moves whenever anything on it does.
The answer carries the filters it applied (`filters`), as it carries how it read the words.

A search carrying `number_project`, `status`, `author`, `updated_since` or `keywords_only` is sent to `GET /api/v1/search/results`, which answers exactly what `GET /api/v1/search` answers and is served by the same handler.
It has a path of its own because a build released before those members answers it `404 no route`, where it answers `GET /api/v1/search` with the members dropped: unnarrowed rows under the filters a person chose, which is the wrong answer rather than a refusal, and the two builds of a rolling release serve at once.
`GET /api/v1/search` still reads all ten members and `as_of` (the four it declares, and six more: those five and `kind`), so a page served by an earlier release that sends a filter there is still answered narrowed; what moved is the declared contract, and so every generated client, which offers those six and `as_of` on the results route alone.

**A search answers only items of the projects its caller may read.**
Every arm of every search statement, the keyword arms and the meaning arms, of the present and at a past time alike, holds its rows to the projects the caller's credential may read now: `access.Resolve` over the request's live credential, bound once as the statement's `q.viewer` and tested by `access.ProjectClause` (`searchReadable`, `internal/dispatch/api/search.go`).
A search or related check without a resolved viewer fails before it reads, rather than silently answering no project results (`requireSearchViewer`).
The author rule (`refs.VisibleEnd`) compares a node reserved for its author with the actor a write records, which carries no credential and holds no project, so the two are read apart: the recorded actor for the author rule, the live credential for the projects.
Each arm tests its own row's project inside its own select, beside its project scope and before its candidate limit, so an item of a project the caller may not read takes no place in a meaning arm's candidates, in a page, in `total` or in `reachable`, and a search at a past time reads what it would read were that project never written.
The issue arm's walk tests the project label each vector carries and takes labelled vectors alone.
In an unscoped search, if the walk neither fills its candidate limit nor exhausts the labelled rows, a separate branch reads unlabelled vectors through their issue and tests that issue's project before its own limit (`meaning_issue_unlabelled`).
A full or exhaustive walk reads no unlabelled vector.
The ask and message arms drop a window whose label names a project the caller may not read before they read its owner (`searchLabelReadable`), so a reader of fewer projects does not read every owner twice when a walk its projects no longer fill falls back to its exact read.
Each test is written as a null test of its value (`searchPlanNeutral`), which the planner prices as passing nearly every row, and a meaning arm that joins its owner tests it on the joined row (`searchJoinedReadable`), not on the owner's scan, so a statement reads little more than it does without the tests (`TestTheProjectAccessTestsKeepEachStatementsPlan`, on a corpus of a few thousand rows a table, fails a statement that reads more than a quarter more shared buffers than without the tests, plus 64, in all or of a growing table, and a BM25 read that reads a growing table whole or through an index scan with no condition).
The issue arm also tests, over the issues it reads by key above its limit, each issue's own project, so no answer rests on a vector's label alone.
A search naming several projects binds only those of them the caller may read (`projectArgument`), so it reads none of the rows of the others; one naming none the caller may read binds them as named, and every arm answers nothing.
A search at a past time reads the caller's access as it stands today, never the access tables at the cut.
Each answering transaction resolves the caller's grants again and reads number-derived issue keys through that same transaction before assigning named-key ranks.
A keyword fallback or hedge resolves those keys in its own transaction, so it uses no row-derived key order from the earlier gate read or another attempt.
The `bm25` indexes a search of the present scores its keyword candidates on (Keyword search of the present, below) hold the items of projects the caller may not read too, so such a project, though none of its items is answered or counted, can move the order of the items the caller reads and which of them the lists keep.
Each arm also tests the keys stored on its row by the rule of the row policies (`searchStoredReadable`), so a comment that quotes an item of a project the caller may not read is not answered either.
A search at a past time tests those keys as they stand today.
A personal token reads what its own list lets it read, and that list names no project at this release, so it reads no private project, its own person's among them.

Search covers issue titles, the latest settled document text, comments, asks (questions, option labels and descriptions, free-text answers and the options an answer chose), and messages.
The document arms' selection rules are described in [the search implementation](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/search.go).
An issue's vector includes its key, title and latest primary document, so words found only in its spec can still find it.
The [migration that adds the spec to it](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261105145242_issues_search_spec.up.sql) owns the vector's weights (`issue_search_vector`) and says why `ts_rank_cd`, which ranks every keyword arm of a search at a past time, ranks a word in an issue's key or title above one in its spec.
A search of the present reads the same key, title and spec as one text of `search_items`, which BM25 scores as one text with no weight, and gives an issue whose key and title hold every word the question ranks by a place in its title list too (Keyword search of the present, below).
The spec is read as the document arm reads that same document, through `search_document_text`.
A new spec version refreshes the issue's keyword index and schedules embedding work.
The [embedding queue package](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/embedqueue) defines enqueueing.
An ask hit's excerpt is cut from that same indexed text (the question, then `ask_search_suffix`), never from the options' raw JSON, and the hit carries `ask`, where the ask stands when the search ran:
`open`, `answered` with its latest answer, or `resolved` with its resolution and, when anyone answered it, the last answer it had, which for an ask that document settlement retracted while it was answered is read from its `ask.answered` events, since its row keeps none.
Live document text takes up to the 2 s settle delay to appear in search results.

Every trigger builds its vector with `search_vector` (0087; the issues trigger's through `issue_search_vector`, `20261105145242`, which bounds the key, the title and the spec joined and cuts the spec's half alone).
Postgres holds at most 1,048,575 bytes of lexemes and positions in one vector.
Prose stays far below that, since its words repeat, but text of words no two alike passes it well inside a document's 1 MiB:
about 700 KB of `w000001 w000002 …`, or 475 KB of UUIDs.
`search_vector` indexes a text whole when its vector fits, and otherwise the longest of its first half, quarter, eighth, … that fits, cut between two words, so keyword search finds such a document, comment, ask or message by the whole words in that opening part and not by the words after it;
a text with no whitespace before the cut is found by none of its own.
An issue's key is always indexed whole.
Meaning search, where an embedder is configured (below), ranks by the embedding of a window of neighbouring blocks, not by the text's search vector, so it can still return such a text for a query whose words the vector does not hold, and it names the block of the window that ranks highest for the query (`block_id` on the hit).

**A search of the present finds comments and documents only by their words, and ranks them with the meaning of their own windows.**
Comments and documents have no vector index of their own kind, as issues, asks and messages have (migrations `20261206023335` to `20261206023337`).
A comment or document meaning arm would read every vector of its kind in the search's scope, every project's for a search that names none, since no index of `embeddings` that this build keeps holds those kinds' vectors: `embeddings_cosine`, the graph over every kind's vectors, is one a process of this build drops (`store.RetiredIndexes`, below), and no search statement reads `meaning_vectors`' per-project graphs; on a production-sized corpus the read of every project's alone outlasts the meaning statement's 15 s bound (`api.SearchStatementBound`).
Until those kinds have their own indexes, present-time search and the related-item check leave their meaning arms out (`searchMeaningUnindexedKinds` in `internal/dispatch/api/search.go`).
They find issues, asks and messages by meaning and words, but comments and documents by words alone: one that shares no word with the query is not found until those kinds have an index of their own.
Each comment and document its kind's keyword arm keeps takes its meaning term from its own windows (`searchOwnWindowLegs`): the cosine of its nearest window at or above the floor, weighted as a meaning hit's, and that window's best block as `block_id`, which a document hit's `href` links as `#b-<block>`.
It takes those candidates in keyword-rank order and reads their windows through each window's owner, within a budget of vectors for each kind (`contracts.SearchOwnWindowDocumentWindows`, `contracts.SearchOwnWindowCommentWindows`).
A window counts, for the term and for the budget, only where the reader may see every block it covers, by the same check that decides which covered block a hit names, so a hidden block changes nothing that reader's search answers.
That check reads the rows of windows the reader may not see beside the budget's, though never their vectors.
A candidate whose visible windows do not fit in what earlier candidates of its kind left, and every later candidate of the same kind, scores on its words alone and carries no `block_id`, so an issue, ask or message matched by meaning can rank above it; each kind has its own walk and budget, so a document that does not fit stops no comment's term.
Which candidates take the term depends on the query, the corpus and the reader alone, never on `offset` or `limit`, so the pages of one query over an unchanged corpus walk one order.
A match within the budget scores and names the block its kind's meaning arm would give it, wherever that arm kept its nearest window and the reader may see every block of it.
The [answerer's searches](/legion/dispatch/server/answering-a-question/) use these same present-time statements (`goingSearchForRequest`), so they too find comments and documents by their words alone and rank them so.
A search of the present without `keywords_only` whose `kind` names only comments, documents or both runs this meaning statement when one of the process's meaning slots is free, under that slot; while every slot is held it answers by its keyword statement with no embedding call, unmarked when all keyword indexes are built and marked `degraded: indexes_building` otherwise, where any other such search waits for a slot (below).
On a server with no embedder, it and every other search without `keywords_only` that runs a statement are answered `degraded: embedder_unavailable`, save a search at a past time of comments and documents alone (below).

**A search at a past time finds comments and documents by their words alone.**
At a cut (`as_of`), their keyword legs remain unchanged and their meaning arms do not run.
Their hits have no own-window meaning score and no `block_id`.
A historical search whose `kind` names only comments, documents or both runs through `runKeywordsOnly`, which sends `searchAsOfKeywordQuery` with its query inlined (`with q as not materialized`), so the planner costs the query's words, as the meaning statement such a search ran before inlined them.
With `keywords_only` it sends `searchAsOfQuery`, whose `q` is materialized, as every other keyword statement at a cut does; the two texts differ only in that opening, so they carry different statement hashes in Query Insights and `pg_stat_statements`.
It makes no embedding call, takes no meaning slot and answers with no degraded marker, even where no embedder is configured.
Issues, asks and messages still match by words and meaning.

No statement of this build reads `embeddings_cosine`, the graph over every kind's vectors, and a process of this build whose roles include `worker` drops it once it serves ([Retired indexes](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#retired-indexes)).
The build before it, the reader release, already ran no past-time comment or document meaning arm, so no process that serves beside this one during a roll reads the graph.

**A search that finds every meaning slot held waits up to 2 s for one, and searches by keywords alone where none comes free.**
A process runs at most four query embeddings and meaning statements at once, each under one of its four meaning slots (`meaningSearchSlots`), and a search with `keywords_only` takes none.
A search that finds all four held waits up to 2 s for one (`meaningSlotWait`), in the order the searches came; where none comes free, it runs its keyword statement alone (`runKeywordBusy`) and answers its hits marked `degraded: "embedder_unavailable"`, as when no query embedding came back, or `503 SEARCH_BUSY` with `Retry-After: 1` where that statement found nothing, since its meaning half never ran and its result is unknown.
A search of the present whose `kind` names only comments, documents or both waits for no slot (above), and the answerer's searches wait for one within their own deadline.
[Search records](#search-records) says how a search's record and its request line name this fallback.

The [issue heap migration header](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261205093459_issues_fillfactor.up.sql) owns the fillfactor rationale, HOT/GIN behavior and measurements.

**A search at a past time reads the keyword table.**
The [store's keyword-table contract](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md) describes the versioned text, the fill's reach, `store.TextVersionsAt` and its `search` column.
The [spec-vector migration header](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261202072449_search_text_versions_spec.up.sql) owns the narrowing and rollback procedure.
`GET /api/v1/search` and `GET /api/v1/search/results` [search at a past time](/legion/dispatch/server/reads-at-a-past-time/#search-at-a-cut) through the relation.

**The search table holds every searchable item, and a search of the present reads it.**
`search_items` (migrations `20261201082431` and `20261201082432`) holds one row for each item the five keyword arms search, kept current by a [worker](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/search_items.go).
A search of the present reads the table for its BM25 keyword half, for its count and for the conditions a question's operators write, through its search indexes (below); a search at a past time reads the keyword table instead (above).
The [store's contract](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md) describes the rows and their writers.
>>>>>>> source

**Rebuilding the search table.**

Keep a Dispatch server with the `worker` role running while the queue worker rebuilds the rows.
Run the following with `psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1`.
The recipe disables this session's statement timeout so the whole-source insert is not cut short by the server role's 30-second default.
It queues every current source item, including an item whose `search_items` row is missing, and every existing search row so the worker also removes rows whose source is gone.
The worker reads current source rows when it drains each batch; do not truncate `search_items`.

```sql
set statement_timeout = 0;

insert into search_items_queue (kind, item_id)
select 'issue', key from issues
union
select 'document', id::text from artifacts where kind = 'doc' and project_key is not null
union
select 'comment', id::text from comments
union
select 'ask', id::text from asks
union
select 'message', id::text from messages where issue_key is not null
union
select kind, id from search_items;
```

The rebuild runs in the worker's ordinary batches while searches remain available.
Search can omit an item whose row is missing until its batch finishes.
The new text of an edit can wait behind the rows queued before it.
Repeat `select count(*) from search_items_queue;` until the queue is empty, then search for the item again.
On a database receiving writes, new queue entries can arrive during that wait.
The recipe rebuilds `search_items` from its sources; it does not repair a missing `document_search` row or another source projection.

<<<<<<< base
A `bm25` index's score is a float4, which before `pg_textsearch` 1.6.0 is computed, for a row still in the index's memtable, from the exact document length, where a text score and a spilled row use a fieldnorm-rounded length, which is exact for each length through 40 tokens:
with an average length of 300 the two differ, for a word that the text holds once, by about 1.3% at 95 tokens and 6% at 2,500 tokens, so before 1.6.0 a spill can move a row's rank without an edit.
Do not replace a missing search index with an unrestricted scan: reading a kind's newest rows can exceed the search bound at production scale.
The search indexes of `search_items` build outside migrations because a production-sized build would hold readiness for many minutes.
||||||| f6f9f244
**A search of the present reads around a search index that is not built yet.**
The [store's contract](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md) names the indexes of `search_items` that a search of the present reads with each ranking, and says when a boot builds them before it serves, when a background task of a process whose roles include `worker` builds them instead, and how `store.BuildSearchIndexes` builds them.
While any of the indexes is missing or not valid, a search of the present answers from the ones that are built (`Store.SearchRead`, `searchBM25ReadSQL`), with `keywords_only` too, but in a process that is [moving to BM25](#moving-a-database-to-bm25), which answers from the built-in read until every index is built:
each kind's body list waits for the index its scan reads, the index over every kind on the wide path, which a search takes only once that index is built, and the kind's own `bm25` index otherwise (`searchBM25BodyScan`), the title list for all three name indexes (`searchBM25ReadsTitles`), the count for the GIN index, counting only the hits the search found until then (`searchBM25Totals`), the condition-first read for that index too, each kind's ordered scan reading a condition's matches until then (below), and a question of conditions alone reads the newest items only once their btree index is built.
While the all-kind text index is missing, an ordered body scan supplies each body candidate's score from its kind's index without rereading the text, and a title-only candidate, and a kind's condition-first row, is scored from its text on its kind's text index where that index is built (`searchBM25KindScore`).
Such an index score is a float4, which for a row still in the index's memtable is computed from the exact document length, where a text score and a spilled row use a fieldnorm-rounded length, exact only through 40 tokens:
with an average length of 300 the two differ by about 1.3% at 95 tokens and 6% at 2,500 tokens, so a spill can move a row's rank without an edit.
An answer that read around missing indexes carries `degraded: indexes_building` unless its meaning half already marked it `embedder_unavailable` or `meaning_timeout`; those marks keep precedence (`runSearch`).
Reading a missing index's items some other way costs too much at production's size: on a copy of production's shape (701,617 items), the comments' newest items read through the btree index against a word none of them holds took 60.4 s, and the GIN index answered the first 2,000 matches of `dispatch` among 430,395 in 1.3 s.
=======
**A search of the present reads around a search index that is not built yet.**
The [store's contract](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md) names the indexes of `search_items` that a search of the present reads with each ranking, and says when a boot builds them before it serves, when a background task of a process whose roles include `worker` builds them instead, and how `store.BuildSearchIndexes` builds them.
While any of the indexes is missing or not valid, a search of the present answers from the ones that are built (`Store.SearchRead`, `searchBM25ReadSQL`), with `keywords_only` too, but in a process that is [moving to BM25](#moving-a-database-to-bm25), which answers from the built-in read until every index is built:
each kind's body list waits for the index its scan reads, the index over every kind on the wide path, which a search takes only once that index is built, and the kind's own `bm25` index otherwise (`searchBM25BodyScanFor`), the title list for all three name indexes (`searchBM25ReadsTitles`), the count for the GIN index, counting only the hits the search found until then (`searchBM25Totals`), the condition-first read for that index too, each kind's ordered scan reading a condition's matches until then (below), and a question of conditions alone reads the newest items only once their btree index is built.
While the all-kind text index is missing, an ordered body scan supplies each body candidate's score from its kind's index without rereading the text, and a title-only candidate, and a kind's condition-first row, is scored from its text on its kind's text index where that index is built (`searchBM25KindScore`).
Such an index score is a float4, which for a row still in the index's memtable is computed from the exact document length, where a text score and a spilled row use a fieldnorm-rounded length, exact only through 40 tokens:
with an average length of 300 the two differ by about 1.3% at 95 tokens and 6% at 2,500 tokens, so a spill can move a row's rank without an edit.
An answer that read around missing indexes carries `degraded: indexes_building` unless its meaning half already marked it `embedder_unavailable` or `meaning_timeout`; those marks keep precedence (`runSearch`).
Reading a missing index's items some other way costs too much at production's size: on a copy of production's shape (701,617 items), the comments' newest items read through the btree index against a word none of them holds took 60.4 s, and the GIN index answered the first 2,000 matches of `dispatch` among 430,395 in 1.3 s.
>>>>>>> source
Under load the background build can take over an hour, 3.6 to 5 times its idle-host time.
<<<<<<< base
pg_textsearch 1.5.1 holds interrupts during its serial heap scan, so a cancel or a terminate takes effect only after the scan and the segment writing and compaction that follow it.
A pod stopped during that scan can leave its backend finishing the index build.

pg_textsearch 1.5.1 applies narrowing tests after its ranked scan, so a small project's search can walk postings from other projects before enough rows pass.
Per-kind indexes avoid walking other kinds' postings; an index over every kind is faster once the searched projects that the caller can read hold more than a small share of the rows (`searchBM25WideShare`).
On production the wide index lost at a share of 4.4% and won at shares of 9.2% to 22.4%.
A search with a condition took 4.8 s at the median over the wide index there, against 1.9 s over the kinds' own, so the first ranked text read of a search with a condition never takes the wide one.
Nor does one with a status, author or time filter: those were not measured apart, but hold back rows that the scan hands back.
Neither does a restricted member's search of every project, whose label names every project while the owner tests keep few rows, nor a search of projects of which the caller can read none, which would walk its words' postings to the end.
Keep the rescore (`searchBM25RescoreDepth`) below pg_textsearch 1.7.0: a repack of `search_items` removes the HOT-chain defect that can corrupt multi-word index scores only until the next `bm25` build over rows that have such chains.
Measure from 1.7.0 on whether it is still needed.
Rescoring cannot recover a candidate that an incorrect index score leaves outside the scan's limit.
On production, a rescore of the first 20 answered the reference top 10 in 516 of 519 lists, as a rescore of 50 did, and took 0.64 s at the median against 1.00 s; with no rescore, 513 lists were right.

Keep operator-condition candidates in one shared CTE: reading the condition separately for each kind repeats a phrase's heap recheck over the same candidates.
The condition-word scan has `searchConditionWordsBudget` because cold heap reads can take much longer than warm counts (for 11 searches, 9 to 148 ms warm and, calculated at 0.687 ms a page, at most 3.3 to 36.8 s cold); an incomplete count must fall back to ordered scans.
PostgreSQL 18 estimates 64 bytes per heap page for an exact bitmap, so 16 MB covers about 262,000 pages rather than an arbitrarily large table; `search_items` had 155,902.
The materialized candidate CTE can spill under `work_mem`, and each kind reads those candidates again.
Keep the kind's ctid lookup written as `(s.kind = 'X') is true` so a btree on kind does not turn it into another kind-wide scan.
`search_condition_words` needs its own settings because the surrounding BM25 read disables bitmap scans, the access path PostgreSQL uses for GIN.
PostgreSQL does not inline a function with a `SET` clause, and restores the settings when the function returns.
The BM25 expression indexes on `text || ''` and `name || ''` keep ordered scans of bare `text` and `name` from choosing the all-kind indexes.
The Boolean name scan avoids walking many partial name matches to find the few names that contain every ranking word.
Its operand bound is `searchBM25BooleanOperands`, which reflects pg_textsearch 1.5.1's Boolean-scan limit.
Stored word counts can spare a long candidate the parse of its whole text when it is scored.
Keep the ranked BM25 read at the query's top level or in a `FROM` subquery: pg_textsearch 1.5.1 does not take its ranked top-k path inside a CTE.
The literal query and scan settings also avoid pg_textsearch plans that return nonmatches at score zero or sort on one constant score.
Boolean scans require `default_text_search_config = english`, because the left side of `@@` is parsed with that setting.
Every server that loads pg_textsearch below 1.6.0 must set `pg_textsearch.compress_segments` off, as the `gcp:Dispatch` component does on the instance that it creates.
Version 1.5.1 can read beyond the end of a compressed posting segment and fail searches and vacuum with `XX000 Invalid logical page` ([the upstream defect](https://github.com/timescale/pg_textsearch/issues/584)).
Turning the setting off does not mend an index that already holds compressed segments: `REINDEX` it with the setting off and `statement_timeout` at 0, or move to 1.6.0, which reads them.
Below 1.7.0 a `REINDEX` by hand can leave `search_items` in need of a repack, and no log line says so.
Cloud SQL's extension list gives no version of pg_textsearch, so read the one that the server has loaded with `SHOW pg_textsearch.library_version`; before the boot creates the extension, read `default_version` from `pg_available_extensions`.
Dispatch's tests of BM25 run against 1.5.1.
Do not stem operator-query lexemes twice: the English stemmer can turn `univers` into `univ`.
Deleted comments and messages need their own delete-mark check because the keyword worker runs after the delete commits, and an empty vector can still match a query of exclusions.
On a database that ranks with BM25, the newest-items read of a conditions-only search of the present goes through the btree index, where it can stop at its limit before it has tested every matching row for visibility.
The BM25 read, capped count and page statement share a repeatable-read snapshot so a concurrent write cannot give them different views of the corpus.

The embedding queue spaces its calls even when none is throttled, because back-to-back calls can trip a provider's rate limit even within its quota.
Claim and settle a blank row under the same row lock so a concurrent text change cannot be settled as blank.
PostgreSQL rereads a row that a write changed and committed after the claim's statement began; a later writer waits for the claim's lock and then queues its new text.
Azure AI Foundry can answer `500` to an empty embedding input, which needs no vector.
pgvector refuses NaN and infinite values, so a non-finite response must not be stored as a successful vector.
The block-index tick, not the write, writes the windows of the blocks a write records, so such a write holds its owner's lock for its own rows alone, and the windows appear after the write rather than within it.
In the server, only the block index adds windows.
||||||| f6f9f244
Missing indexes do not disable the meaning half, and a search at a past time reads none of these indexes.
Each process reads the catalog on each search of the present until it reads every index its ranking needs built, and then no more, since nothing drops an index at run time.

**Keyword search of the present, with BM25.**
A question of plain words matches an item that holds any of them, and BM25 scores an item higher for each word of the question it holds, most for a rare one, with nothing refused for missing a word.
The keyword candidates come from the `bm25` indexes over `search_items` (above), each with the configuration `english`, k1 1.2 and b 0.75, pg_textsearch's defaults: one partial index a kind (`search_items_bm25_issue` to `search_items_bm25_message`), one over every kind's text and one over every name (`search_items_bm25`, `search_items_name_bm25`, on the expressions `text || ''` and `name || ''`), and the issues' and documents' name indexes (`search_items_name_bm25_issue`, `search_items_name_bm25_document`).
The read takes the best `contracts.SearchKindDepth` matches of each asked kind's `text`, and the best of each issue's and document's `name`.
Which index each kind's text scan reads, and where its score comes from, follows what narrows the search (`searchBM25Path`, `searchBM25PathFor` in `api/search_bm25.go`).
A search whose one strong narrowing is its projects, and whose projects are every project or, counting only those its caller can read (`searchParameters.readableProjects`), hold `searchBM25WideShare` (8%) of `search_items` or more, read from the statistics Postgres keeps of `search_items.project_key` with no scan of the table (`searchBM25ProjectShares`), scans the index over every kind filtered to the kind and takes each candidate's score from that scan (`bm25_get_current_score()`; the first 20 of each kind are scored again from their text, below), so each kind's candidates are its best on the scan's score, and every kind's on one corpus's statistics.
Every other search scans each kind's own index, which walks that kind's postings alone:

- a search that also names an author, an issue status or a date window: the filter keeps few of the rows the scan hands back;

- a search whose question writes a condition (an operator query): the same; it reads first the rows of each kind that meet the condition (below);

- a restricted member's search of every project: its label names every project while the owner tests keep only the few that member sees;

- a search of projects its caller can read none of (`searchParameters.readableProjects`): no row passes the access tests, so every kind's wide scan would walk its words' postings to the end;

- a search of smaller projects;

- every search while the index over every kind is missing.

A search's record names the path its read took on its `bm25_read` step (`path`: `wide`, `narrow`, or `builtin` for the read of the built-in ranking; [Search records](#search-records)).
One index a kind keeps each kind's own best matches when another kind holds many better ones, where one index over every kind filtered a rare kind out row by row;
where the search's narrowing keeps most of what the scan hands back, the one index is the faster read, and where it keeps few, as a filter, a condition or a small project does, the scan of the one index walks deep before enough rows pass.
On production on 2026-12-17 ([the measurement](dispatch://INFRA-8556/artifact/bm25-read-paths-equality-production-txt), second runs) a search of INFRA, 46.5% of 1.02 million items, read in 0.59 to 0.68 s over the index over every kind against 1.47 to 2.82 s over the kinds' own, and a search of a project of 4.4% read in 5.6 to 17.6 s against 1.0 to 2.3 s;
the other narrowings were not measured apart, and hold back rows the scan hands back as that project's test does.
On the candidates both reads held in the five measured searches, the two scores of a candidate agreed within 1.9e-6;
a recent row still in pg_textsearch's in-memory part is scored by the index on its exact length and from its text on a rounded one (above), which on a test's fixture moved its score 0.5% to 5% (`TestBM25FreshAndSpilledDocumentLengths`).
That comparison can miss a row whose index score is wrong, since such a row can drop out of the wide read's candidates:
pg_textsearch 1.5.1 can drop a term from the index's score of a query of several words after a segment merge, and comment 1ac44191 scored −14.361 in the index over every kind against −17.233 from its text, so the index's ordered scan ranked it 220th where its text ranks it 15th ([the read](dispatch://INFRA-8556/artifact/bm25-missing-item-production-txt)).
So the wide read rescores the first `searchBM25RescoreDepth` (20) candidates of each kind in scan order, using the same score as the narrow read.
Every other candidate keeps the index scan's score, and the body list orders them by those scores.
The rescore corrects a wrong index score only in those first 20:
a row that a wrong score puts past place 20 keeps that score, and a row that it puts past place 100, as comment 1ac44191's at place 220, is not one of the scan's candidates at all.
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
A repack of `search_items` ([Repacking search_items after a bm25 index build](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#repacking-search_items-after-a-bm25-index-build)) removes the defect;
after it the same six reads run again, and their answer keeps the rescore or removes it.
The index over every kind also picks each kind's candidates by its own score on every kind's statistics, where the kinds' own indexes pick by each kind's own statistics and the read then rescores them, so in the measurement the two reads shared only 270 to 336 of their 500 keyword candidates in four searches and 292 of 388 in the fifth, though they answered the same top 10 for 4 of the 5 and shared 17 to 20 of the top 20;
the rescore of the first 20 changes the order of a kind's candidates and not which they are.
pg_textsearch 1.5.1 tests every narrowing of a scan (the projects, the owner and access tests, the dates, the row's vector) on the rows the scan hands back, after the scan, and drives the scan deeper until enough rows pass, so a search of a small project walks the postings of its words in every other project too, and each row it passes over costs what the tests cost.
So each scan tests the row's own project label, `search_items.project_key`, before its owner probes, and a one-project label before its vector too (`searchBM25Label` in `api/search_bm25.go`, which says why it is written `(…) is true`), so a row of another project costs one comparison of a column of its row;
a scan of the index over every kind tests the row's kind first, written the same way, so a row of another kind costs that kind's scan one comparison (`searchBM25BodyScan`).
Nothing moves an item or its owner to another project (the code-rule analyzer `searchlabel` holds the Go code to that, and `TestNoMigrationOrScriptMovesASearchItemToAnotherProject` the migrations and scripts), so the label drops no row the owner tests keep.
On production on 2026-12-17, in second runs of [the measurement](dispatch://INFRA-8556/artifact/bm25-read-label-is-true-production-txt) against [the small projects' read](dispatch://INFRA-8556/artifact/bm25-read-tiny-projects-v40-3-0-production-txt), [the medium projects' read](dispatch://INFRA-8556/artifact/bm25-read-medium-projects-v40-3-0-production-txt) and [the first read](dispatch://INFRA-8556/artifact/bm25-read-explain-v40-3-0-production-txt) without the label, the read of a search of a project of 594 of 1.02 million items took 0.46 to 1.13 s with the label against 9.8 to 15.2 s without it, of a phrase in a project of 20,811 items 2.0 s against 8.6 s, of a project of 44,546 items 0.67 to 1.16 s against 2.0 to 5.3 s, and of INFRA (467,337) 3.0 to 3.8 s against 2.8 to 3.7 s, each with the same rows in the same order and with the same scores.
A question that writes a condition reads each kind's rows that meet it first (`searchBM25ConditionFirst` in `api/search_bm25.go`), since pg_textsearch tests the condition, as it tests every narrowing, on the rows a kind's ordered scan hands back:
on production on 2026-12-17 a condition few rows met made the comments' ordered scan walk 324,000 to 502,000 rows and the documents' 52,000 to 85,000 ([the plans](dispatch://INFRA-8556/artifact/infra8556-operator-explain-production-txt)).
The read takes, through the GIN index `search_items_search`, the rows of every kind and project that hold the condition's words, a phrase's words joined by AND, to one past `searchBM25ConditionCandidateLimit` (100,000;
`searchBM25ConditionCandidates`), and counts them; that count is the read's cost gate.
Where they are at most 100,000 and the condition negates nothing, each kind reads its rows from them by ctid with every test of that kind's ordered scan, the reader's access and the project label among them, to one past `searchBM25ConditionCutoff` (100, `contracts.SearchKindDepth`);
where it has at most 100 such rows they are its body candidates, each scored from its text, and its ordered scan does not run.
Where a kind has more, or the candidates are more than 100,000, the ordered scans answer, as before.
So a row the reader may not read is neither answered nor counted toward the 100 (`TestAnUnreadableMatchNeitherAppearsNorCountsTowardTheCutoff`);
it counts toward the 100,000, which bounds the read's cost and never its answer, as INFRA-6722 spec v17's R5 lets the keyword statistics count it (`TestAnUnreadableMatchCountsTowardTheGateAndIsNeverAnswered`).
On production on 2026-12-18, after the repack, over the 94 operator queries real callers wrote from 14:00 to 15:00Z on 2026-12-17 ([the measurement](dispatch://INFRA-8556/artifact/infra8556-condreal2-part1-production-txt), in eight parts, second runs, the read before and this read in one transaction a query), this read took a median of 0.26 s and a 90th percentile of 1.40 s against 1.27 s and 6.09 s, 5 of the 94 took over 3 s against 27, none took more than 0.24 s longer, and the gate alone took 4.9 ms at the median and 37.8 ms at the 90th percentile.
It answered the same keyword top 10, in its order, for 93 of the 94;
the 94th holds the same ten with two neighbours swapped, read by the ordered scans on both sides.
That measurement held the limit at 5,000;
a second ([the gate read](dispatch://INFRA-8556/artifact/infra8556-gate-production-txt), 2026-12-18, second runs) read the 11 searches whose words more than 5,000 rows held (the 9 of the 94, a judged search and a real caller's search that timed out at 06:10Z) at limits of 5,000, 20,000, 50,000 and 250,000.
At 20,000 the six of 5,214 to 18,492 candidates read 0.12 to 6.73 s faster, the one that timed out in 5.46 s against 12.19 s, each with the keyword list of the ordered scans in its order, and no search read more than 0.41 s slower;
at 50,000 two read 0.65 and 0.90 s slower, and at 250,000 two read 4.06 and 4.23 s slower.
What a higher limit cost there was the scan of the words, which read `search_items` in order where many rows held them (below);
with the words read through the words function, a third measurement ([the words read](dispatch://INFRA-8556/artifact/infra8556-words2-production-txt) beside the rest of the read in [the function's read](dispatch://INFRA-8556/artifact/infra8556-func-production-txt), 2026-12-18, second runs) put the limit at 100,000:
there the nine of 5,217 to 77,737 candidates read 0.15 to 7.26 s faster than the ordered scans, a search that answered 503 (32,164 candidates) among them, in 2.60 s against 6.97 s, and the two whose words about 200,000 rows held, which still read the ordered scans, 0.23 and 0.24 s slower.
A first form, whose kinds each read the condition themselves ([its measurement](dispatch://INFRA-8556/artifact/infra8556-condreal-part1-production-txt)), ran a phrase's heap recheck once a kind over every candidate, and took 15.2 s where the ordered scans took 0.9 s for 218,163 candidates;
no query of 5,000 candidates or fewer read more than 0.5 s slower than its ordered scans there, where 10,000 let one do so and 20,000 three.
A kind past the cut-off reads by its ordered scan as before:
a query of 229 matches, whose read took 9.9 s, spends most of it scoring 172 long texts at about 41 ms each, and the cut-off leaves it as it was.
The read changes none of its settings but in one statement, the words function's (below).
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
So the function stops once 500 ms have passed (`searchConditionWordsBudget`, checked every 256 rows) and marks its count incomplete with a row of no kind, and the gate then fails and the read takes its ordered scans (`TestAWordsCountPastItsBudgetReadsTheOrderedScans`):
a cold count adds at most the budget before the read it replaced.
Its memory is one bitmap, about 12 MiB at today's 155,902 pages, about 18 MiB while its table grows and about 36 MiB at most, where the estimate meets 16 MB (the page table's 48-byte entries in a table it doubles to grow), and its result, held at the function's 16 MB `work_mem`, about 4.7 MB at 100,001 rows, which the read keeps to its end;
it runs inside the read, after which the capped count's 16 MB, a statement of its own, can run, so a search holds at most one of the two bitmaps.
The candidates' CTE holds 49 bytes a row at the read's 4 MB, so from about 85,600 candidates to 100,001 it spills to a temporary file that each kind's read scans again;
no measured search fell in that range, the largest holding 77,737.
A question that writes no condition reads as before, since the read holds its empty conditions as a literal, which leaves those reads out of the plan (`TestASearchWithNoConditionRunsTheReadBefore`).
A search at a past time runs no BM25 read (`runKeywordSearch`, `runMeaningSearch`), so it reads the keyword table as before.
Each kind's own index scores on its own kind's statistics, so a read over those indexes scores every candidate on the indexes over every kind's text and name (`search_items_bm25`, `search_items_name_bm25`), which index the expressions `text || ''` and `name || ''` so that no ordered scan of `text` or `name` can choose them;
the title list also reads the name index by a Boolean scan, and the read over the index over every kind orders its text scans by that same expression.
The body list holds the text scans' candidates.
The wide read rescores the first 20 per kind and keeps the scan's score for the rest.
The narrow read rescores every candidate.
The title list holds every candidate whose name holds every word the question ranks by, by its name's score and then the score the body list ranks it by, so an item whose name holds them, which its text holds too, can hold a place in both lists, and among names that score alike (every spec document is named spec) the best text leads.
It reads the question's words as `store.SearchNameWords` writes a name's ([the store's contract](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md) says how), bound beside the question (`searchBM25ReadArguments`), so `SRCH-1042 controller` finds the name `srch 1042 controller`.
Where at most `contracts.SearchKindDepth` names hold every word and the question's name holds at most 64 lexemes, as many as a Boolean scan of pg_textsearch 1.5.1 answers (`searchBM25BooleanOperands`), the read takes them from a Boolean scan of `search_items_name_bm25` (pg_textsearch's `@@`) rather than from the name scans, which read the names that hold any word in score order and hold back each that lacks one (`searchBM25FewTitlesScan`):
on a copy of production's shape, 701,617 items, the document name scan read 25,907 names for `write the spec for legion` to answer 3, 11.8 s from a cold cache, and the read then ran past the search's 15 s bound.
Where more names hold every word, the name scans run, and stop at their depth.
When the index over every kind is available, the read uses a candidate's stored word counts (`search_items_bm25_terms`) if they give the same score as scoring its text.
The counts cover texts over 4,096 bytes.
The read measures the index's term statistics once per query by scoring probe texts made from the query's original tokens.
If counts are missing, stale, or cannot give a score, the read scores the text instead.

In [the production comparison](dispatch://INFRA-8556/artifact/infra8556-tsv2-production-txt), the token probes gave scores within 0.0001 of the text scores relative to their magnitude for all 16,867 candidates, and the first ten agreed in all 564 per-kind lists.
Those probes used tokens alone and with one extra word, not the current 40-position probe.
[An earlier timing](dispatch://INFRA-8556/artifact/infra8556-tsv-production-txt) used each candidate's stored search vector.
Neither comparison timed a lookup from `search_items_bm25_terms`.
The list's other keys (`written_at`, kind, id) order equal scores.
A name is short, and the title list scores names from their text too.
The read of those indexes is a statement of its own at the top level of its query, run before the capped count and the statement that ranks the page in the same REPEATABLE READ, READ ONLY transaction, so the three read one snapshot (`searchBM25ReadSQL`, `readBM25`, `countBM25`, `beginSearchScan`):
pg_textsearch 1.5.1, the version Cloud SQL offers, takes its ranked top-k path only there or in a subquery of its FROM, and the same ordered scan took 5.4 ms as a statement and 512 ms inside a CTE on a corpus of 74,500 items.
The read runs with the question as a literal and with sequential scans, bitmap scans and sorts off, set in the transaction's opening settings and set back to their defaults with the bound the read leaves (`searchParameters.readScan`, `readBM25`), since on another plan pg_textsearch answers non-matching rows at score 0 or sorts by a value one for every row;
each list of a question that ranks by a word holds only items whose vector holds one of its words.
The same settings set `default_text_search_config` to `english`, the configuration pg_textsearch requires of a Boolean scan of its indexes, which parses the left side of `@@` with that setting.
Every server that loads `pg_textsearch` below 1.6.0 must set `pg_textsearch.compress_segments` off ([Local Postgres](/legion/dispatch/server/local-postgres/) says how the local database script sets it;
the Cloud SQL instance the `gcp:Dispatch` component creates sets that flag, `newDispatchOwnInstance` in `packages/envoy/infra/gcp/dispatch_cloud.go`):
1.5.1's compressed posting reader reads a fixed 898 bytes from where a posting block starts, past the end of a segment whose last block starts near it, and every search and vacuum that reads such an index then fails with `XX000 Invalid logical page` until a `REINDEX` ([timescale/pg_textsearch#584](https://github.com/timescale/pg_textsearch/issues/584), fixed in 1.6.0;
`TestASearchReadsTheSegmentAPostingBlockNearItsEndIsSpilledTo`).
The read takes its candidates after every narrowing and the reader's visibility, so a narrowed search reads the best matches it keeps.
A question writes an operator where it writes a double quote, `websearch_to_tsquery`'s phrase mark, or where its `websearch_to_tsquery` is not the AND of each of its words read alone by `phraseto_tsquery`, as an exclusion or an `OR` makes it.
So a word Postgres reads as a phrase of its parts (`search_items`, `well-known`, `NAVI-1042`) is a plain word, and the same word in double quotes is the phrase.
One that writes a `"phrase"`, a `-word` or an `OR` matches what its `websearch_to_tsquery` matches, which `search @@` tests on the candidates of every list, the meaning list's too, and it ranks by its own words whose lexeme that tsquery's positive part (`querytree`) holds, since the English stemmer read twice changes a lexeme (`univers` becomes `univ`).
By that reading of adjacent words and of an `OR` (above), `alpha "beta gamma"` requires alpha as well as the phrase, either side of `alpha OR beta gamma` can match, and `alpha or beta gamma` is three plain words.
A question of conditions alone (`the -ferry`) lists the newest items of each kind that meet them, newest first and then by id.
Each asked kind's are read in that order through the btree index `search_items_kind_written_at` (kind, written time newest first, id) and the read stops at the kind's `contracts.SearchKindDepth`, so it tests the conditions and the reader's visibility only on the items it reads until then (`searchBM25NewestSQL`):
on a copy of production's shape, 701,617 items, `the -spec` read 1,420 items and tested 500 of them for visibility in 12 ms to 14 ms warm and 1.1 s from a cold cache, where one numbering of every match of every kind tested all 399,689 matches in 5.4 s to 6.1 s warm.
A search of the present answers and counts no comment or message a delete has marked:
its read and its count test each post's own `deleted_at` by its primary key for each row they take (`searchBM25OwnerFilter`), and its keyword arms join only a post whose own row has no `deleted_at`, as a [search at a cut](/legion/dispatch/server/reads-at-a-past-time/#search-at-a-cut) leaves deleted posts out, since the worker rewrites a deleted post's row from the cleared body only a tick after the delete commits and the cleared row's empty vector still meets a question of conditions alone (`the -ferry`).

Meaning search embeds with Cohere Embed v4 at the place `DISPATCH_EMBEDDER` names:
AWS Bedrock (`bedrock`, the default, on the AWS SDK's own region and credentials) or Azure AI Foundry (`azure`, the `DISPATCH_AZURE_*` settings, with the deployment's API key or a keyless sign-in that exchanges a federated token with Microsoft Entra).
Bedrock with no AWS region logs `dispatch: meaning search unavailable` and leaves meaning search off;
then, and whenever the query's embedding fails, a search that needs meaning answers by keyword alone with `degraded: embedder_unavailable`.
A local harness embeds without a model service:
`DISPATCH_DEV_EMBEDDER=1`, which the server reads only beside `DISPATCH_DEV_SIGNIN=1`, hashes a text's words into a vector in the process (`embed/dev.go`), so two texts rank near each other by the words they share and nothing else.
Each vector records its embedder's identity in `embeddings.model`, `us.cohere.embed-v4:0` on Bedrock and `azure:<endpoint host>/<deployment>` on Azure, and search compares a query vector only with stored vectors of its own identity.
An issue's embedding text joins its title with its latest primary document version, or uses its title alone while the document is blank.
The [embedding queue package](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/embedqueue) defines enqueueing.
Other embedded content uses windows of its blocks.
No write writes them: a document's version write and a comment's, a message's or an ask's own write record the blocks and mark their owner owed its windows in the same transaction, and the block-index tick's window arm writes them within a tick, in a transaction of its own.
So a write holds its owner's lock for its own rows alone, and a comment's and a document's windows appear one reconciliation tick after the write rather than within it.
At a past time, this build reads ask and message windows by meaning, not comment or document windows.
Until comments and documents have vector indexes of their own, a search of the present reads only the windows of the comments and documents its keyword arms find, within each kind's window budget (above).
A window holds at most 1,200 characters of block text, a heading starts a new one, and its text is the context that gives those blocks their meaning - the document's title and the heading above, the issue's title for a comment or a message, the question for an ask's part - and then the blocks themselves, so a passage at the end of a long document carries a vector of its own.
The [block-index tick](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/block_index.go) writes the windows of every owner whose blocks a write recorded since it last windowed it, gives windows to every owner that holds blocks and no window of them, and, once an owner's window carries a vector of its current text, deletes that owner's whole-text embeddings row.
A new spec version schedules embedding work again.
This lets meaning search and the related-item check below find an issue with a terse title by what its spec says.
With an embedder configured, a process whose roles include `worker` repairs embedding coverage automatically, so a deployment needs no manual backfill.
The [embedding queue package](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/embedqueue) defines repair timing, identity checks and coordination.
Only the block index decides which windows exist.
=======
Missing indexes do not disable the meaning half, and a search at a past time reads none of these indexes.
Each process reads the catalog on each search of the present until it reads every index its ranking needs built, and then no more, since nothing drops an index at run time.

**Keyword search of the present, with BM25.**
A question of plain words matches an item that holds any of them, and BM25 scores an item higher for each word of the question it holds, most for a rare one, with nothing refused for missing a word.
The keyword candidates come from the `bm25` indexes over `search_items` (above), each with the configuration `english`, k1 1.2 and b 0.75, pg_textsearch's defaults: one partial index a kind (`search_items_bm25_issue` to `search_items_bm25_message`), one over every kind's text and one over every name (`search_items_bm25`, `search_items_name_bm25`, on the expressions `text || ''` and `name || ''`), and the issues' and documents' name indexes (`search_items_name_bm25_issue`, `search_items_name_bm25_document`).
The read takes the best `contracts.SearchKindDepth` matches of each asked kind's `text`, and the best of each issue's and document's `name`.
Which index each kind's text scan reads, and where its score comes from, follows what narrows the search (`searchBM25Path`, `searchBM25PathFor` in `api/search_bm25.go`).
A search whose one strong narrowing is its projects, and whose projects are every project or, counting only those its caller can read (`searchParameters.readableProjects`), hold `searchBM25WideShare` (8%) of `search_items` or more, read from the statistics Postgres keeps of `search_items.project_key` with no scan of the table (`searchBM25ProjectShares`), scans the index over every kind filtered to the kind and takes each candidate's score from that scan (`bm25_get_current_score()`; the first 20 of each kind are scored again from their text, below), so each kind's candidates are its best on the scan's score, and every kind's on one corpus's statistics.
Every other search scans each kind's own index, which walks that kind's postings alone:

- a search that also names an author, an issue status or a date window: the filter keeps few of the rows the scan hands back;

- a search whose question writes a condition (an operator query): the same; it reads first the rows of each kind that meet the condition (below);

- a restricted member's search of every project: its label names every project while the owner tests keep only the few that member sees;

- a search of projects its caller can read none of (`searchParameters.readableProjects`): no row passes the access tests, so every kind's wide scan would walk its words' postings to the end;

- a search of smaller projects;

- every search while the index over every kind is missing.

A search's record names the path its read took on its `bm25_read` step (`path`: `wide`, `narrow`, or `builtin` for the read of the built-in ranking; [Search records](#search-records)).
One index a kind keeps each kind's own best matches when another kind holds many better ones, where one index over every kind filtered a rare kind out row by row;
where the search's narrowing keeps most of what the scan hands back, the one index is the faster read, and where it keeps few, as a filter, a condition or a small project does, the scan of the one index walks deep before enough rows pass.
On production on 2026-12-17 ([the measurement](dispatch://INFRA-8556/artifact/bm25-read-paths-equality-production-txt), second runs) a search of INFRA, 46.5% of 1.02 million items, read in 0.59 to 0.68 s over the index over every kind against 1.47 to 2.82 s over the kinds' own, and a search of a project of 4.4% read in 5.6 to 17.6 s against 1.0 to 2.3 s;
the other narrowings were not measured apart, and hold back rows the scan hands back as that project's test does.
On the candidates both reads held in the five measured searches, the two scores of a candidate agreed within 1.9e-6;
a recent row still in pg_textsearch's in-memory part is scored by the index on its exact length and from its text on a rounded one (above), which on a test's fixture moved its score 0.5% to 5% (`TestBM25FreshAndSpilledDocumentLengths`).
That comparison can miss a row whose index score is wrong, since such a row can drop out of the wide read's candidates:
pg_textsearch 1.5.1 can drop a term from the index's score of a query of several words after a segment merge, and comment 1ac44191 scored −14.361 in the index over every kind against −17.233 from its text, so the index's ordered scan ranked it 220th where its text ranks it 15th ([the read](dispatch://INFRA-8556/artifact/bm25-missing-item-production-txt)).
So the wide read rescores the first `searchBM25RescoreDepth` (20) candidates of each kind in scan order, using the same score as the narrow read.
Every other candidate keeps the index scan's score, and the body list orders them by those scores.
The rescore corrects a wrong index score only in those first 20:
a row that a wrong score puts past place 20 keeps that score, and a row that it puts past place 100, as comment 1ac44191's at place 220, is not one of the scan's candidates at all.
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
A repack of `search_items` ([Repacking search_items after a bm25 index build](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#repacking-search_items-after-a-bm25-index-build)) removes the defect;
after it the same six reads run again, and their answer keeps the rescore or removes it.
The index over every kind also picks each kind's candidates by its own score on every kind's statistics, where the kinds' own indexes pick by each kind's own statistics and the read then rescores them, so in the measurement the two reads shared only 270 to 336 of their 500 keyword candidates in four searches and 292 of 388 in the fifth, though they answered the same top 10 for 4 of the 5 and shared 17 to 20 of the top 20;
the rescore of the first 20 changes the order of a kind's candidates and not which they are.
pg_textsearch 1.5.1 tests every narrowing of a scan (the projects, the owner and access tests, the dates, the row's vector) on the rows the scan hands back, after the scan, and drives the scan deeper until enough rows pass, so a search of a small project walks the postings of its words in every other project too, and each row it passes over costs what the tests cost.
So each scan tests the row's own project label, `search_items.project_key`, before its owner probes, and a one-project label before its vector too (the database function `dispatch_search_items_statement`, which writes every scan of `search_items` by a request), so a row of another project costs one comparison of a column of its row;
a scan of the index over every kind tests the row's kind before its owner probes and its vector too, so a row of another kind costs that kind's scan one comparison more.
Nothing moves an item or its owner to another project (the code-rule analyzer `searchlabel` holds the Go code to that, and `TestNoMigrationOrScriptMovesASearchItemToAnotherProject` the migrations and scripts), so the label drops no row the owner tests keep.
On production on 2026-12-17, in second runs of [the measurement](dispatch://INFRA-8556/artifact/bm25-read-label-is-true-production-txt) against [the small projects' read](dispatch://INFRA-8556/artifact/bm25-read-tiny-projects-v40-3-0-production-txt), [the medium projects' read](dispatch://INFRA-8556/artifact/bm25-read-medium-projects-v40-3-0-production-txt) and [the first read](dispatch://INFRA-8556/artifact/bm25-read-explain-v40-3-0-production-txt) without the label, the read of a search of a project of 594 of 1.02 million items took 0.46 to 1.13 s with the label against 9.8 to 15.2 s without it, of a phrase in a project of 20,811 items 2.0 s against 8.6 s, of a project of 44,546 items 0.67 to 1.16 s against 2.0 to 5.3 s, and of INFRA (467,337) 3.0 to 3.8 s against 2.8 to 3.7 s, each with the same rows in the same order and with the same scores.
A question that writes a condition reads each kind's rows that meet it first (`searchBM25ConditionFirstFor` in `api/search_bm25.go`), since pg_textsearch tests the condition, as it tests every narrowing, on the rows a kind's ordered scan hands back:
on production on 2026-12-17 a condition few rows met made the comments' ordered scan walk 324,000 to 502,000 rows and the documents' 52,000 to 85,000 ([the plans](dispatch://INFRA-8556/artifact/infra8556-operator-explain-production-txt)).
The read takes, through the GIN index `search_items_search`, the rows of every kind and project that hold the condition's words, a phrase's words joined by AND, to one past `searchBM25ConditionCandidateLimit` (100,000;
`searchBM25ConditionCandidatesFor`), and counts them; that count is the read's cost gate.
Where they are at most 100,000 and the condition negates nothing, each kind reads its rows from them by ctid with every test of that kind's ordered scan, the reader's access and the project label among them, to one past `searchBM25ConditionCutoff` (100, `contracts.SearchKindDepth`);
where it has at most 100 such rows they are its body candidates, each scored from its text, and its ordered scan does not run.
Where a kind has more, or the candidates are more than 100,000, the ordered scans answer, as before.
So a row the reader may not read is neither answered nor counted toward the 100 (`TestAnUnreadableMatchNeitherAppearsNorCountsTowardTheCutoff`), nor toward the 100,000 (`TestAnUnreadableMatchNeitherCountsTowardTheGateNorIsAnswered`).
On production on 2026-12-18, after the repack, over the 94 operator queries real callers wrote from 14:00 to 15:00Z on 2026-12-17 ([the measurement](dispatch://INFRA-8556/artifact/infra8556-condreal2-part1-production-txt), in eight parts, second runs, the read before and this read in one transaction a query), this read took a median of 0.26 s and a 90th percentile of 1.40 s against 1.27 s and 6.09 s, 5 of the 94 took over 3 s against 27, none took more than 0.24 s longer, and the gate alone took 4.9 ms at the median and 37.8 ms at the 90th percentile.
It answered the same keyword top 10, in its order, for 93 of the 94;
the 94th holds the same ten with two neighbours swapped, read by the ordered scans on both sides.
That measurement held the limit at 5,000;
a second ([the gate read](dispatch://INFRA-8556/artifact/infra8556-gate-production-txt), 2026-12-18, second runs) read the 11 searches whose words more than 5,000 rows held (the 9 of the 94, a judged search and a real caller's search that timed out at 06:10Z) at limits of 5,000, 20,000, 50,000 and 250,000.
At 20,000 the six of 5,214 to 18,492 candidates read 0.12 to 6.73 s faster, the one that timed out in 5.46 s against 12.19 s, each with the keyword list of the ordered scans in its order, and no search read more than 0.41 s slower;
at 50,000 two read 0.65 and 0.90 s slower, and at 250,000 two read 4.06 and 4.23 s slower.
What a higher limit cost there was the scan of the words, which read `search_items` in order where many rows held them (below);
with the words read through the words function, a third measurement ([the words read](dispatch://INFRA-8556/artifact/infra8556-words2-production-txt) beside the rest of the read in [the function's read](dispatch://INFRA-8556/artifact/infra8556-func-production-txt), 2026-12-18, second runs) put the limit at 100,000:
there the nine of 5,217 to 77,737 candidates read 0.15 to 7.26 s faster than the ordered scans, a search that answered 503 (32,164 candidates) among them, in 2.60 s against 6.97 s, and the two whose words about 200,000 rows held, which still read the ordered scans, 0.23 and 0.24 s slower.
A first form, whose kinds each read the condition themselves ([its measurement](dispatch://INFRA-8556/artifact/infra8556-condreal-part1-production-txt)), ran a phrase's heap recheck once a kind over every candidate, and took 15.2 s where the ordered scans took 0.9 s for 218,163 candidates;
no query of 5,000 candidates or fewer read more than 0.5 s slower than its ordered scans there, where 10,000 let one do so and 20,000 three.
A kind past the cut-off reads by its ordered scan as before:
a query of 229 matches, whose read took 9.9 s, spends most of it scoring 172 long texts at about 41 ms each, and the cut-off leaves it as it was.
The read changes none of its settings but in one statement, the words function's (below).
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
So the function stops once 500 ms have passed (`searchConditionWordsBudget`, checked every 256 rows) and marks its count incomplete with a row of no kind, and the gate then fails and the read takes its ordered scans (`TestAWordsCountPastItsBudgetReadsTheOrderedScans`):
a cold count adds at most the budget before the read it replaced.
Its memory is one bitmap, about 12 MiB at today's 155,902 pages, about 18 MiB while its table grows and about 36 MiB at most, where the estimate meets 16 MB (the page table's 48-byte entries in a table it doubles to grow), and its result, held at the function's 16 MB `work_mem`, about 4.7 MB at 100,001 rows, which the read keeps to its end;
it runs inside the read, after which the capped count's 16 MB, a statement of its own, can run, so a search holds at most one of the two bitmaps.
The candidates' CTE holds 49 bytes a row at the read's 4 MB, so from about 85,600 candidates to 100,001 it spills to a temporary file that each kind's read scans again;
no measured search fell in that range, the largest holding 77,737.
A question that writes no condition reads as before, since the read holds its empty conditions as a literal, which leaves those reads out of the plan (`TestASearchWithNoConditionRunsTheReadBefore`).
A search at a past time runs no BM25 read (`runKeywordSearch`, `runMeaningSearch`), so it reads the keyword table as before.
Each kind's own index scores on its own kind's statistics, so a read over those indexes scores every candidate on the indexes over every kind's text and name (`search_items_bm25`, `search_items_name_bm25`), which index the expressions `text || ''` and `name || ''` so that no ordered scan of `text` or `name` can choose them;
the title list also reads the name index by a Boolean scan, and the read over the index over every kind orders its text scans by that same expression.
The body list holds the text scans' candidates.
The wide read rescores the first 20 per kind and keeps the scan's score for the rest.
The narrow read rescores every candidate.
The title list holds every candidate whose name holds every word the question ranks by, by its name's score and then the score the body list ranks it by, so an item whose name holds them, which its text holds too, can hold a place in both lists, and among names that score alike (every spec document is named spec) the best text leads.
It reads the question's words as `store.SearchNameWords` writes a name's ([the store's contract](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md) says how), bound beside the question (`searchBM25ReadArguments`), so `SRCH-1042 controller` finds the name `srch 1042 controller`.
Where at most `contracts.SearchKindDepth` names hold every word and the question's name holds at most 64 lexemes, as many as a Boolean scan of pg_textsearch 1.5.1 answers (`searchBM25BooleanOperands`), the read takes them from a Boolean scan of `search_items_name_bm25` (pg_textsearch's `@@`) rather than from the name scans, which read the names that hold any word in score order and hold back each that lacks one (`searchBM25FewTitlesScanFor`):
on a copy of production's shape, 701,617 items, the document name scan read 25,907 names for `write the spec for legion` to answer 3, 11.8 s from a cold cache, and the read then ran past the search's 15 s bound.
Where more names hold every word, the name scans run, and stop at their depth.
When the index over every kind is available, the read uses a candidate's stored word counts (`search_items_bm25_terms`) if they give the same score as scoring its text.
The counts cover texts over 4,096 bytes.
The read measures the index's term statistics once per query by scoring probe texts made from the query's original tokens.
If counts are missing, stale, or cannot give a score, the read scores the text instead.

In [the production comparison](dispatch://INFRA-8556/artifact/infra8556-tsv2-production-txt), the token probes gave scores within 0.0001 of the text scores relative to their magnitude for all 16,867 candidates, and the first ten agreed in all 564 per-kind lists.
Those probes used tokens alone and with one extra word, not the current 40-position probe.
[An earlier timing](dispatch://INFRA-8556/artifact/infra8556-tsv-production-txt) used each candidate's stored search vector.
Neither comparison timed a lookup from `search_items_bm25_terms`.
The list's other keys (`written_at`, kind, id) order equal scores.
A name is short, and the title list scores names from their text too.
The read of those indexes is a statement of its own at the top level of its query, run before the capped count and the statement that ranks the page in the same REPEATABLE READ, READ ONLY transaction, so the three read one snapshot (`searchBM25ReadSQL`, `readBM25`, `countBM25`, `beginSearchScan`):
pg_textsearch 1.5.1, the version Cloud SQL offers, takes its ranked top-k path only there or in a subquery of its FROM, and the same ordered scan took 5.4 ms as a statement and 512 ms inside a CTE on a corpus of 74,500 items.
That statement alone runs as the tables' owner, under the rule `store.OwnerReadsSearchCandidates` that each route that searches declares, since pg_textsearch scores a text only for a role that may read the column its index covers, and no request may read `search_items`; the capped count and the page's statement run as the request.
It names no table but `pg_class`, and takes each candidate and each status comment's body from an owner-run function that applies the caller's policy (`TestTheKeywordCandidateStatementReadsNoTableItself`).
The read runs with the question as a literal and with sequential scans, bitmap scans and sorts off, set in the transaction's opening settings and set back to their defaults with the bound the read leaves (`searchParameters.readScan`, `readBM25`), since on another plan pg_textsearch answers non-matching rows at score 0 or sorts by a value one for every row;
each list of a question that ranks by a word holds only items whose vector holds one of its words.
The same settings set `default_text_search_config` to `english`, the configuration pg_textsearch requires of a Boolean scan of its indexes, which parses the left side of `@@` with that setting.
Every server that loads `pg_textsearch` below 1.6.0 must set `pg_textsearch.compress_segments` off ([Local Postgres](/legion/dispatch/server/local-postgres/) says how the local database script sets it;
the Cloud SQL instance the `gcp:Dispatch` component creates sets that flag, `newDispatchOwnInstance` in `packages/envoy/infra/gcp/dispatch_cloud.go`):
1.5.1's compressed posting reader reads a fixed 898 bytes from where a posting block starts, past the end of a segment whose last block starts near it, and every search and vacuum that reads such an index then fails with `XX000 Invalid logical page` until a `REINDEX` ([timescale/pg_textsearch#584](https://github.com/timescale/pg_textsearch/issues/584), fixed in 1.6.0;
`TestASearchReadsTheSegmentAPostingBlockNearItsEndIsSpilledTo`).
The read takes its candidates after every narrowing and the reader's visibility, so a narrowed search reads the best matches it keeps.
A question writes an operator where it writes a double quote, `websearch_to_tsquery`'s phrase mark, or where its `websearch_to_tsquery` is not the AND of each of its words read alone by `phraseto_tsquery`, as an exclusion or an `OR` makes it.
So a word Postgres reads as a phrase of its parts (`search_items`, `well-known`, `NAVI-1042`) is a plain word, and the same word in double quotes is the phrase.
One that writes a `"phrase"`, a `-word` or an `OR` matches what its `websearch_to_tsquery` matches, which `search @@` tests on the candidates of every list, the meaning list's too, and it ranks by its own words whose lexeme that tsquery's positive part (`querytree`) holds, since the English stemmer read twice changes a lexeme (`univers` becomes `univ`).
By that reading of adjacent words and of an `OR` (above), `alpha "beta gamma"` requires alpha as well as the phrase, either side of `alpha OR beta gamma` can match, and `alpha or beta gamma` is three plain words.
A question of conditions alone (`the -ferry`) lists the newest items of each kind that meet them, newest first and then by id.
Each asked kind's are read in that order through the btree index `search_items_kind_written_at` (kind, written time newest first, id) and the read stops at the kind's `contracts.SearchKindDepth`, so it tests the conditions and the reader's visibility only on the items it reads until then (`searchBM25NewestSQLFor`):
on a copy of production's shape, 701,617 items, `the -spec` read 1,420 items and tested 500 of them for visibility in 12 ms to 14 ms warm and 1.1 s from a cold cache, where one numbering of every match of every kind tested all 399,689 matches in 5.4 s to 6.1 s warm.
A search of the present answers and counts no comment or message a delete has marked:
its read and its count test each post's own `deleted_at` by its primary key for each row they take (`dispatch_search_items_statement`), and its keyword arms join only a post whose own row has no `deleted_at`, as a [search at a cut](/legion/dispatch/server/reads-at-a-past-time/#search-at-a-cut) leaves deleted posts out, since the worker rewrites a deleted post's row from the cleared body only a tick after the delete commits and the cleared row's empty vector still meets a question of conditions alone (`the -ferry`).

Meaning search embeds with Cohere Embed v4 at the place `DISPATCH_EMBEDDER` names:
AWS Bedrock (`bedrock`, the default, on the AWS SDK's own region and credentials) or Azure AI Foundry (`azure`, the `DISPATCH_AZURE_*` settings, with the deployment's API key or a keyless sign-in that exchanges a federated token with Microsoft Entra).
Bedrock with no AWS region logs `dispatch: meaning search unavailable` and leaves meaning search off;
then, and whenever the query's embedding fails, a search that needs meaning answers by keyword alone with `degraded: embedder_unavailable`.
A local harness embeds without a model service:
`DISPATCH_DEV_EMBEDDER=1`, which the server reads only beside `DISPATCH_DEV_SIGNIN=1`, hashes a text's words into a vector in the process (`embed/dev.go`), so two texts rank near each other by the words they share and nothing else.
Each vector records its embedder's identity in `embeddings.model`, `us.cohere.embed-v4:0` on Bedrock and `azure:<endpoint host>/<deployment>` on Azure, and search compares a query vector only with stored vectors of its own identity.
An issue's embedding text joins its title with its latest primary document version, or uses its title alone while the document is blank.
The [embedding queue package](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/embedqueue) defines enqueueing.
Other embedded content uses windows of its blocks.
No write writes them: a document's version write and a comment's, a message's or an ask's own write record the blocks and mark their owner owed its windows in the same transaction, and the block-index tick's window arm writes them within a tick, in a transaction of its own.
So a write holds its owner's lock for its own rows alone, and a comment's and a document's windows appear one reconciliation tick after the write rather than within it.
At a past time, this build reads ask and message windows by meaning, not comment or document windows.
Until comments and documents have vector indexes of their own, a search of the present reads only the windows of the comments and documents its keyword arms find, within each kind's window budget (above).
A window holds at most 1,200 characters of block text, a heading starts a new one, and its text is the context that gives those blocks their meaning - the document's title and the heading above, the issue's title for a comment or a message, the question for an ask's part - and then the blocks themselves, so a passage at the end of a long document carries a vector of its own.
The [block-index tick](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/block_index.go) writes the windows of every owner whose blocks a write recorded since it last windowed it, gives windows to every owner that holds blocks and no window of them, and, once an owner's window carries a vector of its current text, deletes that owner's whole-text embeddings row.
A new spec version schedules embedding work again.
This lets meaning search and the related-item check below find an issue with a terse title by what its spec says.
With an embedder configured, a process whose roles include `worker` repairs embedding coverage automatically, so a deployment needs no manual backfill.
The [embedding queue package](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/embedqueue) defines repair timing, identity checks and coordination.
Only the block index decides which windows exist.
>>>>>>> source
A repair that invented a window could embed text no reader can reach.
<<<<<<< base
Block windows give a passage late in a long document its own vector rather than relying on one vector for the whole text.
Before the active identity's repair drops another identity's vectors of text that is not blank, or retries its dead rows of such text that has not changed, the configured embedder must answer successfully, through the queue or a canary.
Otherwise a bad deployment name or credential could remove the only available vectors.
Embedding repair keeps checking for other identities because a process with the earlier configuration can keep embedding during a roll, and the scan does not select its completed vectors.
It also keeps recording issues' inputs, because until a run records an issue's new ones, later changes of its embeddings row can build and hash its text.
Checking the recorded inputs of 335 issues with nothing to repair took about 5 ms on a test database, against 150 ms to hash every issue's text.
An issue written with its embedding triggers disabled keeps its old embedding text until a title or spec write, or until a whole repair pass: one runs when a `worker` process with an embedder starts, and again after a failed one.
Coverage repair runs separately from queue draining so a large repair does not stop the queue embedding rows already added.
The queue's two loops each take a connection mark of their own (`poolguard.ForConcurrentRead`), because the pool refuses a second connection to a caller whose mark says that it holds one, and loops that shared a mark would refuse each other while either had a cursor open.

Counts run even without an embedder because counted writes do not depend on embedding being configured.
Coverage deltas avoid making every write contend on the same counter row.
The recount runs on a timer and checks source rows to include writes made with triggers disabled or under `session_replication_role = replica`; window kinds are counted from their embedding rows, not rebuilt from owners.
||||||| f6f9f244
A server with no embedder runs no pass.
Before repair drops another identity's vectors or re-admits its dead rows, the configured embedder must answer successfully:
an embedding this process's queue made has succeeded, or, when none has yet and such rows exist, the pass embeds a short fixed canary text and it succeeds.
Until then the pass leaves those vectors and dead rows as they are and logs one WARN naming the identity, the canary's error and how many of each it left, so a misnamed Azure deployment (which answers `404 DeploymentNotFound`) or a refused credential drops nothing, and a throttled canary waits too;
a pass with no such rows calls the embedder not at all.
Repair continues to check for identity changes while the process runs.
The [embedding queue package](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/embedqueue) defines the retry schedule and how repairs coordinate with live writes and other processes.
The search coverage report describes embedding freshness, failures and the oldest wait for work.
It distinguishes kinds that search does not index from covered kinds with nothing left to embed.
The report counts the items of every project, so it answers only a caller that may read every project, and `404 NOT_FOUND` to any other, before reading any count.
This includes a restricted member or a login with no `people` row that cannot see every public project, even while no project is private.
The coverage report includes a session count from `route_roster`.
The [HTTP API reference](/legion/dispatch/reference/api/) defines the report and its retryable refusals.
The [embedding queue package](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/embedqueue) defines coverage storage and read bounds.

Coverage reconciliation checks source rows, including writes made with triggers disabled or under `session_replication_role = replica`.
=======
A server with no embedder runs no pass.
Before repair drops another identity's vectors or re-admits its dead rows, the configured embedder must answer successfully:
an embedding this process's queue made has succeeded, or, when none has yet and such rows exist, the pass embeds a short fixed canary text and it succeeds.
Until then the pass leaves those vectors and dead rows as they are and logs one WARN naming the identity, the canary's error and how many of each it left, so a misnamed Azure deployment (which answers `404 DeploymentNotFound`) or a refused credential drops nothing, and a throttled canary waits too;
a pass with no such rows calls the embedder not at all.
Repair continues to check for identity changes while the process runs.
The [embedding queue package](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/embedqueue) defines the retry schedule and how repairs coordinate with live writes and other processes.
The search coverage report describes embedding freshness, failures and the oldest wait for work.
It distinguishes kinds that search does not index from covered kinds with nothing left to embed.
The report answers only a caller that may read every project, and `404 NOT_FOUND` to any other, before reading any count.
This includes a restricted member or a login with no `people` row that cannot see every public project, even while no project is private.
While no project is private and the caller is not a restricted member, the report reads the counts that the writes keep.
In every other case it counts the rows that the caller may read, so a row hidden from the caller changes no count, no status and no age.
The coverage report includes a count of the sessions in `route_roster` that the caller may see.
The [HTTP API reference](/legion/dispatch/reference/api/) defines the report and its retryable refusals.
The [embedding queue package](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/embedqueue) defines coverage storage and read bounds.

Coverage reconciliation checks source rows, including writes made with triggers disabled or under `session_replication_role = replica`.
>>>>>>> source
After such writes, the report can count too many or too few items until the next recount ends.
A change to the window recount's index predicates or regex form requires rebuilding the matching indexes.
Group window classes by kind position rather than kind so grouping cannot use the order of a kind index.
The report names unindexed kinds separately so a reader does not mistake them for covered kinds with nothing left to embed.
Keep the window-kind regex without a common fixed prefix so a btree on kind cannot select the recount's rows.
Do not choose that plan from table statistics: hash equality within a row and stale visibility estimates can select far slower scans.
The coverage report and the window recount disable sort, parallel workers and JIT so estimates do not introduce a sorted aggregate, a slower parallel plan or compilation work absent from their measurements.
Index scans remain enabled because oldest-wait probes need the first matching index entry.

A queue must start after its process registers so processes starting with different embedders agree on one active identity rather than dropping each other's vectors.
A process with a different identity can return keyword-only results without a degradation mark because search compares only vectors of its own identity.
After an identity change, meaning search finds only text embedded under the new identity until the queue catches up, and a search at a past time never finds by meaning what was embedded again after that time; the absence of a degradation mark does not prove complete coverage.
During such a change, with the roles in processes of their own, no queued item is embedded from the stop of the last old `worker` process to that of the last old process: the work waits in the queue.
An `api` process still embeds search queries with its own embedder.

A model change on Azure takes a new deployment name or endpoint host, since the embedder's identity names the host and the deployment, not the model behind them.
Background embedding shares one token bucket across processes because a provider's quota belongs to the account or deployment, not one process; a call whose reservation fails goes out without it.
With different ceilings, the shared bucket refills no faster than the larger ceiling; this does not turn a token bucket's burst allowance into a strict per-minute cap.

The keyword-history fill runs under a renewable duty hold, so that one process fills at a time.
After a batch that read events and succeeded, it rests as long as the batch ran, to keep to at most half of one backend's time.
The fill rereads a held event horizon because a transaction that rolls back sends no notification.
A missed hold-release notification costs a process that waits for the fill's hold the time until its next try; a holder that died is replaced only when its hold expires.
The keyword-history fill's lease-pool reservations keep a batch from waiting behind requests and its hold renewal from waiting behind a batch.

Coverage fold and recount take one transaction-scoped lock, so a fold cannot add deltas to a base that the recount is replacing, and two processes take turns without a lease.
Keep the coverage bitmap budget large enough to avoid lossy rechecks of blank-text predicates, rather than relying on estimates of the embedded share.
Coverage repair takes no pass lease because the two configurations in a rolling release must each run their own repair rather than let the older process stand in for the newer one.

### Ranking and paging

A search finds an issue with a terse title by what its spec says, and BM25 can rank the longer issue text below the spec document.
Hits that score alike are ordered by recency and id, so that consecutive offsets walk one ranking once while neither the corpus nor its ranking changes.
A page that another reading answers, such as keywords alone, has another ranking, so a hit can repeat or be missed between it and the next.
Adding an issue that is not itself a hit, which `DISPATCH_SEARCH_ADDED_ISSUES` turns on, is never done for broadened reads, or for operator queries because checking the issue's conditions would require reading its search vector.
Go normalizes issue-key forms so the statement can join by the `issues` primary key instead of testing a pattern against every issue.
Keep the page's project in `number_project`, not `project`, so a bare issue number can prefer that project without narrowing the search to it.
Past-time search divides the fused scores of hits not promoted by key by `searchFusionK + 1` to retain the published `rank` scale.
Without a status, author or `updated_since` filter, and with words to rank by, it leaves out deleted posts by an anti-join on the partial index of deleted ids, so that it reads far fewer posts' rows before it ranks the matches: 38,588 matched comments took 1.7 s of a first run to read.

The scoped count and the condition-word function set `work_mem` to 16 MB because a lossy bitmap must recheck query words on heap rows: 0.72 s at 4 MB against 86 ms at 16 MB to count 50,001 rows, and 1.56 to 2.36 s against 0.17 to 0.31 s for eight scoped counts.
The measured scoped counts do not improve at 32 or 64 MB over 16 MB; 8 MB is unmeasured.
Measurements of the meaning statements of 16 searches that name a project, at 4 and 16 MB, return the same pages, in the same order and time, so they do not justify raising the meaning statements' budget.
Measure an all-project count that is filtered, or whose reader sees few projects, before extending the 16 MB to it.
An unfiltered count for a reader of most projects reaches its cap early when its words are common and no condition narrows it, so it needs no higher budget.
The count runs after the BM25 read ends, so that one read transaction holds one of the two large bitmaps at a time.
A bitmap can take more memory than PostgreSQL's estimate, because its page table doubles as it grows: at most about 36 MiB where the estimate meets 16 MB.
For a reader who cannot see every project, the count tests the visible text of a generated status comment and not its stored text, which can name what the reader may not see.

[`work_mem`](https://www.postgresql.org/docs/18/runtime-config-resource.html#GUC-WORK-MEM) is a per-operation memory budget, not a hard allocation limit or a limit on a statement's total memory.
Hash operations use `work_mem` times `hash_mem_multiplier` (2 by default); pgvector's iterative HNSW scans use `work_mem` times `hnsw.scan_mem_multiplier` (1 by default), and `hnsw.max_scan_tuples` (20,000 by default) can end one first.
The count's matching-row cap does not bound the work of building its bitmap.

Search's meaning statements inline `q`, the one-row query-parameter CTE, and use a custom plan for each execution, so costing can see the bound project and inactive filters even after the connection caches the prepared statement.
The past-time keyword statement for comments and documents alone inlines `q` too unless the caller asked for `keywords_only`, so Query Insights lists it under another statement hash than the other past-time statement.
In a search of the present, a walk of a vector index that ends short of its limit while more rows match is replaced by an exact sort, so that it never gives fewer candidates than an exact read.
Its window arms look up each owner by primary key, so that the join does not compare every window with every owner.
Measure a ranking or latency change on a copy of the production corpus, in a `builds` Job as the evaluation account, with `scripts/search-measure/copy_run.py` ([The copy run](https://github.com/cybermonklabs/legion/blob/main/scripts/search-measure/README.md#the-copy-run)).
On a copy of a production export `search_items` is empty, so the keyword half measures nothing there.
The API test's synthetic corpus does not measure production scale.

### Ranking without pg_textsearch

A PostgreSQL that does not offer the extension `pg_textsearch`, as Aurora PostgreSQL does not, ranks the keyword half of a search with PostgreSQL's built-in text search.
[Dispatch's architecture record](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/ARCHITECTURE.md) says why the database alone decides the ranking, with no setting for it.
Dispatch refuses to start on a database that holds the extension while its server does not load the library, because every read and write of a table with a `bm25` index would fail there.
The built-in read ranks every match of the query's words with no cap, so a search with many matches can pass the statement's bound and answer `503 SEARCH_TIMEOUT`.
Keep the access rule inside the built-in read, before its limit, so that a row the reader may not read changes nothing in the answer.
PostgreSQL limits one vector to 1 MiB, so a document whose body leaves no room for its name has a vector of its body alone.

### Moving a database to BM25

A database that ranks with the built-in text search moves to BM25 once its server loads `pg_textsearch`:

1. Install `pg_textsearch` on the server and add it to `shared_preload_libraries`.
   Below version 1.6.0, also set `pg_textsearch.compress_segments` to off.
   On Cloud SQL, which offers the extension on PostgreSQL 17 and 18, set the database flag `cloudsql.enable_pg_textsearch` to `on`.
   `gcloud sql instances patch --database-flags` replaces the whole list, so name every flag that the instance keeps.

2. Restart the server, then restart Dispatch.
   The boot creates the extension.
   Where its login may not, the boot logs `CREATE EXTENSION pg_textsearch`, which an administrator runs in Dispatch's database before one more restart of Dispatch.
   Where the server refuses the extension for another reason, such as a lock timeout, the boot's line `dispatch: keyword search ranks with PostgreSQL's built-in text search` gives the refusal as its `reason`: mend that, then restart Dispatch again.

3. Wait, in a `worker` process's log, for `dispatch: keyword search ranks with BM25`, or for `dispatch: this process ranks with BM25 now`, whose move the next boot ends.
   Until every search index is built, a restarted process answers a search of the present that has words to rank from the built-in read, and the answer carries `degraded: indexes_building`, or the mark that its meaning half already set.

With `pg_textsearch` below 1.7.0, a database that moved with items in it needs one [repack of `search_items`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#repacking-search_items-after-a-bm25-index-build) once its indexes are built.

Before you stop using BM25, agree it with the owner of every other database of the server that holds the extension, because these steps delete that application's BM25 indexes too.
To stop using BM25, stop Dispatch and run `DROP EXTENSION pg_textsearch CASCADE` in every database of the server that holds the extension, while the server still loads the library; where it no longer does, load it again first.
Then take the library out of `shared_preload_libraries`, or on Cloud SQL set `cloudsql.enable_pg_textsearch` to `off`, restart the server and start Dispatch.
On an instance that `gcp:Dispatch` made, that lasts only until the component's next apply of the instance, which sets the flag to `on` again.
After the drop, do not roll back to a build from before the built-in ranking.

### Search records

<<<<<<< base
Use search records for query text and fallback diagnosis because the access log deliberately omits query text.
Records whose `pipeline_version` differs come from another build, embedder or embedded-text version.
In a record that a build from before the BM25 ranking stored, `broadened` marks a second search over the question's rarest words, whose steps are `rarest_words` and `broadened_statement`.
The `fallback_reason` `embed_timeout` also marks a search that ended its embedding to keep `searchEmbedWaitReserve` for the page statement.
`embed_cancelled` is the search's own end, as when a person types on or an answer run's deadline passes.
An interactive search whose wait for a meaning slot ran out has no `fallback_reason`; its `shape` is `keyword-busy`.
Replace invalid UTF-8 and NUL in recorded text because PostgreSQL text cannot store them.
Keep result text out of the record and bound its query text so a record stays within its storage budget.
When paging search records to a window's end, keep that end at least the search's duration plus `searchRecordStoreTimeout` before the read, because records are inserted after answers.
Keep `searchRecordsWindowMax` small, because each page tests every record of its window.
Retry an opened-hit report that arrived before its search record under a new key so a stored `404` is not replayed.
||||||| f6f9f244
**Each search keeps a record** (`search_records`, [migration `20261130120654`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261130120654_search_records.up.sql)).
The [access log](/legion/dispatch/server/access-log/) holds no query text, so the record is what says, for 90 days, what a search asked, where it came from, why it fell back to keywords and how long each of its steps took.
Every search `runSearch` handles stores exactly one: each search of `GET /api/v1/search`, `GET /api/v1/search/results` and `GET /api/v2/search-results`, whose path is the record's `source`, and each search the [answerer](/legion/dispatch/server/answering-a-question/) makes for an answer run, whose `source` is `answerer`.
A route search's id is made at its handler's entry, before the search runs, and each of the three routes' answers carries it as `search_id`, a member a client built before it ignores and an answer of a build before it does not carry.
A record names the search's authenticated origin (`caller_kind` and `caller_id`, from `searchorigin.Caller`), and its `client`, the request's `User-Agent`, each cut to 256 bytes as the line cuts it (`accesslog.Clip`); where either holds text a database column cannot store, every run of bytes that are not UTF-8, and every U+0000, is replaced by U+FFFD before the cut (`text.StorableReplacement`), so a `User-Agent` such as Latin-1's `é` still stores its record;
an answerer search names the caller and the client of the request that asked the question (`searchorigin.ForAnswerRun`).
It holds the words, made storable the same way and cut to their first 1,000 UTF-16 units (`contracts.SearchQueryMax`, the longest query a search route takes), with `words_cut` true where the search's words were longer, as an answerer search's can be: a question holds up to 2,000 units and the model's later queries have no bound, and the cut keeps every row within 9,000 bytes and changes nothing the search ran or answered.
It holds in `filters` what the search narrowed by, each left out where it named none: the first 10 projects it names with `project_count`, how many it names, `number_project`, `status`, `author`, the window's `since` and `until`, the kinds, and `as_of`, the cut of a search at a past time.
It holds `keywords_only`, `page_limit`, `page_offset`, `total` (null where `runSearch` failed; a failure after it answered keeps its total), `broadened`, the answer's `query.broadened`: true where no item the search kept met the conditions its question writes and its bm25 read found items when it read the question's words again as plain words (Search, above), false for every other search, a search at a past time's included, and true as well in the records that builds before the BM25 ranking stored of searches that ran a second search over the question's rarest words, and `shape`, the statement's shape as the request line names it (`keyword`, `keyword-busy`, `meaning-every`, `none` and the rest).
It holds the ranked results as each result's kind and id in rank order, with no title, snippet or other text, so the largest row stays under 9,000 bytes.
`fallback_reason` is why the meaning half fell back to keywords, read from the contexts and not from the error's text, and null where it did not:
`no_embedder`; `embed_timeout`, the query embedding's own 3 s bound ended it, or a search of the present ended it when only the 1.7 s its bound keeps for the page statement was left (`searchEmbedWaitReserve`), since it waits for the embedding inside the transaction its read opened; `embed_cancelled`, the search's own context ended while it embedded, as when a person types on in the command bar or an answer run's deadline passes; or `embed_failed`, an embedder's error or a wrong number of vectors.
The fifth, `meaning_timeout`, is a meaning statement that reached its bound followed by the one keyword read after it (`runMeaningSearchWithFallback`): at the present the statement's 15 s bound and a read of at most 1 s, at a cut 9 s and 6 s (`searchKeywordBudgetAtACut`), and with `DISPATCH_SEARCH_HEDGE_AFTER` set a search of the present runs the read beside the statement instead (`runHedgedMeaningSearch`); whatever that read found, the search that answers the read's hits with `degraded: "meaning_timeout"` and the one that answers `503 SEARCH_TIMEOUT` because it found none both hold it, and a search with under 1 ms left for the read runs none and holds no reason.
A search that found all four meaning slots held through its 2 s wait and answered by its keyword half alone holds none: the record names that fallback by its `shape`, `keyword-busy`, and its `meaning_slot` step, which ends `timed_out`.
Its answer carries the value an embedder failure's answer carries (A search that finds every meaning slot held, above), which every released client reads as keyword-only, so the record's `shape` is what tells a busy search (`keyword-busy`) from one whose embedder failed (`keyword-degraded`).
The access log's `search_shape` is `keyword-busy` for this fallback too, at a past time as at the present.
`embedder` and `text_version` name the vector set the meaning statement read, the embedder's identity and `refs.EmbeddedTextVersion`, and are both null for a search that read none: a keyword-only one, one that fell back, and one that ran no statement.
`steps` lists each step that ran, in the order it began, as `{name, us, outcome}`; [`api/search_record.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/search_record.go) defines the current step names and outcomes, and the `path` the `bm25_read` step holds.
The `bm25_read` step's time covers the second read of a broadened search as well as the first, since both run inside that read.
A record an older build stored can also hold `rarest_words` and `broadened_statement`, the steps of its second search over the question's rarest words.
While keyword indexes are missing, `runSearch` records `search_indexes` before the search statements: its time covers the catalog read and queue drain, and its outcome is `indexes_building` even when another degraded mark takes precedence in the answer.
No two steps overlap but a search of the present's `embed`, which runs beside its `bm25_read`, so the other steps' sum is at most `total_us`, which for a route search is its handler's whole time.
`status` is `ok`, `timed_out` (a statement its bound ended, which a route answers `503 SEARCH_TIMEOUT`), `canceled` (the search's own context ended) or `failed`, a failure after `runSearch` answered included;
`http_status` is the status the route wrote, 499 where the request's access-log line names 499 (a failure that was its client's own close, `accesslog.MarkedClosedByClient`), and null for an answerer search.
`pipeline_version` is the first 16 hex characters of the SHA-256 of what a search rests on beside the data, the build's commit, the embedder's identity and the embedded text's version (`searchPipelineInputs`), which the server computes once as it starts, so a reader of two days of records tells one pipeline's searches from another's.

A route search's record is stored once its handler has written its answer, with the status it wrote, and an answerer search's when `runSearch` returns, each in one insert on the server's background work, which a shutdown waits for (`storeSearchRecord`).
So no answer waits on the insert, a search whose client went away still stores its record, and a [search at a past time](/legion/dispatch/server/reads-at-a-past-time/#search-at-a-cut) stores its own current time.
A request refused before `runSearch` takes it, a `400` of its parameters or `409 AS_OF_SEARCH_NOT_FILLED`, stores none.
A record that cannot be stored is counted in `envoy_dispatch_search_record_failures_total` on [`/metrics`](/legion/dispatch/running-dispatch/#metrics) and logged at WARN with its id, its source and the store's error (`dispatch: a search's record could not be stored; the search answered as it would have`), and the search answers as it would have.
The three search routes stay reads (`readWritesNothing`), so a read-only token still searches and its searches are recorded too: the record's insert is one of the writes a read may make (`read_classes.go`).

A signed-in caller reads the records it may see through `GET /api/v1/search-records`, one row of the table served at `/api/v2/search-records` too, so `dispatch api` reads it at `/api/v1`.
It lists the records whose `searched_at` is in `[from, to)`, oldest first, a page of `limit` (1 to 500, 100 by default) at a time from a position, `after` or `before` an item's `searched_at,id`, with the exact `total` the window and the filters keep.
`from` and `to` are required and at most 24 hours apart (`searchRecordsWindowMax`): a request without both, or with a wider window, is `400 SEARCH_RECORDS_WINDOW_OVER_24_HOURS`, so no read counts or scans more than one day of records.
`searched_at` is when a search began, and its record is stored once it has answered, up to 30 s after that answer (`searchRecordStoreTimeout`), so a read that pages to the end of a window ends that window at least the search's own time plus 30 s before now to miss no record still being stored.
`caller_kind`, `client_prefix` (the client's start, compared as written), `source`, `keywords_only`, `fallback_reason` (`none` for the records that hold no reason, `keyword-busy` searches among them) and `status` each keep the records they name, and `real_callers=true` keeps the searches of real callers alone.
Each item carries every column of its record, `less_embed_us`, `real_caller`, its results by rank, and the hits a person opened from it, oldest first.
The route's entry in the [HTTP API reference](/legion/dispatch/reference/api/) says what `embed_us` and `less_embed_us` hold (`route_api_v2_search-records+get.go`).
A real caller is the answerer, a person (`caller_kind` `user`) or an agent session, told by its client: one that starts with `dispatch/`, `pi-envoy/`, `claude-envoy/`, `codex-envoy/` or `Bun/` (`realCallerClientPrefixes`), and not `dispatch-client/`, the search quality probe's `dispatch-search-quality/` or the Go and Python defaults test clients send.
One statement holds the rule (`realCallerSQL`), which the filter and each item's `real_caller` both read, so it is decided when a record is read and not when it is stored: a client the list gains reads as an agent session's in the records already stored too.
A reader reads a record under the rules that hold every other record (`searchRecordSeenSQL`): a record whose filters name projects (the projects it keeps and its `number_project`) only where the reader sees each of them (`access.ProjectClause`, `access.HiddenPrivateProjectClause`), and one whose search named more projects than the 10 it keeps only where the reader sees every project of the deployment, judged at the read, since the record cannot name the rest; a record that names none only where the reader is no restricted member (`access.OpenClause`); a record whose caller names a person - a browser (`user`), a personal agent token (`token`, by its owner) or a broker token acting for a person (`broker-token`, by that person, not `service:` or a results token's `ci-results:` session) - only where the reader may see that person (`access.PersonClause`); and a record of a session only where the reader may see that session (`access.SessionClause`); any other caller adds no rule.
A record the reader may not see is neither listed nor counted in `total`.
A listed record shows its words, filters, caller and client, but a result or an opened hit names its kind, id, `dispatch://` address, owner and title only where the reader may see it: its node resolves for the reader (`refs.TargetNodes`) and the reader sees its project (`access`).
Every other, one gone since the search included, is listed by its rank alone.
The route answers the present alone (`asOfNoHistory`): it takes no `as_of`, and refuses a read-only token that carries a cut `403 AS_OF_TOKEN_NOT_SERVED`.

The dashboard's command bar reports each result a person opens from it through `POST /api/v1/search-records/{id}/opened-hits`, or its `/api/v2` path: the `search_id` of the answer the bar's list shows, and the hit's `kind`, `id` and `rank`, its 1-based place in that answer's `results` plus the answer's `offset`, not its place on screen.
Dispatch stores one row of `search_opened_hits` for each request it takes, and only for the caller's own search where the record holds that hit at that rank:
another caller's search is `403 SEARCH_RECORD_NOT_YOURS`, a hit the record does not hold at that rank `409 OPENED_HIT_NOT_AT_RANK`, and an id no record has `404 SEARCH_RECORD_NOT_FOUND`, and each stores nothing.
A search stores its record after its answer, so a hit opened at once can arrive first and be refused as unknown;
the bar then sends it once more a second later under a new `Idempotency-Key`, since Dispatch [keeps a `4xx` under its key](/legion/dispatch/server/keyed-writes/) and would answer the first key with that refusal again.

A record is kept 90 days after its search, its opened hits with it: each pass of the [maintenance sweep](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/maintenance.go) deletes, in one statement, the 1,000 oldest records whose `searched_at` is more than 90 days before the database's clock, oldest first, and their opened hits by cascade (`sweepSearchRecords`).
A pass that finds more leaves them to the next a minute later, so the sweep deletes up to 1.44 million records a day.
=======
**Each search keeps a record** (`search_records`, [migration `20261130120654`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261130120654_search_records.up.sql)).
The [access log](/legion/dispatch/server/access-log/) holds no query text, so the record is what says, for 90 days, what a search asked, where it came from, why it fell back to keywords and how long each of its steps took.
Every search `runSearch` handles stores exactly one: each search of `GET /api/v1/search`, `GET /api/v1/search/results` and `GET /api/v2/search-results`, whose path is the record's `source`, and each search the [answerer](/legion/dispatch/server/answering-a-question/) makes for an answer run, whose `source` is `answerer`.
A route search's id is made at its handler's entry, before the search runs, and each of the three routes' answers carries it as `search_id`, a member a client built before it ignores and an answer of a build before it does not carry.
A record names the search's authenticated origin (`caller_kind` and `caller_id`, from `searchorigin.Caller`), and its `client`, the request's `User-Agent`, each cut to 256 bytes as the line cuts it (`accesslog.Clip`); where either holds text a database column cannot store, every run of bytes that are not UTF-8, and every U+0000, is replaced by U+FFFD before the cut (`text.StorableReplacement`), so a `User-Agent` such as Latin-1's `é` still stores its record;
an answerer search names the caller and the client of the request that asked the question (`searchorigin.ForAnswerRun`).
It holds the words, made storable the same way and cut to their first 1,000 UTF-16 units (`contracts.SearchQueryMax`, the longest query a search route takes), with `words_cut` true where the search's words were longer, as an answerer search's can be: a question holds up to 2,000 units and the model's later queries have no bound, and the cut keeps every row within 9,000 bytes and changes nothing the search ran or answered.
It holds in `filters` what the search narrowed by, each left out where it named none: the first 10 projects it names with `project_count`, how many it names, `number_project`, `status`, `author`, the window's `since` and `until`, the kinds, and `as_of`, the cut of a search at a past time.
It holds `keywords_only`, `page_limit`, `page_offset`, `total` (null where `runSearch` failed; a failure after it answered keeps its total), `broadened`, the answer's `query.broadened`: true where no item the search kept met the conditions its question writes and its bm25 read found items when it read the question's words again as plain words (Search, above), false for every other search, a search at a past time's included, and true as well in the records that builds before the BM25 ranking stored of searches that ran a second search over the question's rarest words, and `shape`, the statement's shape as the request line names it (`keyword`, `keyword-busy`, `meaning-every`, `none` and the rest).
It holds the ranked results as each result's kind and id in rank order, with no title, snippet or other text, so the largest row stays under 9,000 bytes.
`fallback_reason` is why the meaning half fell back to keywords, read from the contexts and not from the error's text, and null where it did not:
`no_embedder`; `embed_timeout`, the query embedding's own 3 s bound ended it, or a search of the present ended it when only the 1.7 s its bound keeps for the page statement was left (`searchEmbedWaitReserve`), since it waits for the embedding inside the transaction its read opened; `embed_cancelled`, the search's own context ended while it embedded, as when a person types on in the command bar or an answer run's deadline passes; or `embed_failed`, an embedder's error or a wrong number of vectors.
The fifth, `meaning_timeout`, is a meaning statement that reached its bound followed by the one keyword read after it (`runMeaningSearchWithFallback`): at the present the statement's 15 s bound and a read of at most 1 s, at a cut 9 s and 6 s (`searchKeywordBudgetAtACut`), and with `DISPATCH_SEARCH_HEDGE_AFTER` set a search of the present runs the read beside the statement instead (`runHedgedMeaningSearch`); whatever that read found, the search that answers the read's hits with `degraded: "meaning_timeout"` and the one that answers `503 SEARCH_TIMEOUT` because it found none both hold it, and a search with under 1 ms left for the read runs none and holds no reason.
A search that found all four meaning slots held through its 2 s wait and answered by its keyword half alone holds none: the record names that fallback by its `shape`, `keyword-busy`, and its `meaning_slot` step, which ends `timed_out`.
Its answer carries the value an embedder failure's answer carries (A search that finds every meaning slot held, above), which every released client reads as keyword-only, so the record's `shape` is what tells a busy search (`keyword-busy`) from one whose embedder failed (`keyword-degraded`).
The access log's `search_shape` is `keyword-busy` for this fallback too, at a past time as at the present.
`embedder` and `text_version` name the vector set the meaning statement read, the embedder's identity and `refs.EmbeddedTextVersion`, and are both null for a search that read none: a keyword-only one, one that fell back, and one that ran no statement.
`steps` lists each step that ran, in the order it began, as `{name, us, outcome}`; [`api/search_record.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/search_record.go) defines the current step names and outcomes, and the `path` the `bm25_read` step holds.
The `bm25_read` step's time covers the second read of a broadened search as well as the first, since both run inside that read.
A record an older build stored can also hold `rarest_words` and `broadened_statement`, the steps of its second search over the question's rarest words.
While keyword indexes are missing, `runSearch` records `search_indexes` before the search statements: its time covers the catalog read and queue drain, and its outcome is `indexes_building` even when another degraded mark takes precedence in the answer.
No two steps overlap but a search of the present's `embed`, which runs beside its `bm25_read`, so the other steps' sum is at most `total_us`, which for a route search is its handler's whole time.
`status` is `ok`, `timed_out` (a statement its bound ended, which a route answers `503 SEARCH_TIMEOUT`), `canceled` (the search's own context ended) or `failed`, a failure after `runSearch` answered included;
`http_status` is the status the route wrote, 499 where the request's access-log line names 499 (a failure that was its client's own close, `accesslog.MarkedClosedByClient`), and null for an answerer search.
`pipeline_version` is the first 16 hex characters of the SHA-256 of what a search rests on beside the data, the build's commit, the embedder's identity and the embedded text's version (`searchPipelineInputs`), which the server computes once as it starts, so a reader of two days of records tells one pipeline's searches from another's.

A route search's record is stored once its handler has written its answer, with the status it wrote, and an answerer search's when `runSearch` returns, each in one insert on the server's background work, which a shutdown waits for (`storeSearchRecord`).
So no answer waits on the insert, a search whose client went away still stores its record, and a [search at a past time](/legion/dispatch/server/reads-at-a-past-time/#search-at-a-cut) stores its own current time.
A request refused before `runSearch` takes it, a `400` of its parameters or `409 AS_OF_SEARCH_NOT_FILLED`, stores none.
A record that cannot be stored is counted in `envoy_dispatch_search_record_failures_total` on [`/metrics`](/legion/dispatch/running-dispatch/#metrics) and logged at WARN with its id, its source and the store's error (`dispatch: a search's record could not be stored; the search answered as it would have`), and the search answers as it would have.
The three search routes stay reads (`readWritesNothing`), so a read-only token still searches and its searches are recorded too: the record's insert is one of the writes a read may make (`read_classes.go`).

A signed-in caller reads the records it may see through `GET /api/v1/search-records`, one row of the table served at `/api/v2/search-records` too, so `dispatch api` reads it at `/api/v1`.
It lists the records whose `searched_at` is in `[from, to)`, oldest first, a page of `limit` (1 to 500, 100 by default) at a time from a position, `after` or `before` an item's `searched_at,id`, with the exact `total` the window and the filters keep.
`from` and `to` are required and at most 24 hours apart (`searchRecordsWindowMax`): a request without both, or with a wider window, is `400 SEARCH_RECORDS_WINDOW_OVER_24_HOURS`, so no read counts or scans more than one day of records.
`searched_at` is when a search began, and its record is stored once it has answered, up to 30 s after that answer (`searchRecordStoreTimeout`), so a read that pages to the end of a window ends that window at least the search's own time plus 30 s before now to miss no record still being stored.
`caller_kind`, `client_prefix` (the client's start, compared as written), `source`, `keywords_only`, `fallback_reason` (`none` for the records that hold no reason, `keyword-busy` searches among them) and `status` each keep the records they name, and `real_callers=true` keeps the searches of real callers alone.
Each item carries every column of its record, `less_embed_us`, `real_caller`, its results by rank, and the hits a person opened from it, oldest first.
The route's entry in the [HTTP API reference](/legion/dispatch/reference/api/) says what `embed_us` and `less_embed_us` hold (`route_api_v2_search-records+get.go`).
A real caller is the answerer, a person (`caller_kind` `user`) or an agent session, told by its client: one that starts with `dispatch/`, `pi-envoy/`, `claude-envoy/`, `codex-envoy/` or `Bun/` (`realCallerClientPrefixes`), and not `dispatch-client/`, the search quality probe's `dispatch-search-quality/` or the Go and Python defaults test clients send.
One statement holds the rule (`realCallerSQL`), which the filter and each item's `real_caller` both read, so it is decided when a record is read and not when it is stored: a client the list gains reads as an agent session's in the records already stored too.
A reader reads a record under the rules that hold every other record (`searchRecordSeenSQL`): a record whose filters name projects (the projects it keeps and its `number_project`) only where the reader sees each of them (`access.ProjectClause`, `access.HiddenPrivateProjectClause`), and one whose search named more projects than the 10 it keeps only where the reader sees every project of the deployment, judged at the read, since the record cannot name the rest; a record that names none only where the reader is no restricted member (`access.OpenClause`); a record whose caller names a person - a browser (`user`), a personal agent token (`token`, by its owner) or a broker token acting for a person (`broker-token`, by that person, not `service:` or a results token's `ci-results:` session) - only where the reader may see that person (`access.PersonClause`); and a record of a session only where the reader may see that session (`access.SessionClause`); any other caller adds no rule.
A record the reader may not see is neither listed nor counted in `total`.
A listed record shows its words, filters, caller and client, but a result or an opened hit names its kind, id, `dispatch://` address, owner and title only where the reader may see it: its node resolves for the reader (`refs.TargetNodes`) and the reader sees its project (`access`).
Every other, one gone since the search included, is listed by its rank alone.
That is what the caller who made the search reads, and a reader who sees every project (`searchRecordWholeSQL`).
Any other reader gets what was asked and the hits that they see, numbered as if the search had found no other, and every other field empty whatever the search found (`toOthers`): a total, a time or a step can tell that a search found an item hidden from them.
The filters `fallback_reason` and `status` go by that empty value.
The route answers the present alone (`asOfNoHistory`): it takes no `as_of`, and refuses a read-only token that carries a cut `403 AS_OF_TOKEN_NOT_SERVED`.

The dashboard's command bar reports each result a person opens from it through `POST /api/v1/search-records/{id}/opened-hits`, or its `/api/v2` path: the `search_id` of the answer the bar's list shows, and the hit's `kind`, `id` and `rank`, its 1-based place in that answer's `results` plus the answer's `offset`, not its place on screen.
Dispatch stores one row of `search_opened_hits` for each request it takes, and only for the caller's own search where the record holds that hit at that rank:
another caller's search is `403 SEARCH_RECORD_NOT_YOURS`, a hit the record does not hold at that rank `409 OPENED_HIT_NOT_AT_RANK`, and an id no record has `404 SEARCH_RECORD_NOT_FOUND`, and each stores nothing.
A search stores its record after its answer, so a hit opened at once can arrive first and be refused as unknown;
the bar then sends it once more a second later under a new `Idempotency-Key`, since Dispatch [keeps a `4xx` under its key](/legion/dispatch/server/keyed-writes/) and would answer the first key with that refusal again.

A record is kept 90 days after its search, its opened hits with it: each pass of the [maintenance sweep](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/maintenance.go) deletes, in one statement, the 1,000 oldest records whose `searched_at` is more than 90 days before the database's clock, oldest first, and their opened hits by cascade (`sweepSearchRecords`).
A pass that finds more leaves them to the next a minute later, so the sweep deletes up to 1.44 million records a day.
>>>>>>> source

### Snippets

`ts_headline` leaves out a token longer than 2,047 bytes on PostgreSQL 18.7 and one of 2,047 bytes or more on 18.6, so a tag of exactly 2,047 bytes is a space on 18.7 and left out on 18.6, and Dispatch reads both.
PostgreSQL can treat dotted names and paths as whole tokens and leave their parts unmarked.
The second-headline gate checks a stem's final `i` as `y` too because English stemming can write a final `y` as `i`.
Select the parts headline over the finished page row, not in a lateral beside the first headline, which would add join-planning work to every search.
A database locale that reads tag characters differently, or a cut across another token that `ts_headline` leaves out, can prevent source placement, so a snippet can retain `ts_headline`'s representation of those tags.

### The near-copy check

Titles filed from one template, one for each issue they concern, would score as copies of each other, so the scored query's `duplicateNamesAnotherIssue` leaves a candidate out where both titles name issue keys in capitals and the new one names neither the candidate nor a key of its title.
The check compares a text of few terms by equality (`duplicateMinTerms`) because sharing one or two picked terms can otherwise score 1.0.
The check's read has one bound, `duplicateGateTimeout`, because with two, a read that ends between them would refuse an unforced create while a forced one records that the check did not answer.
Forced creates and unforced creates share one near-copy read so the recorded override cannot disagree with the refusal an unforced create would meet.
Keep a nudge out of `title_matches`: released clients describe that member as a near copy the filer forced past.
A forced create whose check does not answer records `forced` with an empty `past` on its `issue.created` event, which is how the weekly audit tells it from an override.
A create that goes in because its refusal could not be recorded writes its row under the refusal's id, because that refusal's row can have committed unseen.
Changes to the words that `pickRelatedTerms` picks for the near-copy check, to their weights, or to the scoring statement, require recalibrating `duplicateRefuseScore` and `duplicateNudgeScore`: both came from a replay of the history that `packages/envoy/scripts/near-copy-replay.sh` exports, and no test repeats it.
The lexemes of the project's own issue keys are left out of the scored terms so a spec is not refused for citing an issue it ruled out.

### The related-item check

<<<<<<< base
The related-item check prefers open-issue owners in its own project's list because a filer can act on them; otherwise keyword search can rank an issue closed as a duplicate above the open issue it was closed into.
||||||| f6f9f244
`POST /api/v1/issues`, `POST /api/v1/issues/{key}/asks` and `POST /api/v1/artifacts/{id}/asks` run the related-item check once the write has committed, and so does each ask block a document edit (`POST /api/v1/artifacts/{id}/edits`) adds, on the block's question (the check replaced LEGION-550's 300 ms keyword suggestions).
The check never refuses the write, but the response waits for it, at most 5 s (`relatedCheckAllowance`);
an edit's blocks are checked together under that one bound, the first five of them, and each block past five is answered as not made.
It searches the write's own project in two stages started together:

- Stage 1 picks the text's rarest words and runs a keyword statement of its own over them (`relatedKeywordQuery`), whose arms read each kind's own table rather than the search table.
  Each lexeme is scored by its count in the text times its idf, BM25's `ln(1 + (N − df + 0.5)/(df + 0.5))`, where df is how many of the project's searchable items hold it and N how many items the project has.
  At most 25 are kept, highest score first;
  a lexeme no other item holds, one held by more than a tenth of the project's items and more than 10, a number and a hash are dropped, and a word whose df would take the chosen words' summed df past 3,000 is skipped for the next by score, which bounds how many rows the OR of them matches and so its time.
  The query's keyword arms are ranked by idf-weighted coordination, the sum of the idf of the chosen words an item holds plus a thousandth of `ts_rank_cd` to order items holding the same words, so an item holding three of the text's rare words outranks one repeating one of them (`relatedCoordinationRank`).
  The check keeps each kind's best `contracts.SearchKindDepth` (100) of each list, as search does, and fuses its lists by reciprocal rank, as a search of the present fuses its own (`relatedFusedSQL`).

- Stage 2, when an embedder is configured, embeds the text and runs a meaning statement that fuses the same keyword arms with the nearest vectors (`searchQueryMeaningBody`).
  If it answers within 3 s of the check's start, its result is the check's (searched by meaning and keywords);
  otherwise stage 1's is (searched by keywords only, with the reason).
  If stage 1 has not answered when the 5 s end, the check was not made, for time (reason `timeout`);
  if the request that ran it ends first (its client leaving, for a write sent without an `Idempotency-Key`;
  for a keyed write, which no client's leaving ends, the keyed run's own 10-minute bound), it was not made, cancelled (reason `cancelled`), which says nothing of the search's time.

df and N come from `search_term_stats` and `search_term_totals` (`0139`), which the term-statistics refresh (`api.RunSearchTermStatsRefresh`, lease `search-term-stats`) keeps up to date for every project at boot and every 10 minutes; the check only reads them.
Each pass applies what changed: the triggers of `20261101182522` queue every item whose search text a write changed, with the vector it held before, and a pass subtracts that vector, adds what the item holds now, and moves the item count by the items that appeared less those that were there
— the counts a rebuild from every item would write, for a fraction of its work.
A pass counts a project from its items again where no pass of this build has counted it:
a project created since the last pass, a project whose row another writer touched (`20261101182515`), and every project on the first pass after this release is deployed.
A pass drains a project's whole queue, every row its own snapshot sees, before it moves `refreshed_at`;
a change committed after that snapshot waits for the next pass, so no change is applied twice and none is lost.
Each project a pass changes is logged on a line of its own, with `mode=step` or `mode=full` and how many items it applied.
A word written since the last pass is counted live, at most 50 per check, and a project with no statistics yet starts a refresh of its own in the background and has every word counted live meanwhile.

The result, under `advice.suggestions` (for an ask block, in `advice.decision_block_checks`, one `{block_id, question, suggestions}` per block in document order), always says what the check did.
`outcome` is `found`, `none` or `not_made`;
`search` is `meaning_and_keywords` or `keywords_only`, with `search_note` saying why keywords only, and is absent when the check was not made;
`missing` is the reason exactly when it was not made (the text holds no word to search for, the search behind it did not answer within 5s, the request that ran it ended before the check finished, the search behind it failed, …), so a client built before `outcome` still says so;
and `search_query` is two or three of the words it used, spelled as the title spells them, for a reader's own `dispatch search`.
`related` holds the three items most like what was filed, one per issue or document, each ask item carrying `ask`, where it stands (`open`;
`answered`, with its latest answer, who gave it, when and the options chosen;
or `resolved`, with the resolution and the last answer a person gave before it, if any).
`other_projects` rides beside `related`, never inside it, on a write that asks a person a question: an ask, a new ask block, and `POST /api/v1/projects/{key}/related`.
It holds at most two answered question asks of projects other than the one asked for, each carrying its `ask` state, its answer and the project it stands in (`owner.project`), found by meaning alone and offered with no claim that they answer the question.
An ask is offered only when it is a question, somebody answered it, the answer carries text, and it scores at or above the meaning floor the meaning search already uses.
An issue create and the `GET` form answer none, so a client that predates the field reads what it read before, and the dashboard's new-issue dialog is unchanged.
The leg runs beside the asking project's own meaning query, on a connection of its own, and reuses the one embedding the check already made.
The check waits for it at most 300 ms after that query answered, and never past the meaning search's own allowance, holding the asking project's answer while it waits, so the wait never costs the check its meaning result;
a leg that is slower than that, that fails, or that finds nothing leaves the asking project's result whole, with no cross-project item and no reason recorded.
An issue create forced past the near-copy refusal also names those issues in `title_matches`, and its `issue.created` event records them under `forced.past`;
an unforced create names its likely duplicate in `likely_duplicate` instead, and never fills `title_matches`.
The search leaves out everything the write's owner holds
— the new issue and its spec, or the issue or project document an ask or a block sits on and everything inside it
— so nothing is ever suggested that the writer already has.
Up to three open issues take the places before any item of another kind, and everything a `done` issue owns comes last, since an issue is what a filer can act on and keyword search otherwise puts an issue already closed as a duplicate above the open issue it was closed into.
`GET` and `POST /api/v1/projects/{key}/related` (`dispatch related`) both run the check on a title and a text and write nothing; the `POST` form answers `other_projects` and the `GET` form does not.
The check offers only items of the projects its caller may read now, every statement of it binding that caller's viewer as search's statements do (A search answers only items of the projects its caller may read, above):
the writer's for a write's check, read as the check's first read under its allowance and inside its time (`relatedCheckOf`, `relatedInput.viewer`; once for all of an edit's blocks), and the reader's for the related routes.
So `other_projects` offers no answered question of a project the caller may not read, and, as the check's other statements, none reserved for its author (`refs.VisibleKind`, bound as a credential that proves no author).
`GET` and `POST /api/v1/projects/{key}/related` and `POST /api/v2/projects/{key}/related-searches` answer a private project the caller may not read `404 PROJECT_NOT_FOUND`, with the body a project nobody holds answers, before they read anything of it.
A write's check whose caller's access cannot be read is not made: it says the search behind it failed, or, where the read did not answer within the allowance, that the read of the caller's access did not answer within it.

Every check of a write is recorded in `related_checks` (`0139`):
its outcome, how it searched, the reason, the words, and its keyword, meaning and total milliseconds.
`meaning_ms` is the whole meaning stage, so for a question's check it holds the wait for the other projects' answers too, up to 300 ms after the asking project's own query answered.
The row is written once the write that ran the check has committed, in a transaction of its own.
`GET /api/v1/related-checks` counts them by source, outcome, search mode and reason, with the keyword and total times' p50, p95, maximum and how many took more than 300 ms, within `[from, to)` and, when given, one project and one source kind.
It also answers `other_project_offers`, how many ask creates of the window offered at least one answered question of another project: a count of writes and not of items, read from `write_suggestions` under the same filters, and zero for a source kind no such row carries.
The two records are written at different moments and only the check's own row is retried, so a count at a window's edge can name one fewer write than the window's total:

```bash
printf 'Authorization: Bearer %s' "$(cat "$DISPATCH_TOKEN_FILE")" | curl -sf -H @- "$DISPATCH_URL/api/v1/related-checks?project=<KEY>&from=<time>&to=<time>"
```
=======
`POST /api/v1/issues`, `POST /api/v1/issues/{key}/asks` and `POST /api/v1/artifacts/{id}/asks` run the related-item check once the write has committed, and so does each ask block a document edit (`POST /api/v1/artifacts/{id}/edits`) adds, on the block's question (the check replaced LEGION-550's 300 ms keyword suggestions).
The check never refuses the write, but the response waits for it, at most 5 s (`relatedCheckAllowance`);
an edit's blocks are checked together under that one bound, the first five of them, and each block past five is answered as not made.
It searches the write's own project in two stages started together:

- Stage 1 picks the text's rarest words and runs a keyword statement of its own over them (`relatedKeywordQuery`), whose arms read each kind's own table rather than the search table.
  Each lexeme is scored by its count in the text times its idf, BM25's `ln(1 + (N − df + 0.5)/(df + 0.5))`, where df is how many of the project's searchable items hold it and N how many items the project has.
  At most 25 are kept, highest score first;
  a lexeme no other item holds, one held by more than a tenth of the project's items and more than 10, a number and a hash are dropped, and a word whose df would take the chosen words' summed df past 3,000 is skipped for the next by score, which bounds how many rows the OR of them matches and so its time.
  The query's keyword arms are ranked by idf-weighted coordination, the sum of the idf of the chosen words an item holds plus a thousandth of `ts_rank_cd` to order items holding the same words, so an item holding three of the text's rare words outranks one repeating one of them (`relatedCoordinationRank`).
  The check keeps each kind's best `contracts.SearchKindDepth` (100) of each list, as search does, and fuses its lists by reciprocal rank, as a search of the present fuses its own (`relatedFusedSQL`).

- Stage 2, when an embedder is configured, embeds the text and runs a meaning statement that fuses the same keyword arms with the nearest vectors (`searchQueryMeaningBody`).
  If it answers within 3 s of the check's start, its result is the check's (searched by meaning and keywords);
  otherwise stage 1's is (searched by keywords only, with the reason).
  If stage 1 has not answered when the 5 s end, the check was not made, for time (reason `timeout`);
  if the request that ran it ends first (its client leaving, for a write sent without an `Idempotency-Key`;
  for a keyed write, which no client's leaving ends, the keyed run's own 10-minute bound), it was not made, cancelled (reason `cancelled`), which says nothing of the search's time.

df and N come from `search_term_stats` and `search_term_totals` (`0139`), which the term-statistics refresh (`api.RunSearchTermStatsRefresh`, lease `search-term-stats`) keeps up to date for every project at boot and every 10 minutes; the check only reads them.
Where a project is private or a member is restricted, the check takes out of both what its caller may not read (`dispatch_search_term_counts`).
Each pass applies what changed: the triggers of `20261101182522` queue every item whose search text a write changed, with the vector it held before, and a pass subtracts that vector, adds what the item holds now, and moves the item count by the items that appeared less those that were there
— the counts a rebuild from every item would write, for a fraction of its work.
A pass counts a project from its items again where no pass of this build has counted it:
a project created since the last pass, a project whose row another writer touched (`20261101182515`), and every project on the first pass after this release is deployed.
A pass drains a project's whole queue, every row its own snapshot sees, before it moves `refreshed_at`;
a change committed after that snapshot waits for the next pass, so no change is applied twice and none is lost.
Each project a pass changes is logged on a line of its own, with `mode=step` or `mode=full` and how many items it applied.
A word written since the last pass is counted live, at most 50 per check, and a project with no statistics yet starts a refresh of its own in the background and has every word counted live meanwhile.

The result, under `advice.suggestions` (for an ask block, in `advice.decision_block_checks`, one `{block_id, question, suggestions}` per block in document order), always says what the check did.
`outcome` is `found`, `none` or `not_made`;
`search` is `meaning_and_keywords` or `keywords_only`, with `search_note` saying why keywords only, and is absent when the check was not made;
`missing` is the reason exactly when it was not made (the text holds no word to search for, the search behind it did not answer within 5s, the request that ran it ended before the check finished, the search behind it failed, …), so a client built before `outcome` still says so;
and `search_query` is two or three of the words it used, spelled as the title spells them, for a reader's own `dispatch search`.
`related` holds the three items most like what was filed, one per issue or document, each ask item carrying `ask`, where it stands (`open`;
`answered`, with its latest answer, who gave it, when and the options chosen;
or `resolved`, with the resolution and the last answer a person gave before it, if any).
`other_projects` rides beside `related`, never inside it, on a write that asks a person a question: an ask, a new ask block, and `POST /api/v1/projects/{key}/related`.
It holds at most two answered question asks of projects other than the one asked for, each carrying its `ask` state, its answer and the project it stands in (`owner.project`), found by meaning alone and offered with no claim that they answer the question.
An ask is offered only when it is a question, somebody answered it, the answer carries text, and it scores at or above the meaning floor the meaning search already uses.
An issue create and the `GET` form answer none, so a client that predates the field reads what it read before, and the dashboard's new-issue dialog is unchanged.
The leg runs beside the asking project's own meaning query, on a connection of its own, and reuses the one embedding the check already made.
The check waits for it at most 300 ms after that query answered, and never past the meaning search's own allowance, holding the asking project's answer while it waits, so the wait never costs the check its meaning result;
a leg that is slower than that, that fails, or that finds nothing leaves the asking project's result whole, with no cross-project item and no reason recorded.
An issue create forced past the near-copy refusal also names those issues in `title_matches`, and its `issue.created` event records them under `forced.past`;
an unforced create names its likely duplicate in `likely_duplicate` instead, and never fills `title_matches`.
The search leaves out everything the write's owner holds
— the new issue and its spec, or the issue or project document an ask or a block sits on and everything inside it
— so nothing is ever suggested that the writer already has.
Up to three open issues take the places before any item of another kind, and everything a `done` issue owns comes last, since an issue is what a filer can act on and keyword search otherwise puts an issue already closed as a duplicate above the open issue it was closed into.
`GET` and `POST /api/v1/projects/{key}/related` (`dispatch related`) both run the check on a title and a text and write nothing; the `POST` form answers `other_projects` and the `GET` form does not.
The check offers only items of the projects its caller may read now, every statement of it binding that caller's viewer as search's statements do (A search answers only items of the projects its caller may read, above):
the writer's for a write's check, read as the check's first read under its allowance and inside its time (`relatedCheckOf`, `relatedInput.viewer`; once for all of an edit's blocks), and the reader's for the related routes.
So `other_projects` offers no answered question of a project the caller may not read, and, as the check's other statements, none reserved for its author (`refs.VisibleKind`, bound as a credential that proves no author).
`GET` and `POST /api/v1/projects/{key}/related` and `POST /api/v2/projects/{key}/related-searches` answer a private project the caller may not read `404 PROJECT_NOT_FOUND`, with the body a project nobody holds answers, before they read anything of it.
A write's check whose caller's access cannot be read is not made: it says the search behind it failed, or, where the read did not answer within the allowance, that the read of the caller's access did not answer within it.

Every check of a write is recorded in `related_checks` (`0139`):
its outcome, how it searched, the reason, the words, and its keyword, meaning and total milliseconds.
`meaning_ms` is the whole meaning stage, so for a question's check it holds the wait for the other projects' answers too, up to 300 ms after the asking project's own query answered.
The row is written once the write that ran the check has committed, in a transaction of its own.
`GET /api/v1/related-checks` counts them by source, outcome, search mode and reason, with the keyword and total times' p50, p95, maximum and how many took more than 300 ms, within `[from, to)` and, when given, one project and one source kind.
It also answers `other_project_offers`, how many ask creates of the window offered at least one answered question of another project: a count of writes and not of items, read from `write_suggestions` under the same filters, and zero for a source kind no such row carries.
The two records are written at different moments and only the check's own row is retried, so a count at a window's edge can name one fewer write than the window's total:

```bash
printf 'Authorization: Bearer %s' "$(cat "$DISPATCH_TOKEN_FILE")" | curl -sf -H @- "$DISPATCH_URL/api/v1/related-checks?project=<KEY>&from=<time>&to=<time>"
```
>>>>>>> source

Near the edge of a time window, or after the write of an offer row failed, `other_project_offers` can differ from what the window's checks show, because offer rows and check rows are written separately and only check rows are retried.
The related-item and near-copy checks build the text whose terms they score with `search_document_text`, as the stored document vectors are now built, so that the two compare like with like.
A term-statistics pass applies the queued changes where it can, because a count of every item again costs far more, so both must give the same counts.
Count every queued change that a term-statistics pass's snapshot sees before the pass moves `refreshed_at`, because the related-item check takes each older item of its own issue or document as counted and subtracts it.
The `missing` message remains beside `outcome` so older clients can still distinguish a check not made from a search that found nothing.
The check waits for the cross-project search only within the meaning stage's deadline, so that the wait costs no caller who still waits the own-project meaning result.

