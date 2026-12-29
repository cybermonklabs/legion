---
title: Search
---
## Search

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
Each arm tests its own row's project inside its own select, beside its project scope and before its candidate limit, so an item of a project the caller may not read takes no place in a meaning arm's candidates, in a page, in `total` or in `reachable`.
With the meaning arms on (`DISPATCH_MEANING_VECTOR_ARMS`) and the `meaning_vectors` fill done, each meaning arm reads only the partitions of `meaning_vectors` of the projects the caller may read, one project and one kind at a time (`meaningVectorReadProjects`; the store README's "The meaning queue"), and tests each window's owner, project and visibility and the search's filters inside its walk or its exact read, before its limit, so a window the caller may not read takes no place in either, and a search at a past time reads what it would read were that window's project never written.
With the arms off, or before that fill, the issue, ask and message arms of a search, of the present or at a past time, walk a graph of `embeddings` that holds every project's vectors of their kind (the store README's "The arms switch"): they make the same tests before their candidate limit, so a window the caller may not read is not answered or counted, but it can change which readable windows the walk finds.
The issue arm's walk of that graph tests the project label each vector carries and takes labelled vectors alone.
In an unscoped search, if the walk neither fills its candidate limit nor exhausts the labelled rows, a separate branch reads unlabelled vectors through their issue and tests that issue's project before its own limit (`meaning_issue_unlabelled`).
A full or exhaustive walk reads no unlabelled vector.
The ask and message arms there drop a window whose label names a project the caller may not read before they read its owner (`searchLabelReadable`), so a reader of fewer projects does not read every owner twice when a walk its projects no longer fill falls back to its exact read.
The present's ask arm there tests whether the caller may read an ask of no project above its candidate limit, over its candidates alone (`searchMeaningAskOwnerRule`), and inside its walk lets such an ask through: the rule's reads are no walk of an index, and inside the walk they kept it off `embeddings_cosine_ask_part`.
So an ask of no project the caller may not read can take a place among the arm's candidates, though it is never answered.
Each access test is written as a null test of its value (`searchPlanNeutral`), which the planner prices as passing nearly every row.
A meaning arm that joins its owner applies the access test to the joined row (`searchJoinedReadable`), not to the owner's scan, so a statement reads little more than it does without the access tests.
The issue arm also tests, over the issues it reads by key above its limit, each issue's own project, so no answer rests on a vector's label alone.
A search naming several projects binds only those of them the caller may read (`projectArgument`), so it reads none of the rows of the others; one naming none the caller may read binds them as named, and every arm answers nothing.
A search at a past time reads the caller's access as it stands today, never the access tables at the cut.
Each answering transaction resolves the caller's grants again and reads number-derived issue keys through that same transaction before assigning named-key ranks.
A keyword fallback or hedge resolves those keys in its own transaction, so it uses no row-derived key order from the earlier gate read or another attempt.
The `bm25` indexes a search of the present scores its keyword candidates on (Keyword search of the present, below) hold the items of projects the caller may not read too, so such a project, though none of its items is answered or counted, can move the order of the items the caller reads and which of them the lists keep.
A row of no project, a comment or an ask on an agent conversation's file, passes by its owner's rule (`access.OwnedRowClause`, the rule `access.ItemOwnerClause` states, over the owner the arm has joined: `searchOwnedReadable`): to the conversation's own session whatever project is private, and to the readers the session and content rules admit (`access.PartyClause`).
A search at a past time reads that rule over the document as the cut gives it, and the rule's own reads, of the session's ties and projects, as they stand today.
A personal token reads what its own list lets it read, and that list names no project at this release, so it reads no private project, its own person's among them.

Search covers issue titles, the latest settled document text, comments, asks (questions, option labels and descriptions, free-text answers and the options an answer chose), and messages.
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

**A search of the present finds comments and documents by meaning where the server runs their arms and reads their slice, and otherwise by their words, ranked with the meaning of their own windows.**
Comments and documents have no vector index of their own kind in `embeddings`, as issues, asks and messages have (migrations `20261206023335` to `20261206023337`).
A comment or document meaning arm over `embeddings` would read every vector of its kind in the search's scope, every project's for a search that names none, since no index of `embeddings` that this build keeps holds those kinds' vectors: `embeddings_cosine`, the graph over every kind's vectors, is one a process of this build drops (`store.RetiredIndexes`, below); on a production-sized corpus the read of every project's alone outlasts the meaning statement's 15 s bound (`api.SearchStatementBound`).
So present-time search and the related-item check leave those two arms over `embeddings` out (`searchMeaningUnindexedKinds` in `internal/dispatch/api/search.go`).
Where the server runs its meaning arms (`DISPATCH_MEANING_VECTOR_ARMS` set to `on`, once the `meaning_vectors` fill is done; it is off by default), a search of the present reads comments and documents by meaning from `meaning_vectors` instead, as items of its meaning queue: a project's slice of a kind of at most 10,000 copies exactly, and a larger one through the project's graph of that kind, a graph of the windows' bits that the database records warm (`internal/dispatch/api/search_meaning_vectors.go`; the store README's "The meaning queue").
Such a search finds a comment or a document that shares no word with the query, names its shape followed by `+vectors`, and gives the hit the block of its nearest window as `block_id`.
It runs its meaning queue on its own connection and up to four helper connections, one for a search of one project, beside its keyword read, over the meaning transaction's own snapshot (the store README's "The meaning queue").
A slice above 10,000 copies whose graph is not built or not recorded warm is left out, and the answer is marked `degraded: meaning_partial` (below); there, and on a server that does not run the arms, comments and documents are found by their words alone, and one that shares no word with the query is not found.
Each comment and document its kind's keyword arm keeps takes its meaning term from its own windows (`searchOwnWindowLegs`): the cosine of its nearest window at or above the floor, weighted as a meaning hit's, and that window's best block as `block_id`, which a document hit's `href` links as `#b-<block>`.
It takes those candidates in keyword-rank order and reads their windows through each window's owner, within a budget of vectors for each kind (`contracts.SearchOwnWindowDocumentWindows`, `contracts.SearchOwnWindowCommentWindows`).
A window counts, for the term and for the budget, only where the reader may see every block it covers, by the same check that decides which covered block a hit names, so a hidden block changes nothing that reader's search answers.
That check reads the rows of windows the reader may not see beside the budget's, though never their vectors.
A candidate whose visible windows do not fit in what earlier candidates of its kind left, and every later candidate of the same kind, scores on its words alone and carries no `block_id`, so an issue, ask or message matched by meaning can rank above it; each kind has its own walk and budget, so a document that does not fit stops no comment's term.
Which candidates take the term depends on the query, the corpus and the reader alone, never on `offset` or `limit`, so the pages of one query over an unchanged corpus walk one order.
A match within the budget scores and names the block its kind's meaning arm would give it, wherever that arm kept its nearest window and the reader may see every block of it.
In a project whose slice the arm read, a comment or document its keyword arm keeps takes that term from its own windows too where the arm cannot find it, so it does not rank on its words alone in the meantime: an owner moved into the project whose repair has not yet copied its windows into the project's partition, or one each of whose windows the reader may see has changed text since it was embedded, which the arm leaves out until its new vector is written.
One the arm can find takes its meaning from the arm alone and reads none of its windows for the term, nor spends any of the budget.
In a project whose walk the answer marks `filter_budget` (below), each comment or document its keyword arm keeps takes that term from its own windows, since the walk may have missed it, and one that the walk found too still counts once.
A generated status comment can name issues that its reader may not see, and its vectors were made from its whole text, so this build writes no copy of them to `meaning_vectors` (`meaning_vectors_owner`), no arm finds the comment by a copy that an earlier release made, and this term reads them only for a reader who sees every project.
The [answerer's searches](/legion/dispatch/server/answering-a-question/) use these same present-time statements (`goingSearch`), with the same arms.
A search of the present without `keywords_only` whose `kind` names only comments, documents or both, on a server whose meaning arms are off or whose `meaning_vectors` fill is not done, runs this meaning statement when one of the process's meaning slots is free, under that slot; while every slot is held it answers by its keyword statement with no embedding call, unmarked when all keyword indexes are built and marked `degraded: indexes_building` otherwise, where any other such search, every one on a server whose arms run among them, waits for a slot (below).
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
A search of the present whose `kind` names only comments, documents or both, on a server whose meaning arms are off, waits for no slot (above); on a server whose arms run it waits as any other, and the answerer's searches wait for one within their own deadline.
[Search records](#search-records) says how a search's record and its request line name this fallback.

**A search whose meaning half leaves a slice out answers `degraded: meaning_partial`.**
That is a document or comment slice whose graph is cold or missing, or that a rebuild swapped while the search read it, an issue, ask or message slice whose cold walk ran past its budget, or every slice of a search that could not read how its arms reach its projects (the store README's "A cold or missing graph").
The mark names its cause, `graph_missing`, `graph_cold`, `reach_failed`, `graph_held` or `filter_budget`, and where a search's slices were left out for several, the first in that order.
In a search filtered by `status`, `author` or a date window, `filter_budget` marks a document or comment slice above its kind's exact-read bound that its time budget left out, or whose walk may have missed rows that pass the filter.
Such a walk is one in a search refused the process's one extended-budget place, one after its kind's count pass timed out, or a short walk that the count does not prove whole ([the store README's "Filtered document and comment slices"](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#filtered-document-and-comment-slices)).
`embedder_unavailable` takes a cause too: `slots_busy` where no meaning slot came free, otherwise the search record's fallback reason, `no_embedder`, `embed_timeout`, `embed_cancelled` or `embed_failed`; `meaning_timeout` and `indexes_building` take none.
The request line names the mark as `search_degraded=<reason>` and its cause as `search_<reason>=<cause>`, the search record keeps both ([Search records](#search-records)), and `envoy_dispatch_search_degraded_total{reason,cause}` counts each degraded answer once.
A search abandoned while it embeds returns no page: its 499 request line and its `canceled` record keep `embed_cancelled`, and the degraded-answer counter does not count it.
A search whose page was lost to a read after it keeps the page's mark on both, and the counter does not count it either.

**A search of the present that a caller waits on waits at most 900 ms for its query embedding, or until its BM25 read answers where that is later.**
It embeds its query beside its BM25 read (`startQueryEmbedding`) and takes the vector where it answers within 900 ms of the embedding's start on the server's clock, or before the read and its capped count answer where that is later (`searchEmbedBudget`, `queryEmbedding.collect`); the budget runs from the embedding's start and bounds neither the keyword read nor the time cancellation needs.
Otherwise it ends the embedding and answers by keywords from the read it already made, marked `degraded: "embedder_unavailable"`, its record holding `fallback_reason` `embed_timeout` and an `embed_wait` step that ends `timed_out` ([Search records](#search-records)).
The answerer's search for an answer run has no such budget and waits for its embedding within the embedding's own 3 s bound and its run's deadline, since an embedding ended at the budget would give the model keyword hits in place of meaning hits; a search at a past time embeds before its statement under that 3 s bound alone.
Every query embedding, a search's at any time and the related-item check's, sends two calls to the model service at once and takes the first successful answer (`queryEmbedders`, `embed.FirstOf`); it ends the other call and returns only once both have returned, so the one meaning slot it holds bounds the calls in flight, and it counts as one embedding however many calls it sent.
With `DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT` set, a query embedding's second call goes to that deployment, another deployment of the same model and version on the same endpoint with the same credential, and otherwise to `DISPATCH_AZURE_EMBED_DEPLOYMENT` again; the answer is compared as `DISPATCH_AZURE_EMBED_DEPLOYMENT`'s vectors whichever deployment answered, and the embedding queue never sends a second call (the [configuration reference](/legion/dispatch/reference/configuration/) defines the settings).
When the hedge deployment is set, a second call to it that fails while its embedding still waits is logged at WARN once, and again only after a call to it has answered (`queryHedge`); the primary's call answers such a query, so the failure is in no search's answer.
With `DISPATCH_EMBED_KEEP_WARM_INTERVAL` set, a loop sends one short query embedding to the deployment `DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT` names whenever the endpoint's host has had no call from the process for that long (`embed.KeepWarm`, started and stopped with the API); any call to the host restarts the interval, a keep-warm call stores no search record and takes no meaning slot, and only `DISPATCH_EMBEDDER=azure` runs the loop.
`AzureClient.send` ends its call in a `defer`, so a panic ends it too: a call never ended would count as in flight for the life of the process, which holds the keep-warm off and every later `idle_us` at 0.
Each query embedding records the host's idle time at its start in the `embed` step's `calls`, so searches with the keep-warm or the second deployment on or off, told apart by `pipeline_version` ([Search records](#search-records)), can be compared; the 900 ms budget's effect on end-to-end latency and on meaning loss with two calls for the same query needs production and load measurements.
The [issue heap migration header](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261205093459_issues_fillfactor.up.sql) owns the fillfactor rationale, HOT/GIN behavior and measurements.

**A search at a past time reads the keyword table.**
The [store's keyword-table contract](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md) describes the versioned text, the fill's reach, `store.TextVersionsAt` and its `search` and `match_search` columns.
The [spec-vector migration header](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261202072449_search_text_versions_spec.up.sql) owns the narrowing and rollback procedure.
`GET /api/v1/search` and `GET /api/v1/search/results` [search at a past time](/legion/dispatch/server/reads-at-a-past-time/#search-at-a-cut) through the relation.

**The search table holds every searchable item, and a search of the present reads it.**
`search_items` (migrations `20261201082431` and `20261201082432`) holds one row for each item the five keyword arms search, kept current by a [worker](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/search_items.go).
A search of the present reads the table for its BM25 keyword half, for its count and for the conditions a question's operators write, through its search indexes (below); a search at a past time reads the keyword table instead (above).
The [store's contract](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md) describes the rows and their writers.

**Rebuilding the search table.**

Keep a Dispatch server running while the queue worker rebuilds the rows.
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

**A search of the present reads around a search index that is not built yet.**
The [store's contract](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md) names the indexes of `search_items` that a search of the present reads with each ranking, and says when a boot builds them before it serves, when a background task of a process whose roles include `worker` builds them instead, and how `store.BuildSearchIndexes` builds them.
While any of the indexes is missing or not valid, a search of the present answers from the ones that are built (`Store.SearchRead`, `searchBM25ReadSQL`), with `keywords_only` too, but in a process that is [moving to BM25](#moving-a-database-to-bm25), which answers from the built-in read until every index is built:
each kind's body list waits for the index its scan reads, the index over every kind on the wide path, which a search takes only once that index is built, and the kind's own `bm25` index otherwise (`searchBM25BodyScan`), the title list for all three name indexes (`searchBM25ReadsTitles`), the count for the GIN index, counting only the hits the search found until then (`searchBM25Totals`), the condition-first read for that index too, each kind's ordered scan reading a condition's matches until then (below), and a question of conditions alone reads the newest items only once their btree index is built.
While the all-kind text index is missing, an ordered body scan supplies each body candidate's score from its kind's index without rereading the text, and a title-only candidate, and a kind's condition-first row, is scored from its text on its kind's text index where that index is built (`searchBM25KindScore`).
Such an index score is a float4, which for a row still in the index's memtable is computed from the exact document length, where a text score and a spilled row use a fieldnorm-rounded length, exact only through 40 tokens:
with an average length of 300 the two differ by about 1.3% at 95 tokens and 6% at 2,500 tokens, so a spill can move a row's rank without an edit.
An answer that read around missing indexes carries `degraded: indexes_building` unless its meaning half already marked it `embedder_unavailable`, `meaning_timeout` or `meaning_partial`; those marks keep precedence (`runSearch`).
Reading a missing index's items some other way costs too much at production's size: on a copy of production's shape (701,617 items), the comments' newest items read through the btree index against a word none of them holds took 60.4 s, and the GIN index answered the first 2,000 matches of `dispatch` among 430,395 in 1.3 s.
Under load the background build can take over an hour, 3.6 to 5 times its idle-host time.
Missing indexes do not disable the meaning half, and a search at a past time reads none of these indexes.
Each process reads the catalog on each search of the present until it reads every index its ranking needs built, and then no more, since nothing drops an index at run time.

**Keyword search of the present, with BM25.**
A question of plain words matches an item that holds any of them, and BM25 scores an item higher for each word of the question it holds, most for a rare one, with nothing refused for missing a word.
The keyword candidates come from the `bm25` indexes over `search_items` (above), each with the configuration `english`, k1 1.2 and b 0.75, pg_textsearch's defaults: one partial index a kind (`search_items_bm25_issue` to `search_items_bm25_message`), one over every kind's text and one over every name (`search_items_bm25`, `search_items_name_bm25`, on the expressions `text || ''` and `name || ''`), and the issues' and documents' name indexes (`search_items_name_bm25_issue`, `search_items_name_bm25_document`).
Each ordered scan of a kind's own index names the index in `to_bm25query`'s second argument, which pg_textsearch needs for a partial index.
It also repeats the index's predicate, `s.kind = '<kind>'` and for a name index `s.name <> ''`, even where another test implies it, since PostgreSQL chooses a partial index only for a query that states its predicate.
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
So each scan tests the row's own project label, `search_items.project_key`, before its owner probes, and a one-project label before its vector too (`searchBM25Label` in `api/search_bm25.go`), so a row of another project costs one comparison of a column of its row;
a scan of the index over every kind tests the row's kind first, written the same way, so a row of another kind costs that kind's scan one comparison (`searchBM25BodyScan`).
The label test is written `(…) is true` because PostgreSQL takes a bare `project_key = 'X'` as an equivalence class and adds it back behind the scan's other tests, among them the test of the row's vector, which reads the vector.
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
Names have `bm25` indexes of their own because in an index of the whole text a name is a few words of a longer text, and BM25's length normalisation then lets a two-word message that holds the word score level with an issue titled with it.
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
Where the server runs its meaning arms, a search of the present reads a project's comment and document windows from `meaning_vectors`: a slice of at most 10,000 copies exactly, and a larger one through its graph where that graph is warm.
Of a larger slice whose graph is not warm, and of every project where the server does not run the arms, it reads only the windows of the comments and documents its keyword arms find, within each kind's window budget (above).
A window holds at most 1,200 characters of block text, a heading starts a new one, and its text is the context that gives those blocks their meaning - the document's title and the heading above, the issue's title for a comment or a message, the question for an ask's part - and then the blocks themselves, so a passage at the end of a long document carries a vector of its own.
The [block-index tick](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/block_index.go) writes the windows of every owner whose blocks a write recorded since it last windowed it, gives windows to every owner that holds blocks and no window of them, and, once an owner's window carries a vector of its current text, deletes that owner's whole-text embeddings row.
A new spec version schedules embedding work again.
This lets meaning search and the related-item check below find an issue with a terse title by what its spec says.
With an embedder configured, a process whose roles include `worker` repairs embedding coverage automatically, so a deployment needs no manual backfill.
The [embedding queue package](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/embedqueue) defines repair timing, identity checks and coordination.
Only the block index decides which windows exist.
A repair that invented a window could embed text no reader can reach.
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
After such writes, the report can count too many or too few items until the next recount ends.
Each server whose roles include `worker` starts a recount as soon as it serves and logs completion as `coverage counts recounted`; later writes made with triggers disabled wait for the periodic recount.
The [embedding queue package](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/embedqueue) documents the reconciliation schedule, bounds and diagnostics.

The report's statement runs in a read-only transaction under a `statement_timeout` of 10 s:
past it the statement does not finish, so its counts are unknown, not zero, and the route answers `503 SEARCH_COVERAGE_TIMEOUT` in words that say so, to be asked again later.
The bound is the database's own so that it ends the statement while its caller still waits (the coverage probe gives up at 30 s), which then gets that answer rather than a cut connection and a `500`;
and it holds where the caller's own cancel cannot arrive: pgx answers a caller's context that ends mid-statement by sending Postgres a CancelRequest, which needs a connection of its own, and a saturated server may refuse one.
Embedding repair logs coverage when the report is available, and a report failure at WARN.
A report failure alone does not repeat completed repair work.
The [embedding queue package](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/embedqueue) defines repair reporting.
The `backfill-embeddings` subcommand, which did the pass's first job by hand, is gone, with its checkpoint table (0119).

One embedder identity is active at a time, the one row of `embedder_active` (migration `20261101030538_embedder_active`, `internal/dispatch/embedqueue/active.go`).
Each process registers its embedder's identity in `server_processes` (`embedder_identity`), and the active identity stays active while any live process carries it, so a restart or a roll of the processes that carry it keeps it.
When no live process carries it, the identity of the earliest-started live process that carries one becomes active (a compare-and-set, logged at INFO with both identities);
with none, the identity of the process that looks, and with no row yet, the first process to look records its own.
A process's embedding queue, and so its coverage pass, starts only once the process has registered, so two processes that start at once with different embedders agree on one identity.
When an embedder is configured, the boot goroutine logs `dispatch: starting embedding queue` immediately before launching the queue.
Its order against `dispatch: registered this server process` is therefore observable even if the queue goroutine runs later.
A process that looked before it registered would be in no live row, so two of them starting at once with different embedders, while no live process carried an identity, would each find its own active and drop the other's vectors.
Background embedding and identity repair act only for the active embedder identity.
A process with another identity defers that background work, but still embeds search queries with its own identity.
It finds only vectors of that identity, so it can answer by keyword alone with no degradation for the identity mismatch; missing keyword indexes can still mark it `indexes_building` (`runSearch`).
Its coverage report also uses its own identity.
The [embedding queue package](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/embedqueue) defines identity handover.
Two processes reserving with different token ceilings take no more than one process with the larger ceiling would.

Moving a deployment to another place or Azure deployment is a release like any other.
While both builds serve, the processes of the old identity keep it active, those of them whose roles include `worker` embed, and the processes of the new one answer meaning search by text alone.
With the roles in processes of their own, no queued item is embedded from the stop of the last old `worker` process to that of the last old process: the work waits in the queue.
An `api` process still embeds each search query with its own embedder, unless the search asks for `keywords_only`.
Once the last process of the old identity has left the registry, the new identity becomes active:
its pass drops every vector the old identity made, and search finds by meaning only what the new identity has embedded, and the coverage route counts the rest as lacking, until the pass and the queue have re-embedded it at the place's background pace;
a new place that cannot embed leaves the old vectors in the database, unused by search, until it can.
A model change on Azure takes a new deployment name, since the identity names the deployment, not the model behind it.

### Ranking and paging

Every match is ranked on one list across the kinds, by one score; no kind has a list of its own.
A search of the present fuses its available lists by reciprocal rank fusion (`searchBM25Fused`): with all indexes built, the body and title lists in BM25 order and the meaning list by cosine similarity, each one list across every kind, each hit placed in each list among that list's distinct hits and scored the sum of 1/(60 + place) over the lists that hold it (`searchFusionK`), so a hit more lists hold is above one fewer lists hold at the same places.
A search at a past time weighs each leg's own score onto one scale instead — the keyword leg's `ts_rank_cd` with length normalisation (flag 32), the meaning leg's cosine similarity ([`searchKeywordWeight` 1, `searchMeaningWeight` 0.4](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/search.go)) — and divides the sum by 61 (`searchFusionK` + 1), so that a sum of 1 scores 1/61, what reciprocal rank fusion gives the first row of a list, the scale `rank` is published on; a row both legs find scores the sum of both, which is above what either leg alone gives it.
No kind is ranked ahead of another, in the legs or in the page: a kind leads only by scoring highest.
At the present, including with `keywords_only`, an issue ranks directly above its highest-ranked matching document unless it already ranks higher.
If the issue is not itself a hit, search adds it there only when the server sets `DISPATCH_SEARCH_ADDED_ISSUES=on` (it is off by default), the search includes issues, the issue meets the status, author and date filters, the query writes no phrase, exclusion or `OR`, and search did not broaden the query.
An operator query does not add the issue even if it broadens: eligibility would require reading the issue's search vector instead of using only the owner fields the document's row already carries.
Where one or more of those documents are on the page, the issue's snippet is the matched passage of the highest-ranked of them on the page, the one cut for that document's own row, not the issue's title (`searchPresentPageAndTail`).
Hits that score alike are ordered by recency and id, so the order is total and consecutive `offset`s walk it once while the corpus holds still.
An issue the query names by key leads the page even if it does not match the other words of a plain query, and several named issues lead in the order of their keys in the query (`searchOwnKeyLead`).
A named issue must still pass the search's filters and access checks.
For a query that uses a phrase, exclusion or `OR`, the named issue must meet the conditions on that read to get the named-key lead (`searchNamedKeyMeets`).
A query consisting of one issue key also accepts forms such as `CORE-1042`, `core-1042`, `CORE 1042`, and the number alone (`searchKeyForms`).
In a longer query, write the full hyphenated key.
The number alone names the issue of that number in the project the request reads it in, or in every project at once, and then every one of them heads the list, in project order, before any other row.
That project is `project` when the request narrows by one, since an issue the filter leaves out cannot be on the page whatever else a request says, and otherwise `number_project`, the project of the page the search was made from.
`number_project` narrows nothing: a search carrying it answers every project's rows, as a search carrying nothing does, and the answer's `filters` never echoes it.
It is the one thing the page a person searches from decides, so the bar can search everything from an issue page and still put that issue first for its own number.
The forms are read in Go rather than by a pattern inside the statement, because the statement then matches a list of keys against the issues primary key, which an index answers, where a pattern tested over every row of `issues` is a scan of that table on every search.
A number alone is the one form that costs a read of its own (`searchOwnIssueKeys`), since only `issues` knows which projects hold that number.
Each available leg keeps its best `contracts.SearchKindDepth` (100) hits of each kind, and `reachable` counts the hits the pages can return, an issue added above its own document among them, which `total` does not count (`searchBM25Totals`), so an `offset` at or past `reachable` answers no hits with both counts.
A search at a past time counts every match of every kind in `total`, with no cap.
The one exception is its issue meaning arm, which hands up only its `contracts.SearchKindDepth` nearest issues (`searchAsOfCutArms`), so `total` counts no issue that meaning alone finds past that depth.
An issue has one window, so the page ranks the same issues as it would from all the arm's candidates.
With its GIN index built (above), a search of the present counts in `total`, up to `contracts.SearchTotalCap` (1,000), the items that match the question under every narrowing of the search and the reader's visibility: those that hold a word the question ranks by and meet its conditions, which it reads through the GIN index on `search_items.search` (`search_items_search`), or, where it ranks by no word (`the -ferry`), those that meet its conditions, which it reads by a scan of `search_items`, since the index has no word to look up; either read stops one item past the cap (`searchBM25CountSQL`).
A question with neither counts no item.
The count runs after the keyword read in the same transaction (`countBM25`), and the page statement binds its answer.
The count tests the visible text of generated status comments for a caller who cannot see every project, rather than using those comments' raw text in `search_items`.
Each hit that meaning alone finds counts in `total` as well, a comment's like any other's; meaning alone never finds a generated status comment, so it counts by its visible text alone.
While the count index is missing, the page statement counts only hits from the ranked lists, including comment hits; issues added for their documents affect `reachable` only.
A write between the count and the page statement changes neither the total nor the page (`TestAWriteBetweenTheCountAndThePageChangesNeither`).
The count runs under what the read left of the search's 15-second bound, and the page statement under what the count left of it.
A search fixes its deadline as it starts (`startSearch`): its statement bound and its fallback's, 16 s at the present, the cut's bound at a past time, or its caller's own deadline where the caller set one.
Every read it sends before its keyword and meaning transactions runs on the server's pool in a read-only transaction of its own under a `statement_timeout` of what is left of that deadline (`searchReads`), so Postgres ends one held past it with no cancel from the client, and one with less than a millisecond left is not sent.
On a connection that has not prepared the statement yet, Postgres parses it before that timeout is set, so a parse that waits for a table lock ends at the role's own limit of 30 s.
What is left is counted before a read waits for a free connection of the pool, so on a full pool a read can end later than the search's deadline by the length of that wait.
The reads after its page get what that deadline leaves, and at least 5 s from the moment the page is there (`searchAfterPageBound`), so a search answers a page that it found also where its stages used the whole deadline (`TestASearchWhoseStagesUsedItsDeadlineAnswersItsPage`).
They read the marks of edited and deleted posts, the asks' states and answers and the hits' authors in one read-only snapshot on one connection, which reads the reader's access again (`openSnapshot`).
The ones that go out together each run under a `statement_timeout` of what was left as they were sent.
An item that the reader may no longer read stays on the page as the page found it and gets nothing newer, so such an ask carries no `ask` (`TestAReaderWhoLosesAProjectDuringASearchGetsNothingNewerOfItsItems`).
The stored display trees are read once that snapshot has ended, in what is left of the same time.
A read that passes its time answers `503 SEARCH_TIMEOUT` naming the search's bound, so running out of time loses a page only where a read after it passes the time of its own (`TestAHeldSearchReadEndsAtItsOwnBoundAfterThePage`).
The search's record is stored after its answer under its own 30 s bound (`searchRecordStoreTimeout`), not the search's deadline, so a search that used its whole time still stores it.
The count tests each row's project label first, before its owner, access and visibility tests, in its read through the GIN index and, while that index is missing, in its count of the fused hits other than those generated status comments, which it counts without that test (`TestTheCappedCountAnswersTheSameWithTheProjectLabelAsWithout`); the words are the GIN index's condition, so the count still reads each row of another project that holds one, at one comparison.
For a search of the present that names a project, or several, the count statement alone runs at a `work_mem` of 16 MB (`searchCountWorkMemSize` in `api/search.go`, `countBM25` in `api/search_bm25.go`), set right before it and set back to the default right after it, in one round trip, so the count's bitmap stays exact: at production's default of 4 MB it goes lossy, and the count then tests the words again on every row of each lossy block.
On production on 2026-12-17 the count was 97 to 99% of the meaning statement of a search of a small project ([the plans](dispatch://INFRA-8556/artifact/infra8556-meaning-explain-production-txt)); in second runs of the count alone, eight searches of JASON (537 items) and VLX (20,771) took 5.18 to 7.50 s, 1.56 to 2.36 s with the label first ([measurement](dispatch://INFRA-8556/artifact/infra8556-count-explain-production-txt)), and 0.17 to 0.31 s with it at 16 MB ([measurement](dispatch://INFRA-8556/artifact/infra8556-workmem-explain-production-txt)), with the same answers; 32 and 64 MB were no faster, and 8 MB was not measured.
The bm25 read, the page statement and every other statement of a search run at the server's `work_mem`, as do a search of every project's count, a search at a cut and a related-item check (`TestOnlyTheCappedCountOfAScopedSearchReadsAtSixteenMegabytesOfWorkMem`).
An unfiltered search of every project by a viewer who sees most projects keeps most of the rows its count fetches and stops at 1,001 after the first blocks, lossy or not; a filtered one, or one by a member who sees few projects, waits on a measurement of its count.
The meaning arms' HNSW walks, whose scan memory `work_mem` caps (pgvector 0.8.5: `work_mem` times `hnsw.scan_mem_multiplier`, least value 1, or `hnsw.max_scan_tuples`, 20,000, whichever comes first), run at the default: on production [the meaning statements of 16 searches of LINUX, BET, OSSV and VLX](dispatch://INFRA-8556/artifact/infra8556-scoped-walk-explain-production-txt) answered the same pages in the same order at 4 and 16 MB, in the same time.
`work_mem` bounds each sort, bitmap and HNSW scan of a statement, and each hash at `hash_mem_multiplier` (2) times it, not the statement, and Postgres frees a statement's nodes when it ends.
So a scoped search takes at most 16 MB of `work_mem` for one node in each of two statements, the words function's bitmap inside the BM25 read and the count's bitmap after it, each freed when its statement ends, and every node of its other statements at most the default: its ceiling is the page statement's at 4 MB.
A node takes only what it needs, 25 to 64 kB in production's plans, so the growth that counts is a bitmap's: PostgreSQL 18 keeps one exact while its estimate of 64 bytes a heap page fits `work_mem`, but holds each page in a 48-byte entry of a table it sizes to a power of two and doubles to grow, so a bitmap of 118,177 to 155,902 pages, the largest measured and the whole table, takes about 12 MiB, about 18 MiB while it grows, and at most about 36 MiB, where its estimate meets 16 MB.
The total adds the hits that count leaves out and that the fused lists hold before the page is cut, so they are reachable:
an issue named by key alone, and a hit the meaning list alone found.
The `offset 0` in that test (`searchBM25Totals`) keeps it one probe of `search_items` for each hit: without it the planner can make the test an anti-join and, once the meaning arms make the hits look many, read `search_items` whole.
Past the cap `total_capped` is true, and the total is the cap and those hits, so it may be more than 1,000, which `dispatch search` shows with a `+` (`1034+`).
With the meaning arms on and the `meaning_vectors` fill done, meaning search reads each project's copies of each kind as one slice, and a slice above its kind's exact-read bound through the project's graph of that kind (the store README's "The meaning queue").
Each walk hands up its kind's depth of rows, 150 issues, 150 ask parts, 200 message blocks, 1,000 document blocks or 3,000 comment blocks, or in a search of one project 400, 400, 1,000, 1,700 or 3,000.
For issues, asks and messages, a walk that hands up fewer rows than its depth is followed by a count of the rows that qualify, at most one more than the walk handed up, which reads no vector: where the walk holds every one of them its rows are kept, and otherwise the slice is read exactly in its place.
The document and comment arms keep a short walk's rows as they are.
The exact read computes each row's vector distance once.
Go merges each kind's walks and keeps 400 issues, ask parts or message blocks, or 3,000 document or comment blocks, or the one-project depth, and a statement for each kind reads those by key for their full distance beside the exact reads' rows and keeps the arm's 1,000 candidates, before each window arm keeps an item's nearest window.
With the arms off, or before that fill, the issue, ask and message arms each walk the graph of `embeddings` of their kind to a depth of 100 issues, or of 1,000 ask parts or message blocks, over the search's whole scope; at the present a walk that hands up fewer rows is followed by the same count and exact read, over that scope (`searchMeaningCandidates`), and at a past time by none (`searchAsOfWindows`).
Meaning statements inline the one-row query-parameter CTE and use a custom plan for each execution, so costing can see the bound project and inactive filters even after the connection caches the prepared statement.
Window arms that join an owner before the candidate limit use a primary-key lookup, so a join does not compare every window with every owner.
This changes no candidate limit or ranking; keyword-only statements keep their existing query-parameter evaluation and plan-cache policy.
With the arms on and the fill done, the related-item check's issue, ask and message arms and its cross-project leg read their slices the same way, each on one connection of its own with no helper (below).
`?kind=`, repeated once per kind wanted (`issue`, `document`, `comment`, `ask`, `message`), ranks, counts and pages those kinds alone, so `results`, `total`, `reachable`, `limit` and `offset` are the named kinds' rows, in the keyword path and in the meaning one alike;
a request naming no kind searches every kind, as the route always has.
The filter runs in the one CTE both statements open with, before anything is ranked, counted or paged, so a kind left out takes no place in a page and is in no count.
The named kinds are written into the statement as literal SQL from the server's own list of five, never bound, so the statement's parameters are the ones the related-item check's own statements number on from.
A kind the index does not hold is `400 INVALID_QUERY`: a party and a component are read from their own routes, not from this index.
Measure a ranking or latency change on a copy of the production corpus, in a `builds` Job as the evaluation account, with `scripts/search-measure/copy_run.py` ([The copy run](https://github.com/cybermonklabs/legion/blob/main/scripts/search-measure/README.md#the-copy-run)).
`packages/envoy/scripts/corpus-copy.sh` restores a search corpus in that Job; for its own tests it restores a local directory that holds a dump of a seeded database.
The nightly evaluation-export path is not enabled until the evaluation account, the current-schema restore and the embedder-rate record land (INFRA-5535); until then the copy's `search_items` is empty, so the keyword arm measures nothing.
In the Job, `search-smoke.sh --no-snippets` prints totals and result identifiers without snippets or delete marks, and `search-latency-compare.sh`, named in the `head` build's scripts with `{main_tree}` as its argument, alternates measurements between `main` and `head` on the same restored copy (`packages/envoy/scripts/README.md`, "Measuring search on a copy of the corpus").
The API test's synthetic corpus does not measure production scale.

### Ranking without pg_textsearch

A PostgreSQL that does not offer the extension `pg_textsearch`, as Aurora PostgreSQL does not, ranks the keyword half with PostgreSQL's built-in text search.
Each boot reads the database's state and says which ranking it took, and there is no setting for it:

|The database holds the extension|The server loads its library|What Dispatch does|
|---|---|---|
|yes|yes|Ranks with BM25, logged as `dispatch: keyword search ranks with BM25`.|
|yes|no|Refuses to start, since every read and write of `search_items` would fail. The refusal says how to load the library, or how to drop the extension.|
|no|yes|Creates the extension and ranks with BM25. Where the server refuses the creation, it ranks with the built-in text search and logs the reason, with the statement an administrator runs when Dispatch's login may not create it.|
|no|no|Ranks with the built-in text search, logged as `dispatch: keyword search ranks with PostgreSQL's built-in text search` with the reason.|

The two rankings differ only in the read that finds and orders the keyword candidates.
That read matches an item that holds any word of the question and meets the phrases and exclusions the question writes, as the count does.
It orders the matches by how many of the question's words the item holds, then by `ts_rank`, then the newest first, then by id.
An issue or a document whose name holds every word of the question also takes a place in the title list, in the same order.
A document's stored vector holds its body alone, so the read joins its name to it at a title's weight; a document whose vector has no room for its name under PostgreSQL's limit of 1 MiB ranks by its body alone.
The access rule stands inside the read, before its limit, for every kind, and a status comment ranks on the text its reader may see, so a row the reader may not read moves nothing in the answer.
The read has no cap on the rows it ranks: one that passes the statement's bound answers `503 SEARCH_TIMEOUT`, as any search does.
The meaning half, the counts, the pages, the snippets and the marks are the same with both rankings.

### Moving a database to BM25

A database that ranks with the built-in text search moves to BM25 by itself once its server loads `pg_textsearch`:

1. Install `pg_textsearch` on the server, add it to `shared_preload_libraries`, and below version 1.6.0 also set `pg_textsearch.compress_segments` to off.
   On Cloud SQL, set the database flag `cloudsql.enable_pg_textsearch` to `on`.

2. Restart the server, then restart Dispatch.
   The boot creates the extension.
   Where its login may not, the boot logs `CREATE EXTENSION pg_textsearch`, which an administrator runs in Dispatch's database before one more restart of Dispatch.

3. Wait for `dispatch: keyword search ranks with BM25`.
   Until every search index is built, a search answers from the built-in read and carries `degraded: indexes_building`.
   For a query with a positive lexeme, missing BM25 indexes leave no eligible keyword candidate out.
   A query with conditions but no positive lexeme, such as `the -ferry`, uses the newest-item list; that list is unavailable while `search_items_kind_written_at` is missing or invalid.

The move rests on a record that a boot with the built-in ranking writes in the table `search_builtin_ranking`.
A database that has only ranked with BM25 holds no such record, so there a search reads around a missing index, as above, and the ranking stays BM25.

With `pg_textsearch` below 1.7.0, a database that moved with items in it needs one repack of `search_items` once its indexes are built, and Dispatch logs that at ERROR with each index it built.
The store's README, [Repacking search_items after a bm25 index build](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#repacking-search_items-after-a-bm25-index-build), says why and gives the repair on Cloud SQL and on any other server.

To stop using BM25, stop Dispatch, run `DROP EXTENSION pg_textsearch CASCADE` while the server still loads the library, take the library out of `shared_preload_libraries`, restart the server, then start Dispatch.

### Search records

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
`no_embedder`; `embed_timeout`, the query embedding did not answer in time: its own 3 s bound ended it, or a search of the present that a caller waits on stopped waiting for it at its 900 ms budget (`searchEmbedBudget`), or a search of the present stopped once only the 1.7 s its bound keeps for the page statement was left (`searchEmbedWaitReserve`), since it waits for the embedding inside the transaction its read opened; `embed_cancelled`, the search's own context ended while it embedded, as when a person types on in the command bar or an answer run's deadline passes; or `embed_failed`, an embedder's error or a wrong number of vectors.
The fifth, `meaning_timeout`, is a meaning statement that reached its bound, or that lost its connection, followed by the one keyword read after it (`runMeaningSearchWithFallback`): at the present the statement's 15 s bound and a read of at most 1 s, at a cut 9 s and 6 s (`searchKeywordBudgetAtACut`), and with `DISPATCH_SEARCH_HEDGE_AFTER` set a search of the present runs the read beside the statement instead (`runHedgedMeaningSearch`); whatever that read found, the search that answers the read's hits with `degraded: "meaning_timeout"` and the one that found none, which answers `503 SEARCH_TIMEOUT`, or `500` where the connection was lost, both hold it, and a search with under 1 ms left for the read runs none and holds no reason.
A search that found all four meaning slots held through its 2 s wait and answered by its keyword half alone holds none: the record names that fallback by its `shape`, `keyword-busy`, and its `meaning_slot` step, which ends `timed_out`.
Its answer carries the value an embedder failure's answer carries (A search that finds every meaning slot held, above), which every released client reads as keyword-only, so the record's `shape` is what tells a busy search (`keyword-busy`) from one whose embedder failed (`keyword-degraded`).
The access log's `search_shape` is `keyword-busy` for this fallback too, at a past time as at the present.
`degraded` is the mark the answer carried (`embedder_unavailable`, `meaning_timeout`, `indexes_building` or `meaning_partial`), null where it carried none, and `degraded_cause` its cause: beside `meaning_partial` the first that the search noted of `graph_missing`, `graph_cold`, `reach_failed`, `graph_held` and `filter_budget`, in that order; beside `embedder_unavailable` `slots_busy`, a `keyword-busy` search's, or the fallback reason (`no_embedder`, `embed_timeout`, `embed_cancelled` or `embed_failed`); and null beside the other marks.
Both are null in every record stored before them (migration `20261223070200`).
The request line names the same pair, as `search_degraded=meaning_partial search_meaning_partial=graph_cold`, and `envoy_dispatch_search_degraded_total{reason,cause}` counts each answered search whose record holds a mark, with `cause` empty for a mark that takes none; an abandoned search's 499 record and line keep its fallback fields but the counter does not count it, and an answerer's search names nothing on the line of the request that ran it.
`embedder` and `text_version` name the vector set the meaning statement read, the embedder's identity and `refs.EmbeddedTextVersion`, and are both null for a search that read none: a keyword-only one, one that fell back, and one that ran no statement.
`steps` lists each step as `{name, us, outcome}`, with times in microseconds; completed steps are appended as they end, except `embed`, whose place is reserved when it begins.
[`api/search_record.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/search_record.go) defines the current names and outcomes, the `path` the `bm25_read` and `filtered_pass` steps hold, and the `calls` the `embed` step holds.
The record a search fills as it runs (`searchTrace`) has no lock, so the search's own goroutine alone writes it: a helper of the meaning queue leaves what it found on the queue, and conn 0 adds its times, cold drops and filtered passes as it leaves the queue.
The `embed` step's `calls` lists each HTTP call its query embedding sent to Azure, in the order they began, as `deployment` (the deployment the call named, cut to 64 bytes), `us`, `outcome` (`ok`, `failed`, `canceled` or `timed_out`), `taken` (whether its answer was the one the search took), `idle_us` (how long the endpoint's host had had no call from the process when the embedding began, 0 where another call to it was in flight and null where none had ended yet, one value for every call of the embedding) and, where an answer came, `headers` (Azure's routing headers, each cut to 40 bytes) and `other_headers` (the names alone of the answer's other headers, sorted); an embedder other than Azure's and a record an older build stored leave it out.
When the cold budget drops meaning items before they walk, the record's `cold_dropped` step keeps their full count and a sample of at most 10 kind/project pairs.
A reader of the record gets the pairs of the projects they may see, and the whole count.
A search that ran a filtered count pass holds one `filtered_pass` step for each kind whose pass ended, with `path` the kind, `document` or `comment`, `us` the pass's time P, from its first statement's start to its end and 0 where it started none, and `outcome` `ok` (a complete count), `row_bound` (its read of the passing items went past its row bound R), `timed_out` (its time bound ended it, or left it no time to start) or `indexes_missing` (one of its indexes was not valid, ready and live); a search refused the extended-budget place runs no pass and holds no such step.
The `bm25_read` step's time covers the second read of a broadened search as well as the first, since both run inside that read.
The `statement` step keeps its whole elapsed time less `bm25_read` and `embed_wait`.
Each search also records `statement_count`, the separate capped count of its keyword hits at the present, and `statement_page`, its page query through the last row scanned and the rows closed.
With the vector arms on, it records `statement_round_1`, `statement_slowest_walk`, `statement_slowest_exact` and `statement_round_2` between them, in that order.
Round 1 is the search's remaining wait for the queue's reach read, walks and exact reads, from when conn 0 joins after its count and embedding wait until the queue merges; round 2 runs from that merge through the candidate statements until conn 0 leaves the queue.
Helpers can begin before conn 0 joins: their earlier work overlaps the keyword read, count or embedding wait and is not counted again in either round.
If the helpers already merged, round 1 is zero and round 2 begins at the join.
The count, the two rounds and the page do not overlap; their sum is at most `statement`, whose remainder includes transaction setup, access reads and page settings.
The two slowest steps hold each round-1 item's full wall time on its connection, including its settings, read and any rollback, not a sum over connections.
An exact-read maximum includes an exact item, an exact read after a short walk and a filtered read by counted codes; a filtered count pass itself is not an exact read.
Both slowest steps are always present when the search joins a vector queue, zero where no such item ran, and name no kind, project or item count.
They can overlap either round and the keyword read, count or embedding wait, so do not add them to the rounds or to `statement`.
With the arms off, only the count and page timings are added; a count inside a page query, as at a past time, is not timed separately.
A keyword-only search has the same count and page steps, in `bm25_read`, `statement_count`, `statement_page`, `statement` order, with no rounds; this holds for the built-in keyword ranker too.
A keyword fallback's own `bm25_read`, `statement_count` and `statement_page` appear after the failed `statement` and before `keyword_fallback`.
Those fallback timings can overlap that wait or a hedged meaning search, so leave them out when summing against `total_us`.
A record an older build stored can also hold `rarest_words` and `broadened_statement`, the steps of its second search over the question's rarest words.
While keyword indexes are missing, `runSearch` records `search_indexes` before the search statements: its time covers the catalog read and queue drain, and its outcome is `indexes_building` even when another degraded mark takes precedence in the answer.
The `embed` step of a search of the present overlaps its keyword read; `filtered_pass` and the `statement_` parts overlap other steps as described above.
Leave those overlapping timings out when summing steps against `total_us`, which for a route search is its handler's whole time.
`status` is `ok`, `timed_out` (a statement its bound ended, which a route answers `503 SEARCH_TIMEOUT`), `canceled` (the search's own context ended) or `failed`, a failure of a read after the page included;
`http_status` is the status the route wrote, 499 where the request's access-log line names 499 (a failure that was its client's own close, `accesslog.MarkedClosedByClient`), and null for an answerer search.
`pipeline_version` is the first 16 hex characters of the SHA-256 of what a search rests on beside the data, the build's commit, the embedder's identity, the embedded text's version, and where they are set the identity of the deployment a query's second call goes to and the keep-warm's interval and deployment (`searchPipelineInputs`), which the server computes once as it starts, so a reader of two days of records tells one pipeline's searches from another's, and turning the keep-warm or the second deployment on or off records a version of its own; a server that sets none of the three records the version it recorded before they existed.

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

### Snippets

Search snippets are escaped text with `<mark>` elements that the server inserts around matches: `ts_headline` writes each match between a start and a stop character of the hit's sentinel pair, and `markSnippet` writes `<mark>` for each start and `</mark>` for each stop of that pair after escaping the snippet.
A snippet is cut from the text `ts_headline` read, the stored text through `search_text` (above), not read from `ts_headline`'s answer alone, so a tag that `ts_headline` writes as a space, or leaves out, stands in the snippet as that text holds it: an HTML tag, or everything from an HTML comment's `<!--` to the next `-->`, inside a code span or outside one.
The `offset 0` of the subquery that reads that text (`searchPresentTexts`, `searchAsOfTexts`) and of the one around it (`searchSnippetLaterals`) keeps it one read for each hit: without them Postgres copies the expression into each place that names the text, and plans and runs each copy.
`ts_headline` leaves out a token longer than 2,047 bytes on PostgreSQL 18.7 and one of 2,047 bytes or more on 18.6, so a tag of exactly 2,047 bytes is a space on 18.7 and left out on 18.6, and Dispatch reads both.
Where an edge of the cut `widenSnippet` widens falls inside such a tag, that cut widens over the whole tag, so it never starts or ends inside one.
The cut's balancing reads code spans and tags in one scan from the left, and the one that starts first hides what it holds: a code span is a run of backticks closed by the next run of its length, and a backtick that a backslash escapes opens none; a tag is what PostgreSQL's text-search grammar reads at a `<` outside a code span, so `<!-->` runs to the next `-->`.
It takes no delimiter, link syntax or backtick out of such a span, save the destination of a cut link (`](<a.md>)`), which goes with the link's other syntax; it takes no byte out of a tag that PostgreSQL's grammar reads in the cut, one whose `<` stands inside a code span included, save a tag that a cut link's destination holds whole; it reads a `*`, `_` or `~` that a backslash escapes as text, and a `[` or `]` that a backslash escapes as no link's syntax; and no removal it makes sets two runs of backticks side by side.
A snippet draws code only where its source draws code, whatever branch answers it: one parse of the hit, with byte offsets, gives the places the source draws as code, and each code text the answer draws must stand at such a place, byte for byte.
A headline that starts in a code block is answered as that block's whole lines, and a cut as the balanced cut, or as the cut as it stands where balancing would mark fewer matches (a mend that drops a link destination holding the matched word: the balancing takes no match out); where that answer fails the check, the snippet is the run of the source's top-level blocks that holds the cut, with nothing taken out; the block's lines and the run are not widened, so either can start or end inside a tag that PostgreSQL's grammar reads, and holds its bytes there as the text writes them.
A snippet whose tree, read in the hit's mode, would mark fewer of the headline's matches than the tree of the whole hit falls back the same way, to that run of blocks, or to the whole source where the run fails either check.
A hit's sentinel pair is the first of eight pairs of private-use characters, U+E000 and U+E001 to U+E00E and U+E00F (`searchSentinelLateralSQL`), of which the up to 4,000 characters of the stored text that `ts_headline` reads hold neither character; the snippet and its tree are read with that pair, so a U+E000 or U+E001 that the stored text holds counts as no match and stays in the snippet as written.
Where that headline marks nothing, the stored text joins two letters or digits with a `.`, `:` or `/`, which PostgreSQL's parser reads as one host, file or URL token and marks no part of, and the text holds a word of the query (`searchPartsGateSQL`, which tests each of the query's stems as a substring of the text, and a stem ending in `i` with that `i` written back as `y`, since the stemmer writes a final `y` so), a second headline is cut from the same text with each of those characters written as a space, and its marks are set onto the text as written (`pmdoc.PartsHeadline`), so a hit found through a part of a joined name has that part marked; the second headline is written as `ts_headline` would write it for the stored text, each tag as one space, so the snippet is placed and widened as any other is.
A word neither form of its stem reaches, such as `dying`, leaves its part unmarked, as before the second headline.
The two columns are selected over the finished page row, not beside the first headline: a lateral with no from clause is another relation of the page tail's join search, which the planner pays for on every search.
Where it marks nothing, where the cut stands nowhere in that reading, or where the parser reads different tags in the two texts, which the substitution can do by starting a tag's attributes (`<org/repo>` is no tag until it is split), the first headline stands.
Where the lines a headline cuts from a code block start below the block's first line, that line is put in front of them only where the source's display read opens a fenced block on it; otherwise the cut lines are answered alone.
A hit costs at most three display reads: the answer, the hit and the run.
A match inside a block of HTML is marked in `snippet_tree` too.
`snippet_tree` leaves unmarked a match inside any attribute (such as a fenced code block's info string, a link's address or an image's alt text), because the tree marks no attribute, and, in a body, a match inside an HTML comment, because a body draws no comment; `snippet` marks them.
These are the exceptions.
Where the headline is empty, as for a window that holds only a tag that `ts_headline` leaves out, the snippet is empty.
Where the server's own parser cut the headline differently than Dispatch reads it, the headline is shown alone, unless its text stands at another place of the source as `ts_headline` writes it, and the tags it crosses stay as `ts_headline` wrote them: where the database's ctype reads a character of a tag otherwise (a letter that a newer Unicode added and the server's glibc does not know), or where the headline's cut of the source crosses another token that `ts_headline` leaves out.
Where the characters `ts_headline` reads hold a character of every sentinel pair, the headline is cut with U+E000 and U+E001 and shown alone, its tags as `ts_headline` wrote them, and a U+E000 or U+E001 that the stored text holds becomes a `<mark>` or a `</mark>` there.
A numeric character reference that names a private-use character can make the snippet the whole source.

### The near-copy check

Native issue creation rejects a near copy of an open issue of the same project with `409 POSSIBLE_DUPLICATE` and up to five candidates;
`force` bypasses that refusal, and external references skip the check.
An issue title is at most 1,000 characters (`contracts.IssueTitleMax`, UTF-16 units after trimming), on creation and on a retitle, and a longer one is `400 CAP_EXCEEDED` before the near-copy check runs.
The check scores the project's issues whose status is not `done`, less the new issue's ancestors (its parent and every issue above it), and less every issue the creator may not read (its project by the creator's projects, and an issue or a primary document reserved for another author), on the share of the new text's rarest words that a candidate's vector and its primary document's latest vector hold together:
the terms are the related-item check's own (`pickRelatedTerms`, `api/related_terms.go`), counted for the creator, and the statement drives from them into `search_items` for each issue and primary document the search items worker has taken, and computes from the item's own text the vector of one a row of `search_items_queue` still names (`issue_search_vector`, and `search_vector` of `search_document_text` over a document's newest version), so the check reads every issue committed before it also while the worker lags or is stopped and reads no structure a keyword trigger keeps;
in each arm over `search_items` each term is one probe of a GIN index, and no candidate's spec vector is read more than once per term.
The `offset 0` in `probed` keeps it that: as a plain join, Postgres reads a small project's rows once and tests each of them against each term, and every test decompresses the row's whole vector.
The statement is planned for its values on every run (`set local plan_cache_mode = force_custom_plan` in its transaction), so no run takes a prepared statement's generic plan, which knows neither the project nor how many terms were picked.
Every lexeme an issue key contributes is dropped from those terms, so a spec that cites the nearest issue it ruled out is not refused for citing it.
Because no key is scored, titles filed from one template, one for each issue they concern, would score as copies of each other;
so the scoring statement leaves a candidate out when both titles name issue keys (`[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*` as a whole word, the shared key shape `text.IssueKeyShape` that `duplicateTitleKeyPattern` holds between word bounds, which also reads a word such as `SHA-256`) and the new title names neither the candidate's own key nor any key the candidate's title names (`duplicateNamesAnotherIssue`, a condition inside the statement, before its limit of five candidates).
A key in a spec does not count.
A text whose picked terms number fewer than `duplicateMinTerms` (3), or that holds no more than three lexemes of its own, is not scored at all:
a share of one or two terms is 1.0 against any issue that holds them.
Such a text is judged by equality instead (`duplicateEqualLexemesQuery`):
the gate refuses an open issue of the project, outside the new issue's ancestors, that the creator may read, whose title lexemes (`title_lexemes` of each title) and whose primary document's lexemes are exactly the new title's and the new spec's as Dispatch would store it, and it names nothing else.
A candidate at or above `duplicateRefuseScore` refuses the create once the refusal's row in `near_copy_checks` is known to be written;
when that row cannot be written, the create goes in unchecked and its `201` names the candidate in `advice.suggestions.near_copy_check` (below);
A keyed replay finds the named issue in that stored note by the words before its key (`nearCopyCheckUnrecordedLead`) and hides it from a caller who may no longer read it, so a change of those words leaves the notes stored before it naming their issue.
the closest one at or above `duplicateNudgeScore` and below the refusal is named to the filer as `advice.suggestions.likely_duplicate`, which refuses nothing.
Both bars rest on a replay of a frozen export of a project's history (`packages/envoy/scripts/near-copy-replay.sh` writes one), and a change to the term picker or to the scoring statement invalidates that calibration.
A candidate's snippet is its title as written, escaped, with a word marked where its lexemes, or the lexemes of one of its parts, are among the terms the check matched against that candidate (`candidateSnippet`).
The statement reads the title's tokens with `ts_parse` over `search_text` of it, numbered in the parser's order, each with the lexemes the `english` configuration gives it, so a title is never cut or balanced, a tag the title holds stands in it as written, one over 2,047 bytes included, and a U+E000 or U+E001 it holds is a character like any other.
The parser reads a compound, such as `near-copy` or an address, and then its parts, and the snippet writes a compound once; a space `search_text` added is left out, and where the tokens do not write the title byte for byte, the snippet is the title as written with no mark.
The `POSSIBLE_DUPLICATE` message quotes a candidate's whole title.
The check runs once for every create, forced or not, in a read transaction of its own bounded by `duplicateGateTimeout` (2 s) on the context and by `statement_timeout` inside it:
On a server whose search items worker does not run, the check first drains `search_items_queue` itself (`drainSearchItemsBeforeSearch`), before its transaction begins: the drain takes a connection of its own, and it runs under the worker's context, so `poolguard` does not refuse it where the request already holds one.
one bound, because with two, a read that ends between the two deadlines would refuse an unforced create while recording for a forced one that the check did not answer.
That transaction also reads which projects the creator may read (`snapshotViewerOf`), so an issue of a project they lost after the create was admitted is no candidate.
A create whose check does not answer is written either way, forced or not, and the `201` says so in `advice.suggestions.near_copy_check`:
the create went in without the near-copy check an unforced create otherwise meets.
A forced one also records `forced` with an empty `past` on its `issue.created` event, which is how the weekly audit tells it from an override.
The create's request line names how long it waited on each of its two searches, `near_copy_step` and `near_copy_ms` for the gate and `related_check_step` and `related_check_ms` for the related-item check, the check's time running from the create's commit to its answer, its `related_checks` row's write included:
a step is `ran`, the gate `bound` or `failed` where its read did not answer, `near_copy_step=external` for an import, which no gate reads, and `related_check_step=refused` for a create answered before its commit, the gate's `409` among them;
a step that did not run names no time.
`related_embed_ms` is how long the check's embedding call to the model provider ran (`embedQuery`), up to its answer or to the moment the check stopped it; it starts with the create's request and runs beside both steps, and a create whose check made no call (no embedder, or a create answered before the check) names none.
`related_answer_ms` is how long the check took from choosing its answer, the meaning half's or else the keyword half's, to that answer being ready, its related items filled; a check that chose no answer, or a step that did not run, names none.

Each answer the gate gives a create is one row of `near_copy_checks` (`api/near_copy_checks.go`), read through `GET /api/v1/near-copy-checks` and `GET /api/v1/near-copy-checks/{id}`:
`refused`, `forced`, `nudged`, `passed` or `not_made`, with the reason a check was not made (`bound`, `failed` or `unrecorded`), the candidates it read with their scores, and, for a refused create alone, the spec it refused.
Each row also holds how long the create waited on the gate's read, its transaction's rollback included (`read_ms`), and the step the read was in when it answered or ended (`read_stage`: `connect`, taking a pool connection, opening the read transaction and reading the creator's access; `terms`, picking the new text's rarest words; `keys`, reading the lexemes the project's issue keys give; or `score`, scoring the project's open issues, which every answered read ends in), so a `bound` or `failed` row says at which step its read was waiting;
both are null on a row written before Dispatch recorded them (`20261125005337_near_copy_checks_read_time`).
A refusal is answered only once its row is known to be written, so every `409 POSSIBLE_DUPLICATE` has its row;
otherwise the refusal refuses nothing, and the create goes in as `not_made`, reason `unrecorded`, its row written in its own transaction under the id the refusal used, so it replaces a refused row whose insert landed unseen.
Every other create's row is written after the commit, bounded to one second (`nearCopyRecordTimeout`), and tried once more in the background for up to 30 s (`retryRecord`) when a timeout or a lock stopped it, as a `related_checks` row is;
a row that still cannot be written is logged, and the create stands.

### The related-item check

`POST /api/v1/issues`, `POST /api/v1/issues/{key}/asks` and `POST /api/v1/artifacts/{id}/asks` run the related-item check once the write has committed, and so does each ask block a document edit (`POST /api/v1/artifacts/{id}/edits`) adds, on the block's question (the check replaced LEGION-550's 300 ms keyword suggestions).
The check never refuses the write, but the response waits for it, at most 5 s (`relatedCheckAllowance`);
an edit's blocks are checked together under that one bound, the first five of them, and each block past five is answered as not made.
It searches the write's own project in two stages started together:

- Stage 1 picks the text's rarest words and runs the check's own keyword statement over them (`relatedKeywordQuery`).
  Each lexeme is scored by its count in the text times its idf, BM25's `ln(1 + (N − df + 0.5)/(df + 0.5))`, where df is how many rows of `search_items` of the project hold it, and N how many of them hold a word at all, both read from the word counts the database keeps on `search_items`, less the checked item's own rows; they follow a write when the search items worker takes it, and a project the counts' walk has not filled yet is counted live over `search_items` as it stands.
  At most 25 are kept, highest score first;
  a lexeme no other item holds, one held by more than a tenth of the project's items and more than 10, a number and a hash are dropped, and a word whose df would take the chosen words' summed df past 3,000 is skipped for the next by score, which bounds how many rows the OR of them matches and so its time.
  Stage 1 then matches the chosen words against `search_items` once (`relatedKeywordMatchesQuery`), under the access, owner and visibility tests a search of the present applies to it, and ranks each match by idf-weighted coordination, the sum of the idf of the chosen words an item holds (`relatedKeywordCoordination`), so an item holding three of the text's rare words outranks one repeating one of them; items of equal coordination are ordered by their latest update, newest first, then by id.
  A generated status comment can name issues that its reader may not see, so for a reader who does not see every project the match reads the comment as that reader may see it and never its stored words (`relatedRawStatusCommentExclusion`).
  The rank is one probe of the word index for each chosen word and reads no matched row's vector, and the match is planned for its values on every run.
  It is sent unnamed for that (`pgx.QueryExecModeCacheDescribe`), so no run takes a prepared statement's generic plan, which does not know the project.
  The read of the word counts (`relatedTermSetSQL`) goes unnamed too, since a generic plan makes the vector of the chosen words again, twice, for each row of the checked item.
  The `offset 0` in the match's subquery over `search_items` keeps the probe for each word, as in the near-copy check's scoring statement.
  Its keyword statement's arms read those matched rows, bound, and no row of `search_items`.
  The check keeps each kind's best `contracts.SearchKindDepth` (100) of each list, as search does, and fuses its lists by reciprocal rank, as a search of the present fuses its own (`relatedFusedSQL`).

- Stage 2, when an embedder is configured, embeds the text and runs the check's meaning statement (`relatedMeaningSearch`), which fuses the keyword arms over stage 1's matched rows with the nearest vectors; it starts once both the embedding and stage 1's match are in hand.
  It leaves out a matched comment, message or document that was deleted since the match.
  It matches the chosen words again where its own read of the caller's access differs from stage 1's, since a generated status comment matches by the lines that its reader may see.
  Its issue, ask and message arms read the check's project as a search of one project does, as items of a meaning queue on the stage's one connection, with no helper, and its documents and comments take the meaning of their own windows; with `DISPATCH_MEANING_VECTOR_ARMS` off, or before the `meaning_vectors` fill is done, those arms walk the graphs of `embeddings` in the check's one statement, as such a search's do.
  Where that queue leaves a slice out, for a cause that marks a search's answer `degraded: meaning_partial`, the stage fails, since the check has no word for a part of its meaning half: stage 1's answer is the check's, searched by keywords only, reason `meaning_failed`, "meaning search failed".
  Where stage 1's match fails, stage 2 still answers, over no keyword rows and so by meaning alone, and the check records it with search `meaning_and_keywords` and reason `search_failed`.
  An issue create and an ask create start that embedding as soon as their request is read, of the request's own title and spec or question, so the call to the model provider overlaps the near-copy gate and the write; a create refused after that point still costs the call.
  A new ask block's check embeds the block's question as it starts, since only the documents the edit was applied to hold the block.
  For a write's check the stage's result is the check's (searched by meaning and keywords) where it answers before the write's two search steps have together taken 200 ms (`relatedWriteSearchBudget`: the gate's time plus the check's time from the commit, for an issue create; the check's time from the commit alone, for an ask create and an edit's ask block), or after that but before stage 1 answers;
  otherwise stage 1's is (searched by keywords only, reason `meaning_timeout`, "meaning search did not answer within the write's 200ms search budget"), and stage 2 and the embedding stop.
  When a wait for stage 2 or for the cross-project leg ends, the check reads that stage's channel once more without blocking: Go picks at random between an answer and an ended wait that are ready together, and one check would otherwise use an answer that the next one drops.
  That leaves 50 ms of the two steps' 250 ms for the check's work after it chooses its answer.
  For the no-write related routes the stage's result is the check's where it answers within 3 s of the check's start (`relatedMeaningAllowance`);
  otherwise stage 1's is (searched by keywords only, with the reason).
  If stage 1 has not answered when the 5 s end, the check was not made, for time (reason `timeout`);
  if the request that ran it ends first (its client leaving, for a write sent without an `Idempotency-Key`;
  for a keyed write, which no client's leaving ends, the keyed run's own 10-minute bound), it was not made, cancelled (reason `cancelled`), which says nothing of the search's time.

`search_term_stats` and `search_term_totals` (`0139`) are the release before's df and N, which the term-statistics refresh (`api.RunSearchTermStatsRefresh`, lease `search-term-stats`) keeps up to date for every project at boot and every 10 minutes; this build's check and gate read neither.
The refresh outlives the contract step's drops of what it reads: where `issues.search`, `document_search`, `comments.search`, `asks.search`, `messages.search`, `search_term_queue`, `search_term_stats` or `search_term_totals` is gone, each pass returns one `SearchTermStatsRefreshOutcome` naming the missing inputs and no error, without reading project rows or changing rows; the process still logs that once, naming what is gone.
A document's removal leaves the document's rows of `search_term_queue` to the refresh, whose sweep drops each row whose document is gone.
Each pass applies what changed: the triggers of `20261101182522` queue every item whose search text a write changed, with the vector it held before, and a pass subtracts that vector, adds what the item holds now, and moves the item count by the items that appeared less those that were there
— the counts a rebuild from every item would write, for a fraction of its work.
A pass counts a project from its items again where no pass of this build has counted it:
a project created since the last pass, a project whose row another writer touched (`20261101182515`), and every project on the first pass after this release is deployed.
A pass drains a project's whole queue, every row its own snapshot sees, before it moves `refreshed_at`;
a change committed after that snapshot waits for the next pass, so no change is applied twice and none is lost.
Each project a pass changes is logged on a line of its own, with `mode=step` or `mode=full` and how many items it applied.

The result, under `advice.suggestions` (for an ask block, in `advice.decision_block_checks`, one `{block_id, question, suggestions}` per block in document order), always says what the check did.
`outcome` is `found`, `none` or `not_made`;
`search` is `meaning_and_keywords` or `keywords_only`, with `search_note` saying why keywords only, and is absent when the check was not made;
`missing` is the reason exactly when it was not made (the text holds no word to search for, the search behind it did not answer within 5s, the request that ran it ended before the check finished, the search behind it failed, …), so a client built before `outcome` still says so;
and `search_query` is two or three of the words it used, spelled as the title spells them, for a reader's own `dispatch search`.
`related` holds the three items most like what was filed, one per issue or document, each ask item carrying in `ask` its state (`open`, `answered` or `resolved`), read in the transaction that found it.
`other_projects` rides beside `related`, never inside it, on a write that asks a person a question: an ask, a new ask block, and `POST /api/v1/projects/{key}/related`.
It holds at most two answered question asks of projects other than the one asked for, each carrying its `ask` state and the project it stands in (`owner.project`), found by meaning alone and offered with no claim that they answer the question.
An ask is offered only when it is a question, somebody answered it, the answer carries text, and it scores at or above the meaning floor the meaning search already uses.
An issue create and the `GET` form answer none, so a client that predates the field reads what it read before, and the dashboard's new-issue dialog is unchanged.
The leg runs beside the asking project's own meaning query, on a connection of its own, and reuses the one embedding the check already made.
The check then drops each of the leg's items whose project the meaning query's own transaction did not find readable (`relatedStage.viewer`), since the leg reads the caller's grants in a transaction of its own, which may have read them before the caller lost a project.
The leg and the meaning query each read the fill's record before their transaction begins (`meaningVectorArmsFill`), since that read takes a pooled connection and a caller that holds one may not take a second.
With `DISPATCH_MEANING_VECTOR_ARMS` on and the `meaning_vectors` fill done, it reads the asks of each other project the caller may read as items of a meaning queue, one slice for each project, walked through that project's ask graph or read exactly as a search's ask arm reads its slices, on that one connection, with no helper;
otherwise it walks the ask graph of `embeddings` in one statement, over the answered questions of every other project the caller may read.
The check waits for it at most 300 ms after that query answered, and never past the meaning search's own allowance, holding the asking project's answer while it waits, so the wait never costs the check its meaning result;
a leg that is slower than that, that fails, or that finds nothing leaves the asking project's result whole, with no cross-project item and no reason of the check's; its record says what became of the leg (below).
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
A check that answered by meaning alone because its keyword match failed has the reason `search_failed` beside its outcome and its search, so the report counts it among the completed checks and under `search_failed` both.
`meaning_ms` is the whole meaning stage, so for a question's check it holds the wait for the other projects' answers too, up to 300 ms after the asking project's own query answered.
A question's check, an ask create's or a new ask block's, whose meaning stage answered also records its cross-project leg (migration `20261223070300`): `cross_project_ms`, the leg's own time in milliseconds from its start to its answer, or to the end of the check's wait for it where it had not answered by then; `cross_project_dropped`, false where the check's answer carries the leg's answer and true where it carries nothing of the leg; and `cross_project_drop_reason`, null unless the leg was dropped.
The reason is `grace_ended` where the wait ended while the leg read, `slot_wait` where it ended while the leg still waited for a meaning-search slot, `read_failed` where the leg's read failed or its meaning queue left a slice out, and `no_connection` where the store refused the leg's connection, so the leg never started and `cross_project_ms` is null.
Null in all three means the leg did not run: a write that is not a question, a check that ran no meaning search, and a check whose meaning stage fell back to keywords, as its reason says.
The row is written once the write that ran the check has committed, in a transaction of its own.
`GET /api/v1/related-checks` counts them by source, outcome, search mode and reason, with the keyword and total times' p50, p95, maximum and how many took more than 300 ms, within `[from, to)` and, when given, one project and one source kind.
It also answers `other_project_offers`, how many ask creates of the window offered at least one answered question of another project: a count of writes and not of items, read from `write_suggestions` under the same filters, and zero for a source kind no such row carries.
The two records are written at different moments and only the check's own row is retried, so a count at a window's edge can name one fewer write than the window's total:

```bash
printf 'Authorization: Bearer %s' "$(cat "$DISPATCH_TOKEN_FILE")" | curl -sf -H @- "$DISPATCH_URL/api/v1/related-checks?project=<KEY>&from=<time>&to=<time>"
```

Every suggestion an issue's or an ask's check offers is recorded in `write_suggestions`, whose `outcome` the server's outcome sweep (`api.RunSuggestionOutcomeSweep`) advances from `ignored` to `acted_on` (the suggested item was cited from the source, or the suggested issue was updated directly) or `overridden` (the source got further activity instead)
— a count of how often the suggestion was right, without refusing anything on its strength.
Each item of `other_projects` is recorded there too, under the role `other_project` and with its rank, which migration `20261111212235_write_suggestions_other_project` admits beside `related` and `decision`;
only an ask create writes such a row, because the table keys a row by the ask the check ran for and an ask block's check holds the document block's own id and no ask id.
No check writes the role `decision` any more, and the rows written under it before stay as they are.
The [sweep](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/suggestion_outcomes.go) is woken by event commits and judges a suggestion once the events that can resolve it are a minute old, reading only the events written since its last pass;
a pending suggestion nothing writes to costs it nothing.

