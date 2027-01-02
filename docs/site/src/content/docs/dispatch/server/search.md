---
title: Search
---
## Search

Remove ask blocks before `search_text` breaks underscore runs: removing them afterward can join runs that PostgreSQL rescans from each letter.
`search_document_text` takes out each ask as the reader of stored documents reads it (`pmdoc.VersionSource`): from the line that opens it with three or more colons and `ask`, with or without attributes, after any quote, list or footnote markers and less than four columns of indent, to the line that closes it in the same quotes and list items, with as many colons as its opening or more.
A fence, an opening or a quoted line of colons that the question holds does not end it, and an agent's reading inside it goes with it; an opening quoted in a sentence or standing in code is no ask.
That reader refuses an opening with a label, such as `:::ask[Which one?]{}`, and an ask that no line closes outside any quote or list, so no stored document holds one; in the text of an uploaded file of at most 64 KiB such an opening takes nothing out.
A test holds the function to that reader on its own cases and on the shared corpora of the block scanner and of fences, as written and as a write stores them.
`search_document_text(markdown, true)` reads a text that a bound cut: it also takes out, to the end, each ask the cut leaves open and a last line that starts with three or more colons, which can be an opening whose attributes the cut ended.
A search reads only the first 64 KiB of a longer file, so an ask that no line closes before the cut takes out the rest of that text.
A search item, `issues.search`, the vector that each version stored and the keyword history keep the rule they were written under until their text is next written: the first two when their issue, document or file is next saved, a version or a history row never, and only a search at a past time reads a version's vector or a history row.
The reranker calls the function itself, so it reads the new rule at once.
Outside quoted phrases, PostgreSQL reads `or` between two terms as an operator in any letter case; Dispatch reserves that reading for uppercase `OR`, except on PostgreSQL 17 after a non-ASCII space, so that a prose question does not become an operator query.
A bare word with a colon inside it is quoted before `websearch_to_tsquery` reads it so that the colon does not split it, and a word that starts with `--` so that its dashes do not become an operator, unless the word directly follows a closing quote or, for the colon, ends in `(` or `()`.
PostgreSQL's query parser holds at most 32 pending operators, so a query with more than about 30 dashes outside a phrase before one word, standing apart from it, is refused.
A condition that no text meets can leave an operator query with no match, although pasted bullets and flags often write one by accident, so a search of the present that finds nothing visible retries its ranking words, where it has any, without the conditions.
Do not rely on broadening to search a single-dash flag: the retry ranks by the excluded word only where the query also writes its stem without the dash.
The separate `/api/v1/search/results` path makes a build older than that route refuse a search narrowed by more than `project` rather than silently return unnarrowed results during a rolling release; a build that serves the route but predates the `kind` filter still drops `kind`.

The broadened read has all of the time that the first read left.
Where it runs out of time, or an administrator cancels it, the search times out, because the first, empty answer would hide items that the search may hold.
A search that runs on keywords alone then ends in a 503; a full search runs its keyword fallback first, answers what that finds marked `degraded: meaning_timeout`, and ends in a 503 only where that finds nothing.
A search by an author runs its capped count before each read, in the same time, and times out in the same way where a count runs out.

Keep `searchPlanNeutral`'s null-test form where it wraps an access predicate: PostgreSQL prices a `coalesce` or a `case` there as passing half the rows, which can replace owner lookups by primary key with whole-table reads.
In the joined meaning statement, a project-label test on an ask window can make the planner reread windows for each candidate.
Each arm that walks windows and joins their owner tests access on the joined row, not on the owner's scan, so that the statement reads little more, for a reader who may read most rows, than it does without the tests.
In a search of the present, the unjoined ask arm checks a row's project label, where it has one, before fetching the owner so a restricted reader does not read an unreadable owner again.
Keep the issue-owner access check after `meaning_issue_nearest`: a vector's project label alone must not authorize an issue.
In a search of the present, the owner rule for projectless ask candidates stays outside the vector walk because its own reads can prevent use of `embeddings_cosine_ask_part`.
An unreadable projectless ask can therefore use a candidate place there without being returned.
Until the `meaning_vectors` fill is done, and for each search that runs with `DISPATCH_MEANING_VECTOR_ARMS` off and without the header named below, the vector graphs that the issue and ask arms walk each hold every project's vectors, so a window that the reader may not read is never returned or counted, but it can change which readable windows a walk finds.
The meaning ask arm of a search at a past time reads the present document, which names the same session, because no write moves a document between a project and a session.
Project-scoped keyword scans rely on stored project labels, and nothing moves an item or its owner to another project.
Use a post's own write time for `updated_since`: its issue's `updated_at` advances on events elsewhere on the issue.
The BM25 indexes share statistics across readable and unreadable projects, so filtering access does not isolate ranking from unreadable text.
Each kind's own index scores on that kind's statistics alone, so scores that must compare across kinds come from the indexes over every kind once those are built.
A row that the reader may not read never counts toward the cut of a keyword list, neither of the one list (`SearchKeywordListRows`) nor of one kind (`SearchKindDepth`).
It does count toward the limits of the lookup of a condition (`searchBM25ConditionCandidateLimit`, and for the one list the 20,000 rows of `searchConditionMetShare`), which bound the cost of the read.
The number of rows up to which the one list takes a kind from that lookup (`searchConditionListed`) counts only rows that the reader may read.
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
The fillfactor of `public.search_text_versions` does the same for the write of a version's end (`ended_at`): without room in its page, that small update would write all the version's words into `search_text_versions_search` again.

A comment or document meaning arm over `embeddings` would have to scan its kind's vectors, because no vector index of that table that an arm may read holds either kind.
At production scale, a scan of every project's vectors alone exceeds `api.SearchStatementBound`.
A moved post, a comment that was a message before release 1 carried every message into the comment with its id (`comments.moved`), is a comment here as any other is: its words find it, and its own windows rank it.
Until its windows are written ([Backfills](/legion/dispatch/server/backfills/)), it ranks on its words alone and names no block.
A direct post, a comment with no issue and no document, is in no search source and gets no window and no vector, so no search finds it.
So those two arms read `meaning_vectors` alone, and run only for a search of the present whose request sends the header `Dispatch-Meaning-Vector-Arms: all` ([the setting and the header](#meaning-search-by-project)).

Where `DISPATCH_FILE_SEARCH` lets an uploaded text file of an issue or a project into the search table, a search of the present finds the file by the words of the first 64 KiB of its latest version, and, as it finds a document, by its name when the name holds every word of the query.
`file_text` keeps the first 1 MiB of a file, and the search table takes the first 65,536 bytes of that, cut back to the last whole character and not to a word (`store.SearchedFileText`).
The cut comes before the text is cleaned for search, and the snippet of a hit is taken from the same part.
The answer of a search that reads files holds `file_bytes_searched`, and so does each hit in a longer file, by the size of its latest version, which the hit holds as `file_size`; the palette and `dispatch search` then say that only the first part is searched.
How they count in the list of long files is in [its section](#further-back-in-long-files).
At `off`, the default, no file gets a row there; at `uploads` a file gets one when Dispatch next reads its text or the file is renamed or moved; at `all` every text file gets one, the files stored before through the [file text extractor](/legion/dispatch/server/backfills/#backfilling-the-file-text-of-uploaded-files).
Dispatch reads and stores the text of files at every value, so a later `all` brings in each file that was left out.
After a change to a lower value the rows already there stay; at `off`, the next change of a file's text or name removes its row.
No window of a file is embedded, so a search by meaning finds none, and a search at a past time covers no file.

**Rebuilding the search table.**

Keep a Dispatch server with the `worker` role running while the queue worker rebuilds the rows.
Run the following with `psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1`.
The recipe disables this session's statement timeout so the whole-source insert is not cut short by the server role's 30-second default.
It queues every current source item, including an item whose `search_items` row is missing, and every existing search row so the worker also removes rows whose source is gone.
It leaves the uploaded text files to the [file text extractor](/legion/dispatch/server/backfills/#backfilling-the-file-text-of-uploaded-files), which queues at most 250,000 bytes a second of the text that a search reads, so that they do not hold up other search writes.
The worker reads current source rows when it drains each batch; do not truncate `search_items`.

```sql
set statement_timeout = 0;

insert into file_text_search_owed (artifact_id)
select artifact_id from file_text where state = 'text'
on conflict (artifact_id) do nothing;

insert into search_items_queue (kind, item_id)
select 'issue', key from issues
union
select 'document', id::text from artifacts where kind = 'doc' and project_key is not null
union
select 'comment', id::text from comments where issue_key is not null or artifact_id is not null
union
select 'ask', id::text from asks
union
select s.kind, s.id from search_items s
 where not exists (
   select from file_text f
    where f.artifact_id = case when s.kind = 'document' then s.id::uuid end and f.state = 'text');
```

The rebuild runs in the worker's ordinary batches while searches remain available.
Search can omit an item whose row is missing until its batch finishes.
The new text of an edit can wait behind the rows queued before it.
Repeat `select count(*) from search_items_queue;` until the queue is empty, then search for the item again.
For a file, wait until `file_text_search_owed` is empty too, which takes about six hours for 200,000 files with 5 GB of text that a search reads, on a database that is not busy; the newest file comes first.
Only `DISPATCH_FILE_SEARCH=all` rebuilds the files: at another value their rows stay in `file_text_search_owed` until a server runs with `all`, so do not wait for that table.
On a database receiving writes, new queue entries can arrive during that wait.
The recipe rebuilds `search_items` from its sources; it does not repair a missing `document_search` row or another source projection.

**Cutting the rows of long files.**

A row that an earlier release wrote with up to 1 MiB of a file stays as it is until the file gets a new version, a new name or another place.
To write these rows again with the first 64 KiB alone, run this on a server with `DISPATCH_FILE_SEARCH=all`:

```sql
insert into file_text_search_owed (artifact_id)
select artifact_id from file_text where state = 'text' and octet_length(text) > 65536
on conflict (artifact_id) do nothing;
```

The file text extractor then takes them at the same pace as in a rebuild.
It begins at the next write to Dispatch, since this statement alone does not wake it.

A `bm25` index's score is a float4, which before `pg_textsearch` 1.6.0 is computed, for a row still in the index's memtable, from the exact document length, where a text score and a spilled row use a fieldnorm-rounded length, which is exact for each length through 40 tokens:
with an average length of 300 the two differ, for a word that the text holds once, by about 1.3% at 95 tokens and 6% at 2,500 tokens, so before 1.6.0 a spill can move a row's rank without an edit.
Do not replace a missing search index with an unrestricted scan: reading a kind's newest rows can exceed the search bound at production scale, and took 60.4 s on a copy of that scale with 701,617 items.
The search indexes of `search_items` build outside migrations because a production-sized build would hold readiness for many minutes.
Under load the background build can take over an hour, 3.6 to 5 times its idle-host time.
pg_textsearch 1.5.1 holds interrupts during its serial heap scan, so a cancel or a terminate takes effect only after the scan and the segment writing and compaction that follow it.
A pod stopped during that scan can leave its backend finishing the index build.
A search reads every segment of a `bm25` index, and `worker` processes join segments beside the writes ([the store's rules](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#rolling-releases), "Joins of the bm25 indexes' segments").

A search of the present ranks a keyword list for each kind: the best 100 of the kind, only the first 20 of them by their exact score.
`DISPATCH_SEARCH_KEYWORD_LIST=one` makes it rank one list instead, which the next lines describe.
One kind of search keeps the lists of each kind also then: that of a restricted member which names no project.
A restricted member is a person whose member kind is `restricted`, who sees only the projects that they own or that name them.
`DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED=one` gives that search the one list too.
The search takes its lists by the same reading of the person's access as its rows.
The choice rests on who asks and on whether the search names a project (`everyProjectOfARestrictedMember`), so no project that is added or made private changes it.
A server that ranks without pg_textsearch, or that has no index over every kind yet, reads as without the setting.
Until the fill of the stored terms is done (`search_items_bm25_terms_fill`), a server with `one` makes a list for each kind too, because the score of a long text rests on its stored terms.
It does so too while the table `search_items_unwritten` is missing.
In these two states it chooses its index by the number of rows in the projects that the reader may read, and not by their share of the table.
A process that has seen the fill done and the table in place does not look again.

With `one`, a search of the present reads one keyword list: the best 300 rows over every kind (`SearchKeywordListRows`), in the order of the exact scores of their texts.
Equal scores go to the row written last, then to the lower id.
A search that names no project reads the list from the index over every kind, but for a restricted member's.
So does a search that names projects which together hold at least `SearchKeywordListWideRows` rows of `search_items`.
A search of fewer rows, one with a condition, one with a status, author or time filter, and a restricted member's that names no project read the own index of each kind instead, take the best 100 of each and keep the best 300 of those.
A status comment is one of the 100 comments.
A search that names kinds takes the best 100 of each kind, with no cut at 300.
A search without a word to rank by, such as `-ferry`, takes the newest 100 of each kind in place of the best, and keeps the newest 300 of those where it names no kinds.
A search that names all five kinds is read as one that names none.
The number of rows holds only projects that the reader may read, so that rows of other projects do not choose the way of reading.
It is the sum of `search_word_projects.items` over those projects, which the triggers of `search_items` keep in each write's own transaction.
While one of the projects waits for a recount (`listed`), the search counts the rows themselves, those without a word too, so the way can differ from the one after the recount.
A scan reads more rows than the list keeps, because the index scores a row by rounded numbers.
Every row whose score lies near the last place is scored exactly before the cut, within a margin that covers how far the index's score may lie from the exact one (`SearchKeywordListUnseen`).
Every exact score comes from one formula over the counts of the words and the class of the length (`searchKeywordListScoreOf`), from the stored counts where a text has them and from the text's own where it has none, so equal texts have equal scores on both sides of the 4,096 bytes from which counts are stored.
Inside the list, a row stands by the index's score where no different score lies within that margin of it, and is scored exactly where one does, so the order is that of the exact scores, and the other texts are not scored again.
Rows that have the same score in the index, bit for bit, and hold each word of the search equally often have the same exact score, because the index and the exact score both take a text's length by its class (`search_items_bm25_fieldnorm`); one of them is scored for all.
The scan of one kind ends where its hundred best rows are certain.
PostgreSQL counts, in a window over the scan's own order, the rows that are better than the present one by more than the index can be wrong, and stops at the first row that has a hundred of them before it.
Two kinds of row do not count among the hundred, and the scan reads on past them.
The one is a row that was saved a moment ago, because it is scored on its own and not by the index.
The other, in a search for one word, is a text of more than 65,536 words: the index takes it for a shorter one and sets it too high, so its exact score can only move it down.
No row that is left unread can be better than the index says, so the hundred that count prove the place of the last one.
So the scan reads the hundred rows, those that score as the last one does, and the rows of those two kinds that stand among them.
The scan over every kind reads on to 1,001 rows instead, or to its end, because it also counts them.
It reads 350 rows (`searchKeywordListShort`) where the total is known before it: where one word of the search stands in more than 1,000 rows, the total is "1,000 or more" whatever the other words hold.
The search asks the kept word counts for that (`search_word_counts`, `searchTotalFilledSQL`), over the projects that the reader may read and the search asks for.
Those counts can be too high by three sorts of row: one that waits for the search items worker, a deleted document, whose row stays in `search_items`, and a status comment, whose stored words can name an issue that the reader may not see.
So the search first counts the rows of these sorts in the same projects, and the word must stand in more than 1,000 rows besides all of them.
For a reader who sees every row, it counts the waiting rows and the deleted documents of every project, which costs less.
Where there are more than 1,000 such rows (`searchKeywordListUnsure`), no total is known and the scan reads to 1,001.
While a project's counts are being filled they are too low, never too high, so they can only send the scan to 1,001.
`DISPATCH_SEARCH_KEYWORD_MEAN=live` changes neither scan: the index's mean length chooses the rows of the list, and the live mean only orders them.
Both scans give the same list, and no row that the reader may not read chooses between them.
They give the same total too, but for one case: the index cuts a text at 262,144 bytes that have no white space among them, and a word at that cut is in the counts and not in the index.
A search with exactly 1,000 results can then answer "1,000 or more".
Where a row that it did not reach could still belong to the list, the search scans once more, and that scan ends by the same rule.
So a search whose last place falls among many thousands of rows of one score reads all of them.
The scan of a kind names no limit to pg_textsearch, which then scores the 1,000 best rows first, and scores the whole index again for twice as many each time the scan goes on.
An index tests no status, author or date, so a search that names one passes many rows before it has its hundred.
So does a search that names kinds without comments in the index over every kind, because most of the rows there are comments.
Each of these searches takes 16,000 rows at first (`searchKeywordListFirstBatch`), and one that names both such kinds and a status, an author or a date takes 100,000 (`searchKeywordListLargeFirstBatch`): few rows have most statuses, and the index of a kind other than comments is small.
A search that names kinds without comments takes these rows from the own index of a kind too, where comments are not in its way.
What decides is only what the reader typed, and the setting for it ends with the keyword read.
So a search with the scan over every kind sends no count of its own.
Its total holds the rows whose `search` column matches, as a capped count does, and a row that the index names twice counts once.
The `search` column of a comment, an ask or a message comes from the very text that the index holds, so a scan does not unpack it to test the words again.
It does where the text has 131,072 bytes or more (`SearchKeywordListUncutText`), because PostgreSQL's limit can cut the column of such a text.
The column of an issue or a document is always tested: a document's text begins with its name, which its column does not hold.
A search without a condition that names kinds, or that reads the own index of each kind, sends a capped count of its own.
That count runs after the page.
Where it runs out of the search's time, the answer keeps its page, `total` is `reachable` and `total_capped` is true.
A search with a condition first looks up the rows that meet it, its quotes and excluded words included (`SearchParameters.conditionRows`), however many rows hold its words.
Two statements do so.
The first finds the rows that meet the condition and asks nothing about the reader, an issue's status or the time of its last change.
PostgreSQL gives no worker process to a statement that names a function not marked as safe for them, as `search_vector` is not, which the count of status comments calls.
It gives none either to a scan that looks up a row of another table for each row.
The first asks for up to four worker processes (`searchConditionScan`).
PostgreSQL chooses how many from its own statistics of how often a word stands in the whole table, so rows that the reader may not read count in that choice, which changes no statement, no row and not how far a scan goes.
The second tests every filter, keeps the rows that the reader may read and counts them, so the read gives the total and the search sends no count.
Without free workers and with its pages on the disk, a phrase whose words stand in very many rows can take longer than a search may: so can a second large phrase beside the build of a meaning graph, and with uploaded files the slowest phrase that was measured.
So after each start of the database one `worker` process reads the pages that a phrase needs into the memory of the database's machine ([the pass](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#the-pages-of-a-phrase-after-a-restart)).
A kind with at most 1,000 of them (`searchConditionListed`) takes its best 100 from those and is not scanned.
For documents that number is 250, because the exact score of a long text costs as much as many steps of a scan.
A kind with more matches is scanned, and the scan compares the address of each row with those that were found, in place of testing its words again.
Where more than 20,000 rows meet the condition (`searchConditionMetShare`), the lookup stops, each kind is scanned with the condition as its test, and the second statement counts up to 1,001.
The rows of every project count towards those 20,000, but the search sends the same statements on both sides of that number, so they tell a reader nothing of other rows.

The lookup above is that of `DISPATCH_SEARCH_CONDITION_STOP=off`.
Without that setting, or with `on`, it reads one kind after the other, issues first and documents last, because a document's text costs the most to test (`SearchParameters.conditionRowsByKind`).
One statement for each kind finds its rows that meet the condition and tests every filter on them, so it counts only rows that the reader may read, and a hidden row never moves the place where it stops.
Its scan asks for the same worker processes as the first statement above, and the filters stand outside that scan.
Its scan asks the indexes for the rows of the kind that hold the words of a phrase, and tests the phrase on those, so each kind opens the long texts of its own rows alone.
The count of status comments is a statement of its own, so that the scans keep their worker processes.
It runs only for a reader from whom a project is hidden.
Issues, asks and comments are each read up to 1,001 rows, and documents only until all kinds hold 1,001, which is all that the total needs.
A kind before the documents does not stop at the sum, because its list would then have to be scanned for a phrase that few of its rows hold, which takes longer than the rest of its rows.
A kind that it read to its end gives its rows to the list as before.
Each other kind is scanned with the condition as its test: its phrase stands in many rows, so that scan finds its best 100 soon.
The rows, their order and the total are those of `off`.
At most it costs the whole lookup and one such scan for each kind that it did not finish.
A row that was saved a moment ago is noted in the table `search_items_unwritten` until the worker has written the keyword indexes out ([the rules](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#rolling-releases)).
Until then a search looks it up by its key and scores it itself, from its stored words where its text has more than 4,096 bytes, and from its text where it is shorter.
The place among the hundred best of a kind is that of the kind's own index, so the same formula takes the weights of the words and the mean length from that index there (`searchKeywordListOwnProbes`).
With `DISPATCH_SEARCH_KEYWORD_LIST=kinds`, the index is chosen by the share of the rows that the projects hold.

A word counts for less in a text that is longer than the mean.
pg_textsearch 1.5.1 keeps the mean length of an index with the index, and goes on counting the words of a deleted or changed text there until it joins the segment that holds them.
So the index's mean grows away from that of the texts that exist, and long texts then rank too high.
With `DISPATCH_SEARCH_KEYWORD_MEAN=live`, the one keyword list stands in the order of the exact scores by the live mean, which a worker counts from the rows about once a minute into the table `search_item_lengths` ([the count](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#rolling-releases)).
The rows are chosen as without the setting, by the index's mean, and the last step of the read scores only those anew (`searchKeywordListLiveScore`).
So the setting changes the order of the list, and never which rows are in it, the total, or how far a scan goes.
The live mean also counts texts that the reader may not read, so it must not choose the rows of the list.
The list of titles is ordered by how well the titles match, and among titles that match equally well by the scores of their texts.
Where more than 100 titles match and some of them tie for its last places, the setting can therefore change which of those stay.
As with the index's mean, the last step compares rows of different kinds, so it always takes the weights of the words from the index over every kind, and the live mean of all kinds, also where each kind's own index chose the rows.
Where the table has no count, or only one that is more than an hour old, the list stands in the order of the index's mean.
The last step takes the counts of a short text from its stored vector by `ts_rank`, and those of a text of more than 4,096 bytes from its stored words (`searchRankedScore`).
Where neither can tell them, it scores the text, which gives the same score and takes longer.

To see how far the index's mean has grown away, read both means and their ratio as `dispatch_reader`:

```sql
select round(index_mean) as index_mean, round(live_mean) as live_mean,
       round((index_mean / live_mean)::numeric, 2) as ratio, counted_at
  from (select 0.9 * (40 / alone - 1 / padded) / (1.3 * (1 / padded - 1 / alone)) as index_mean
          from (select nullif(abs(bm25_text_bm25query_score('search', to_bm25query('search', 'search_items_bm25'))), 0) as alone,
                       nullif(abs(bm25_text_bm25query_score('search' || repeat(' zzqxzz', 39), to_bm25query('search', 'search_items_bm25'))), 0) as padded) scores) of_index,
       (select sum(words) / sum(items) as live_mean, min(counted_at) as counted_at from search_item_lengths) of_texts;
```

The index's own scores of the same word in a text of one word and in one of 40 give its mean, which pg_textsearch has no function for.
The word must stand in the index: where `index_mean` is empty, put another common word in the place of `search`.
For one kind, name its index, such as `search_items_bm25_document`, in both scores, and add `where kind = 'document'` to the last line's `select`.
The table has counts only while a `worker` runs with `live`, so set that role alone to watch the ratio before any search uses it.

- **Near 1:** the index counts little that is gone.
  So it is after a rebuild of the indexes.

- **About 2:** on made-up rows about one in seven of the best 20 rows stood below place 20 by the index's mean.
  `live` puts them in their place, and the list lacked next to none of them.

- **About 7:** `live` still sets the order right, but the list itself lacked 3% of the best 20 rows, and 7% to 10% in a search for documents alone, whose list is shorter.
  Only a rebuild of the indexes brings those back.

pg_textsearch 1.5.1 applies narrowing tests after its ranked scan, so a small project's search can walk postings from other projects before enough rows pass.
Per-kind indexes avoid walking other kinds' postings; an index over every kind is faster once the searched projects that the caller can read hold enough rows (`SearchKeywordListWideRows`, or with `kinds` the share `searchBM25WideShare`).
On production the wide index lost at a share of 4.4% and won at shares of 9.2% to 22.4%.
A search with a condition took 4.8 s at the median over the wide index there, against 1.9 s over the kinds' own, so the first ranked text read of a search with a condition never takes the wide one.
Nor does one with a status, author or time filter: those were not measured apart, but hold back rows that the scan hands back.
Neither does a restricted member's search of every project, whose label names every project while the owner tests keep few rows, nor a search of projects of which the caller can read none, which would walk its words' postings to the end.
A search by an author runs its capped count before the read, because an ordered scan tests the author only on the rows it hands back, so it walks the whole list of a common word for an author with few of its rows.
Where one kind is asked and the count is at most 100 (`contracts.SearchKindDepth`), or several are and the count did not end at its cap, the read looks at the author's rows first (`searchBM25AuthorFirst`), which the count has then visited already; otherwise it scans as before and does not build the author's bitmaps again.
That choice is one for the whole search: where an author's search over several kinds reaches the count's cap, every kind is scanned as before, also a kind in which the author has few matches.
The author's rows answer a kind only where they hold at most 100 matches, which the page takes whole: past that, the read has fetched up to 101 of them for nothing and scans the kind, because the scan's own scores choose the 100, and a score from the text differs from them for recently written rows.
So past 100 matches of a kind a search costs what it did before: on a test database of 1.19 million generated items, an author with 227 items, of whose comments 124 to 177 held a common word, waited 12 to 14 s for a read of every kind, most of it in the scan of the comments.
On production the reads of 139 such searches over one kind, in eight days of December 2026, took 0.9 s at most.
With the one keyword list the same rule chooses the read, the author's rows answer a kind where they hold at most 120 matches (`SearchKeywordListMatches`), and they stand in place of the best 100 of the kind's index.
`search_author_words` compares the author only to choose candidates, and the read's own filters decide each row, so a rule that hides an author belongs in those filters.
Repeat a partial index's predicate in the scan that names it, even where another test implies it: PostgreSQL chooses a partial index only for a query that states its predicate.
The capped count beside the one keyword list compares `project_key` with no `is true`, so that it finds a small project's rows in `search_items_search` by the project and the word together.
In every ordered scan keep the project-label test written as `(…) is true`: PostgreSQL takes a bare `project_key = 'X'` as an equivalence class and adds it back behind the scan's other tests, among them the read of the row's vector.
Names have `bm25` indexes of their own because in an index of the whole text a name is a few words of a longer text, and BM25's length normalisation then lets a two-word message that holds the word score level with an issue titled with it.

Keep each `offset 0` of the search statements.
Without the one in the count's test of a hit, the planner can read `search_items` whole once the meaning arms make the hits look many.
Without those around a hit's text, PostgreSQL copies the expression into each place that names the text and runs each copy.
Without those in the near-copy and related-item matches, it reads a small project's rows once and tests each against each word, and every test decompresses the row's whole vector.
Keep the rescore (`SearchBM25RescoreDepth`) below pg_textsearch 1.7.0: a repack of `search_items` removes the HOT-chain defect that can corrupt multi-word index scores only until the next `bm25` build over rows that have such chains.
Measure from 1.7.0 on whether it is still needed.
Rescoring cannot recover a candidate that an incorrect index score leaves outside the scan's limit.
With a list for each kind on production, a rescore of the first 20 answered the reference top 10 in 516 of 519 lists, as a rescore of 50 did, and took 0.64 s at the median against 1.00 s; with no rescore, 513 lists were right.

With a list for each kind, keep operator-condition candidates in one shared CTE: reading the condition separately for each kind repeats a phrase's heap recheck over the same candidates.
The condition-word scan has `searchConditionWordsBudget` because cold heap reads can take much longer than warm counts (for 11 searches, 9 to 148 ms warm and, calculated at 0.687 ms a page, at most 3.3 to 36.8 s cold); an incomplete count must fall back to ordered scans.
PostgreSQL 18 estimates 64 bytes per heap page for an exact bitmap, so 16 MB covers about 262,000 pages rather than an arbitrarily large table; `search_items` had 155,902.
The materialized candidate CTE can spill under `work_mem`, and each kind reads those candidates again.
Keep the kind's ctid lookup written as `(s.kind = 'X') is true` so a btree on kind does not turn it into another kind-wide scan.
`search_condition_words` needs its own settings because the surrounding BM25 read disables bitmap scans, the access path PostgreSQL uses for GIN.
PostgreSQL does not inline a function with a `SET` clause, and restores the settings when the function returns.
The BM25 expression indexes on `text || ''` and `name || ''` keep ordered scans of bare `text` and `name` from choosing the all-kind indexes.
The Boolean name scan avoids walking many partial name matches to find the few names that contain every ranking word.
Its operand bound is `searchBM25BooleanOperands`, which reflects pg_textsearch 1.5.1's Boolean-scan limit.
A name, the stored one and the one a query types, reads each `-`, `_`, `.` and `/` as a space (`store.SearchNameWords`), since PostgreSQL's parser keeps a word written between slashes, as `legion` in `Dispatch/Legion/Envoy`, inside one token of the vector.
The same holds for a number inside a key, which the parser reads as a signed number: the vector of `SRCH-1042 follow-up` holds `-1042`, and its name the word `1042`, so `1042` finds that title.
A title can therefore hold every word of a name query while its item's vector holds none, so the BM25 title scans ask for no query word in the vector, and the built-in read takes such a row in a second arm, for its title list alone.
That arm runs in each search with a word to rank by whose kinds include issues or documents, reads every row of those kinds, since no index holds the names' words, and tests the name before the vector: on a scratch database of 30,293 issues, 61,250 documents and 1.4 million items, testing the out-of-line vector first cost about 172,000 buffers and 690 ms a search, and the name first 13,000 to 65,000 buffers.
A document's stored name leaves out the ending of its file name (`store.SearchNameOfDocument`), so for documents alone the title scans read each word of the query without an ending `.md` or `.markdown`, also where a space stands before the ending, as in `Quokka .md` (`store.SearchDocumentNameWords`).
The name without that ending, which a document's vector holds beside the whole name, is cut by the same list of endings (`store.SearchDocumentNameStemSQL`).
Every other ending stays a word of the query, so `go.mod` and `package.json` keep their meaning, and a search for the full file name of a document with another ending, such as `notes.txt`, does not find it by its name, since its stored name leaves that ending out too.
A query for `runbook.md` can also list `runbook.txt` by its name, which holds the words typed.
A document's vector holds its text alone, so a quoted name meets its quotes in the document's own name, set before that vector where the two fit under PostgreSQL's limit on a vector's size as read, not as stored.
The name, and the name without its ending where that ending is `.md` or `.markdown`, are each followed by a gap of places that no query word fills, so a phrase meets the name's words only in their own order and never runs from the name into the text.
Write a quoted name as the document writes it, since `"lq73_reindex_playbook.md"` meets no name written with dashes, and `"notes"` meets no name `notes.txt`, which `notes` finds.
PostgreSQL's parser can read a file name's `.md` as a word of its own, after punctuation or after a word with a non-ASCII letter, as in `Plan (v2).md` and `résumé.md`; a search in quotes, with no `OR` and no `-word`, still leaves that ending out of the name it asks for.
A quoted name that a document's name meets is a match as written, so the search does not broaden, and lists only the items that meet the quotes.
A search for a document's file name finds that document, with or without quotes.
An issue's title is scored with the query's `md`, so an issue whose title writes the file name can come before the document.
A name made only of stop words, as `about.md`, finds no title; a name with a dash after a space, as `Release plan - December.md`, reads its last part as a word to leave out; a further word that the name does not hold, quoted or not, a path before the name, a line number after it, as `lq73-reindex-playbook.md:12`, an ending outside the quotes, as `"Copy (1)".md`, two file names joined by `OR`, a name whose `.md` the parser reads as a word of its own in a search that writes `OR` or a `-word`, a search at a past time, the built-in ranker and a name that more than 100 documents hold may still miss the document by its name.
A phrase near the end of a text of over about 16,000 words can match or miss wrongly in the title list, since the name set before the text's vector moves the text's places by about 100 to 300 and PostgreSQL stops counting places at 16,383.
Stored word counts can spare a long candidate the parse of its whole text when it is scored.
Keep the ranked BM25 read at the query's top level or in a `FROM` subquery: pg_textsearch 1.5.1 does not take its ranked top-k path inside a CTE.
A scan inside a CTE also scores the whole text of each row that it gives a second time.
The literal query and scan settings also avoid pg_textsearch plans that return nonmatches at score zero or sort on one constant score.
Boolean scans require `default_text_search_config = english`, because the left side of `@@` is parsed with that setting.
Every server that loads pg_textsearch below 1.6.0 must set `pg_textsearch.compress_segments` off, as the `gcp:Dispatch` component does on the instance that it creates.
Version 1.5.1 can read beyond the end of a compressed posting segment and fail searches and vacuum with `XX000 Invalid logical page` ([the upstream defect](https://github.com/timescale/pg_textsearch/issues/584)).
With the setting off, 1.5.1 reads a block in place and keeps its page lock until the scan has read the segment: one lock for each word of the search that the segment holds, where PostgreSQL allows a process 200.
So the keyword half of a search ranks by at most 150 different words (`searchkit.SearchRankedWordsMax`), counted as the index splits the text: words with a digit first, then longer words, then those written first.
It chooses them by the search's own text alone, and cuts every longer search rather than only one that failed: both the stored word counts and the failure depend on rows that the reader may not read.
The conditions of a phrase or an excluded word stay whole, because a scan tests them on each row and looks none of them up in the index; the meaning half still embeds the whole text.
A search that leaves words out reads no list of titles, because a title is found there only where it holds every word.
A search of at most 150 words whose paths and names split into more reads none either, because that read would need a lock for each of them.
Turning the setting off does not mend an index that already holds compressed segments: `REINDEX` it with the setting off and `statement_timeout` at 0, or move to 1.6.0, which reads them.
Below 1.7.0 a `REINDEX` by hand can leave `search_items` in need of a repack, and no log line says so.
Cloud SQL's extension list gives no version of pg_textsearch, so read the one that the server has loaded with `SHOW pg_textsearch.library_version`; before the boot creates the extension, read `default_version` from `pg_available_extensions`.
Dispatch's tests of BM25 run against 1.5.1.
Do not stem operator-query lexemes twice: the English stemmer can turn `univers` into `univ`.
Deleted comments need their own delete-mark check because the keyword worker runs after the delete commits, and an empty vector can still match a query of exclusions.
On a database that ranks with BM25, the newest-items read of a conditions-only search of the present goes through the btree index, where it can stop at its limit before it has tested every matching row for visibility.
For every kind but issues it tests `updated_since` on `written_at` as well, so that it reads no item from before that time: an issue's date is that of its last update, which no index of `search_items` holds.
Where the search names an author who wrote few of the newest items, it goes through `search_items_author`, which holds each author's items in the order of time, so that it passes no newer item of another author.
The BM25 read, the capped count where one is sent and the page statement share a repeatable-read snapshot so a concurrent write cannot give them different views of the corpus.

The embedding queue spaces its calls even when none is throttled, because back-to-back calls can trip a provider's rate limit even within its quota.
Store a result, a blank row's too, only while the queued row still holds the hash of the text that was read, tested under that row's lock.
So a text that changed meanwhile is neither settled as blank nor given the vector of its old text.
Azure AI Foundry can answer `500` to an empty embedding input, which needs no vector.
pgvector refuses NaN and infinite values, so a non-finite response must not be stored as a successful vector.
The block-index tick, not the write, writes the windows of the blocks a write records, so such a write holds its owner's lock for its own rows alone, and the windows appear after the write rather than within it.
In the server, only the block index adds windows.
A repair that invented a window could embed text no reader can reach.
Block windows give a passage late in a long document its own vector rather than relying on one vector for the whole text.
Before the active identity's repair drops another identity's vectors of text that is not blank, or retries its dead rows of such text that has not changed, the configured embedder must answer successfully, through the queue or a canary.
Otherwise a bad deployment name or credential could remove the only available vectors.
Embedding repair keeps checking for other identities because a process with the earlier configuration can keep embedding during a roll, and the scan does not select its completed vectors.
An issue written with its embedding triggers disabled keeps its old embedding text until a title or spec write, or until a whole repair pass: one runs when a `worker` process takes the hold of the embedding queue, and again about ten minutes after one that failed or that skipped an item whose lock another session held.
A restart of a `worker` process that does not hold the queue starts no repair pass.
Coverage repair runs separately from queue draining so a large repair does not stop the queue embedding rows already added.
The queue's two loops each take a connection mark of their own (`poolguard.ForConcurrentRead`), because the pool refuses a second connection to a caller whose mark says that it holds one, and loops that shared a mark would refuse each other while either had a cursor open.

Counts run even without an embedder because counted writes do not depend on embedding being configured.
Before the switch to search upkeep, the older triggers write deltas, so that writes do not contend on one counter row.
A `worker` process adds the deltas to the counts about every ten seconds until the database has switched.
The recount of the upkeep's counts runs on a timer and checks source rows to include writes made with triggers disabled or under `session_replication_role = replica`; window kinds are counted from their embedding rows, not rebuilt from owners.
After such writes, the report can count too many or too few items until the next recount ends.
That can take about a day once search upkeep is active, and longer where deploys replace the `worker` processes more often than once a day: the report then reads the upkeep's counts, which each `worker` process tries to recount at a random time in its first day and then once a day.
When two processes try at the same time, one of them recounts and the other waits for its next day.
Until then the report reads the older counts, which nothing recounts.
So a write made with triggers disabled before the activation stays uncounted until the activation counts all source rows.
Search upkeep becomes active only once its counts are filled from all of its source rows.
No process embeds queued items until then, and a fill that is cut starts over, so each statement of the fill may take 30 minutes (`upkeep.WholeInputTimeout`), far above the time that it should need.
The fill takes its table locks before its first read, so that its snapshot holds what a transaction that had one of those tables locked exclusively has committed.
An ordinary write that commits after the snapshot leaves a mark, which the worker applies after the fill.
Until a database has switched, the report finds the longest waiting window through `embeddings_window_embedded_since` and `embeddings_window_unembedded_since`, so the predicates of that read must stay those of the two indexes.
A change to the window kinds or to their blank test (`windowItems`) also owes a migration that replaces `search_upkeep_embedding_rows` and `search_upkeep_truncated`, which repeat them.
The trigger `search_upkeep_embeddings_truncate` lists the kinds, so that migration replaces it too: after a truncate, a kind that it leaves out is counted wrong until the next recount.
Where they still stand, `search_coverage_count_embeddings` and the trigger `search_coverage_embeddings_truncate` repeat them as well, and count until the database switches.
The report names unindexed kinds separately so a reader does not mistake them for covered kinds with nothing left to embed.
The coverage report disables sort, parallel workers and JIT so that estimates do not introduce a sorted aggregate, a slower parallel plan or compilation work absent from their measurements.
Index scans remain enabled because oldest-wait probes need the first matching index entry.

One `worker` process at a time writes the coverage report to its log, every 15 minutes, for an operator's alerts.
A prober outside Dispatch cannot take its place: the routes that answer the report refuse it to a credential that may not read every project, and to a limited member, so a prober with an ordinary credential is refused once one project is private.
The worker reads as the owner of the tables, so its report counts the items of every project.
The route reads as the owner too, under `OwnerReadsSearchCoverage`, which it declares, because no request may read `search_upkeep_counts` or `search_upkeep_issues`.
Its counts therefore also hold items that a limited member may not read, even one who sees every project, so such a member is refused as well.
More people can read the log than the report, so its lines hold sums over all projects and name no item and no project.
A round that could not read the report writes one error and no counts.
While the older counts answer, a round does the same unless they hold the row of the kind `recounted`, which the recount of an earlier release left: without a recount the counts can be too low, and can be zero although items lack a vector.
No trigger writes that row and no answer counts it.
The row of a counted kind would not prove a recount, since a fold writes that row too.
No server of this release writes the row, so on a new database each round writes this error until search upkeep is active, and an alert on the error itself needs two in a row.
Once search upkeep is active, the report reads the counts of the upkeep, which its activation fills, and asks for no row `recounted`.
A round on a switched database whose activation was cleared for a refill writes the error, with the cause that the counts are not filled yet.
The error gives its cause from a closed list, and the `sqlstate` where PostgreSQL gave one, but never the text of PostgreSQL's error, because that text can quote a value or a key.
The report starts only after the registry of live server processes has admitted its process, so a process that the registry refuses takes no round from the workers that serve.
The lines of a round reach the log together or not at all, so a round is whole when its last line, `search coverage reported`, is written.
Where a kind lacks items and the report holds no age for them, the round writes its lines of kinds and then the error in place of that last line: the other kinds are judged, and the alert for a missing report still opens.
`duty_passes` records a round once its lines are handed to the log's queue, so a worker that stops between the two can have the round written twice, and one that stops while it reads can leave the round missing.
A round that `duty_passes` records can also be missing from the log: a full queue drops it whole, and a stop can end before the queue is written out.
So an alert for a missing report asks for at least one whole report in a time that spans several rounds, and never for exactly one in each.
A log rule cannot work out how long is too long, since that depends on the number of items, so the worker does and writes the window and its verdict in each line of a kind ([configuration reference](/legion/dispatch/reference/configuration/), `DISPATCH_SEARCH_COVERAGE_ITEMS_PER_MINUTE`).

Each `worker` process writes to its log every five minutes how many segments each keyword index has, how many saved rows the indexes have not written out, and how the queue of changed items stands, for an operator's alerts.
A search reads every segment of an index, so searches get slower where nobody joins them.
A line `dispatch: segments of a search index` names the index, `joins` is the value of `DISPATCH_SEARCH_INDEX_JOINS`, and `small` counts its segments on the three lowest levels.
`over_small=true` says that they are more than 100, and `over_minutes` for how long each report has found that.
It is a warning from 20 minutes on: the joins do not keep up, or nobody makes any.
Each worker counts for itself, so a restart or a release begins the count anew.
For a shorter time more than 100 can gather beside one large join without a fault.
After a build of an index its large segments count as `small` too, until their first join.
`large` counts the segments on the levels above.
A line `dispatch: too many large segments of a search index` is a warning that an index has more than 100 of them: no join brings their number down for good, so build the index anew ([how](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#repacking-search_items-after-a-bm25-index-build)).
A line `dispatch: saved rows that the search indexes have not written out` has the number of `rows`, up to 5,000, and is a warning where two reports in a row found more than 2,000 (`stands=true`) and `DISPATCH_SEARCH_KEYWORD_LIST` is `one`: each search then scores every one of them itself.
With `kinds` no search reads these rows, and up to 5,000 are normal.
No search scores them either while a server with `one` still makes a list for each kind, because the index over every kind is missing or the fill of the stored terms is not done, but the warning can come all the same.
No row leaves that number while `pg_repack` rebuilds `search_items`, or while a transaction that is older than its save stays open, so either can bring the warning although the worker does its work.
A line `dispatch: the queue of changed search items` has the number of `rows` that wait in `search_items_queue` and the smallest id (`first`) that names no text file, and is a warning with `stands=true` where that id is the same as in the last round: of the changes that wait, the worker has written none since but those of text files, and search does not show the rest.
One item that runs into a limit of the database server does not make the queue stand, since each try moves it to the queue's end, while any other error of an item does.
The line says nothing of an uploaded text file that waits or cannot be written.
The lines of a round reach the log together or not at all, so a round is whole when its last line, `dispatch: segments of the search indexes reported`, is written.
On a database that ranks without `pg_textsearch` a round is the line of the queue and that last line, with `indexes=0`.
A round that could not read the segments, or got no answer in 30 seconds, writes `dispatch: segments of the search indexes not reported` with the error instead.
A full log queue drops a round whole, and a stop can end before the queue is written out.
So an alert for a missing report asks for at least one whole report in half an hour, and never for one in each five minutes: none in that time says that no `worker` process runs this job, or that each of its reads failed, and then the error lines say why.

A queue must start after its process registers so processes starting with different embedders agree on one active identity rather than dropping each other's vectors.
A process with a different identity can return keyword-only results without a degradation mark because search compares only vectors of its own identity.
After an identity change, meaning search finds only text embedded under the new identity until the queue catches up, and a search at a past time never finds by meaning what was embedded again after that time; the absence of a degradation mark does not prove complete coverage.
During such a change, with the roles in processes of their own, no queued item is embedded from the stop of the last old `worker` process to that of the last old process: the work waits in the queue.
An `api` process still embeds search queries with its own embedder.
The holder of the embedding queue's hold gives it up once its own identity is no longer active, so that a process of the active identity can take it.
It reads its identity and the search upkeep gate each second, and one failed read does not end the hold, because the model calls in flight would be lost and paid for again.
It gives the hold up when no such read has passed for 15 seconds, which is as long as a hold lives without renewal.
A failed model call that the holder cannot record at once stays in its memory, and it records the failure before it sends that text to the model again.
That memory ends with the hold, so the next holder can send such a text once more with no record of the failure.

A model change on Azure takes a new deployment name or endpoint host, since the embedder's identity names the host and the deployment, not the model behind them.
Background embedding shares one token bucket across processes because a provider's quota belongs to the account or deployment, not one process; a call whose reservation fails goes out without it.
With different ceilings, the shared bucket refills no faster than the larger ceiling; this does not turn a token bucket's burst allowance into a strict per-minute cap.

The keyword-history fill runs under a renewable duty hold, so that one process fills at a time.
After a batch that read events and succeeded, it rests as long as the batch ran, to keep to at most half of one backend's time.
The fill rereads a held event horizon because a transaction that rolls back sends no notification.
A missed hold-release notification costs a process that waits for the fill's hold the time until its next try; a holder that died is replaced only when its hold expires.
The keyword-history fill's lease-pool reservations keep a batch from waiting behind requests and its hold renewal from waiting behind a batch.

A row of `search_text_versions` stores when its version stopped holding (`ended_at`), so that a search at a past time does not look for a newer version of each text that it finds.
Write that table only in a transaction that holds the row of `search_text_versions_fill` for update: the trigger that writes the ends does not see a version that another transaction has not committed, and would leave two versions of one text open.
A message can become the comment with its id: the rows of both kinds with that id are then the versions of one text, and the trigger ends them together.
An end never moves later, so a second trigger keeps the stored end where a write would set a later one, as the fill's write of the ends does for such a text, because it reads one kind at a time.
The fill writes the ends of the rows stored before the column in batches, and then sets `ends_written`; until then a search looks for the newer version.
That fill rests after each batch until the cluster's write-ahead log is back at `DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND`, because a row that leaves its page writes each of its words to the word index again.
After a batch that gave way or ran out of its time, the rest does not count the log that the batch wrote.
A new event ends the rest, so the fill still writes new versions at once.
A batch of new events inserts its newest version first: the trigger then finds the next version of a text already there, and writes each row once.
A batch that writes ends, for stored rows or for new events, waits for a row's lock for a quarter of `deadlock_timeout` and then starts again: the key fill, and a save of an item whose row-security key is still empty, lock the same rows in another order, and the server must not cancel the save for a deadlock with a background job.
A batch of new events that gives way runs again, up to 20 times in a row, and rests before each time for as long as it ran.
Then that pass of the fill fails, and the fill starts another one after its usual wait.
The keyword spec vector pass, which drops the copy of a spec's words that each replaced version of an issue stores, starts when every version has its end, which can take hours after the upgrade.
It also starts after a batch of those ends has failed.
A search answers the same before and after that pass.

The fold of the deltas takes one transaction-scoped lock, so that it takes turns with the folds of other processes and with the recount of an earlier release, which replaces the counts.
Keep the bitmap budget of the read before the switch large enough to avoid lossy rechecks of blank-text predicates, rather than relying on estimates of the embedded share.
Coverage repair takes no pass lease of its own: only the process that holds the embedding queue runs it, and that process gives the hold up once its embedder is no longer the active one.

### Further back in long files

`GET /api/v2/long-file-search-results` finds uploaded text files by what stands behind their first 64 KiB, and the page and `dispatch search` show them under the results as "Further back in long files".
It is a read of its own with its own time limit, so the results never wait for it: 3 seconds to find the files, and 15 seconds where the query has a quoted phrase, as for the results.
The page ends the read when its search changes or closes.
A file is listed when the text behind its first 64 KiB (`filetext.FirstPart`) holds a word of the query that the first 64 KiB lack, or completes a quoted phrase or an `OR`.
A file can therefore stand in both lists.
The palette and `dispatch search` name the part of a file that the results and this list read together: 1 MiB where the list reads the file, and 64 KiB elsewhere.
A hit holds `file_bytes_listed` once the pieces of its file's latest version are written.
The search waits at most a second for that, and a hit goes without the field where it cannot be read.
The answer of this list holds `file_bytes_searched` where the time did not run out.
A file that still waits for its pieces does not change that number: the hit in it says 64 KiB, and `filling` brings the notice that some long files can be missing.
`file_bytes_searched` of a search stays at what the results alone read, because a client of an earlier release shows no list and says that number.
Words, quoted phrases, `OR` and a leading minus hold over the whole stored text, which is the file's first 1 MiB: an excluded word takes the file out wherever it stands.

`file_text_pieces` holds each text longer than 64 KiB in pieces of at most 32 KiB, as a 64-bit number for each word (`store.FilePieceWordsSQL`), with no copy of the text and no positions.
A GIN index finds the files by word.
It holds the words of the first 64 KiB and those of the rest as one set each (`part_words`), and its keys start with the number of a segment that 1,000 files share, so that writing a file changes few pages of it.
Two words can share a number, and two words of a phrase can stand apart, so a phrase is then tested in the file's own text, for the best files first and only until the page is full.
That is why `total_capped` can say that more files match than `total` counts.
A piece repeats the last words of the one before, so that a phrase across the cut is found.
PostgreSQL keeps at most 255 positions of a word in one vector, so a phrase with a more frequent word is tested again over short windows of the piece.

The order is the sum of the weights of the query's words that the whole file holds, where a word that fewer of the reader's files hold weighs more, and then the newest version.
The access rule stands in the statement that finds the files, before the weights, the order and the count, so a file that the reader may not see changes none of them.
No request may read `file_text_pieces`: the server finds the files as itself, and reads the name and the passage of each listed file as the caller, under the row policies.

With `DISPATCH_FILE_SEARCH=off` the answer's `state` is `off` and the list is not shown.
The pieces are written at every value of the setting, so the list is whole once the setting lets it be read.
`filling` is true while a file, a new one or one that the [fill of the files stored before](/legion/dispatch/server/backfills/#backfilling-the-pieces-of-long-files) still has to write, has waited for its pieces for more than 10 seconds, and until a worker has looked for the stored ones once.
A single upload gets its pieces within seconds, so it brings no notice.

A search whose whole text is one issue key, of a project that the reader may read, reads no text, so the list holds no file for it, and neither answer holds `file_bytes_searched`.

### The switch to search upkeep

Deploy the queue-aware block reader and the repairs that restore current issue and window text before preparing the schema.
Every serving process and the oldest permitted rollback release must hold those changes.
Confirm completed activation and refill before recording historical activation.

`20261230225000_embedding_window_restore` replaces the function that writes windows, so that a text that returns gets its current text, hash and block IDs back in the vector's row.
It repairs later writes alone.
The windows that were stale before it are repaired once, by the block-index worker, from the progress and the list of owners that `20261230225200_embedding_window_membership_repair` creates.
That repair starts when search upkeep is active and every transaction that was open after the migration has ended, except index builds and compaction steps, which write no row.
It lists every document with a version, comment, message and ask, and writes the windows of each again from its blocks.
Ordinary indexing goes first in each round.
While the repair writes the windows of one owner, it holds the lock of that owner's issue, so a save of any document, comment, message or ask of that issue waits.
A document that belongs to no issue has a lock of its own.
A window whose text and first block are unchanged keeps its retries, its age and its vector, so the repair calls no model for it.

An owner that cannot be repaired yet stays listed, and the log names it: its index is behind, a settlement is pending, a lock is not free, the database answers an error, or its content is of a newer build.
The worker tries it again, every 30 seconds while it settles none.

Some documents cannot be repaired from what they store at that moment:

- The live document does not decode or is outside the schema, and its latest version is not indexed as a text without blocks; or it has no stored state, and its index is behind.
  The repair asks for no index of such a document: ordinary indexing would give it no blocks, and its windows would go.

- The stored text of the latest version does not parse, or a block of its index is not found in it.

- The index is behind, and ordinary indexing refuses the document: its live text is not the latest version, and no settlement will bring it into one.

- A retired document has blocks, but no row says of which version.

- A block of the latest version has no ID in the live text or in the index, and the index is of that version or the document is retired.

The repair then stores the cause as the owner's `reason`, leaves the windows as they are and does not try that owner again.
A later edit of such a document writes its windows as usual.
Such an owner keeps its old block IDs until ordinary indexing writes its windows again.

A document whose latest version an older renderer wrote is not one of these where its content has not changed since that version.
The two texts can then differ in blank space, and ordinary indexing, the window pass and the repair all take the live text for the latest version.
Such a document is still refused when a live block has no ID, when its stored text does not parse or when its live text cannot be read.
An earlier release refused such documents for one of three reasons, and the repair tries each owner with one of those three once more.
While an open room in the worker's own process gives the text, nothing proves the document unchanged.
Where the stored text then does not give every block, the window pass leaves the windows and their marker as they are and tries again in a later round.
The repair leaves such an owner listed until the room closes, with no reason or with the one that the earlier release stored.
Where that release had already ended the repair, `completed_at` is null again until those owners are decided.

`20261230225100_search_upkeep_switched` records that search upkeep was activated, in the activation's own transaction, and for a database that is active already.
None of these migrations changes the older trigger functions or the compatibility probe, `search_upkeep_kept_triggers_stand()`, so the record alone does not stop their work.

Before the deployment that changes the probe, record the version of the window writer's migration and the database time after its commit.
From a fresh connection that can read every session, confirm that no serving transaction started before that time remains, that no prepared transaction remains, and that no session in a transaction hides its start.
A call that was already open can still run the earlier function body, so neither the migration's time nor a completed window marker replaces this check.

The deployment that changes the probe does not wait for the end of the repair of the stale windows: the repair goes on after it, and a window that the repair has not reached keeps its vector or its place in the queue.

The repair has ended once `completed_at is not null` in `embedding_window_membership_repair`.
The schema allows it only when the earlier transactions have ended, all owners are listed and none is left without a reason.
Then read which owners kept their old block IDs, by reason:

```sql
select reason, kind, count(*), min(id::text) as example
from embedding_window_membership_owed
group by reason, kind
order by count(*) desc;
```

A row with no reason is an owner that the repair still tries.
Ordinary indexing does not touch this list, so it can hold documents that were edited since and are right again: each count is an upper limit.

In that later deployment, `20261230232000_search_upkeep_switch_functions` makes the older trigger functions return before their work once the permanent record exists, and the compatibility probe then answers false.
It does not replace the window writer.
Until a database has switched, the older triggers copy changed issue text into `embeddings` and maintain `search_coverage_counts` inside each write's transaction.
Afterward, changed text waits for its vector in `embedding_queue` alone, and servers stop folding and reading the older counts.
To see whether a database has switched, run `select public.search_upkeep_has_switched();`.
A look in `pg_trigger` cannot tell, because the older triggers stand before the switch and, until a server removes them, after it.
A migration that replaces the function of an older trigger must keep its test of the switch ahead of its work.

Never delete the record, also not in a reset or a rollback of the image: it says that an embedding or a coverage count of the older shape can lack later writes.
`dispatch-seed` and the identity reset of a restored corpus clear the activation for a refill, and keep waiting text, marking and the record; the end-to-end suite's reset empties the queue with its source texts and keeps the record.
Until that refill finishes, the coverage route of a switched database answers `503 SEARCH_COVERAGE_NOT_FILLED`.
No serving process clears the activation of a switched database.

**Rolling back a switched database.**
An image rollback needs no schema change, but go back only to a release that holds search upkeep (cybermonklabs/legion#6816) and both of these fixes (cybermonklabs/legion#16141):

- The embedding state of a block counts text that waits in `embedding_queue`.
  A release without this fix reports a block as embedded while its newer text still waits.

- An issue or a window whose text changed and then changed back gets that text back in its `embeddings` row, whichever step finds that its vector already holds the text: the queue's settlement, the repair of issues, search upkeep's own pass or the repair of window ages.
  A release that lacks this fix in any of those steps can leave the text of the change in the row, and embeds that text after a change of embedder.

The [rollback floor](/legion/dispatch/server/processes/#running-more-than-one-process) holds search upkeep, both fixes and `20261230232000_search_upkeep_switch_functions`.

A release from before search upkeep looks for changed issue text in `embeddings`, where nothing writes it after the switch, so it never embeds that text.
Once a server has begun to remove the older objects, the release must hold that migration too.
The down files of the switch, its functions and the writer repair refuse before they change anything once the record exists.
Before the switch, undo the conditional functions first, then the record, then the window writer.
Remove the window repair's tables only after every process that uses them has stopped.

**Removing the older triggers.**
Once search upkeep is active on a switched database, a `worker` process removes the older triggers with their functions, tables, columns and indexes, in the background after it serves (`store.RetireSearchUpkeep`).
No migration does it, because the drop of a trigger or a column waits for every open write of its table.

Deploy this release only after `legion-envoy-v91.0.0`, whose newest search upkeep migration is `20261230232000_search_upkeep_switch_functions`, has served and has activated search upkeep: the steps to upgrade a database with events ask for it ([Migrations](/legion/dispatch/running-dispatch/#migrations)).
Every server that still runs, and every release that a rollback may go back to, must hold that migration.
Such a release holds a removal off while it uses these objects: its transaction takes `search_upkeep_switched` in `row share` mode before it locks or reads a table that the removal locks.
The removal does not check which builds run.

It first drops the four indexes, each concurrently.
Each later step is one transaction that drops the objects of one table.
The step takes `search_upkeep_switched` in `exclusive` mode first, keeps it until its commit, and reads again that search upkeep is active.
It waits at most one second for a lock and ends within five seconds.
A step that does not get its lock in that time changes nothing, and the server goes on from that step a minute later.
Between two steps, this release and the one before it both serve.
The line `dispatch: retired the older search upkeep` in the log says that the removal has ended.
While search upkeep is not active, the line `dispatch: the older search upkeep stays until search upkeep is activated; trying again later` repeats each minute.

This release does not move text from `embeddings` to `embedding_queue`.
So on a database that has not switched, it refuses while `embeddings` holds a window's waiting text or an item's failure that `embedding_queue` lacks: it does not activate search upkeep and removes nothing.
The refusal is an error in the log that names the release to run first.
Until then no new text gets a vector, but search by keywords answers as before.
The coverage route answers from the counts that the database holds.
On an old copy whose counts were never recounted these can be too low until the named release has run.
The migration `20270101230811_older_search_work_refused` fails while such work waits, so a database that this release has migrated holds some only where a restore of single tables brought it.
Run the named release on the database that the rows came from until `select activated_at from search_upkeep_state` answers a time, and restore from that database again: the named release cannot write on the schema of this one.
An issue whose text waits only in `embeddings` causes no refusal, because the coverage repair queues it again from its title and its primary spec.

A dump from before the removal restores with the older objects, and the first `worker` process on the copy removes them.
After the removal, a release before this one still owes `embeddings_window_embedded_since`, `embeddings_window_unembedded_since` and `embeddings_dead_model`, and cannot build them, because their columns are gone.
So its processes write two errors, both while a deploy replaces them and after a rollback to such a release.
Each `worker` process writes `dispatch: an index build failed` once for each of the three.
Each process of every role writes `dispatch: an index build is overdue` for each of the three at its start and then every hour, where the migrations that made the indexes were applied more than six hours before.
For these three names nothing is to be done: no statement reads the indexes then, and the lines end with the processes of such a release.

### Meaning search by project

`DISPATCH_MEANING_VECTOR_ARMS` turns on reads alone: the copies in `meaning_vectors`, their repairs, the graph builds and the prewarm run either way, so that the graphs are ready before a search needs them.
Turn it on only once the `meaning_vectors` fill is done and the graphs are built and recorded warm ([the store's rules for them](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#meaning-vectors)).
Until the fill is done, a search of the present reads `embeddings` whatever the setting says, because `meaning_vectors` lacks every vector written before it existed.
With the setting on, a search of the present finds issues and asks by meaning through `meaning_vectors`.
It finds comments and documents as with the setting off: by their words, and ranks them by the meaning of their own windows too.
So a search of comments or documents alone runs no arm over `meaning_vectors`, and takes a meaning slot only if one is free.
The header `Dispatch-Meaning-Vector-Arms` asks for arms for its own search of the present.
`on` does for that search what the setting does for every search.
`all` finds comments and documents through `meaning_vectors` too, and a search of them alone then waits for a slot as any other search does.
Any other value asks for nothing, and no value turns off the arms that the setting runs.
Neither the setting nor the header changes a search at a past time: it compares every embedded text, because a walk of a graph can miss a text, and it finds comments and documents by their words alone.
The related-item check does not read the header.
Each arm then reads only the vectors of the projects that the reader may read, so a row that the reader may not read changes no result by meaning.
The vectors of a private project stand in the default partition, beside those of other projects: no arm walks a graph there, and each read of it names the projects' keys.
Where the fill's record cannot be read, a search of the present leaves its meaning half out and does not turn to the graphs of `embeddings`, because they hold every project's vectors.

A search filtered by status, author or a written time reads the issues and asks of a large project from the items that the filter keeps, and not from the project's vectors.
It lists those items first and then ranks exactly their vectors, because a walk tests every near vector that the filter drops, and where it ends short of its depth the arm reads every vector of the project after it.
The list stops at a bound, and past it the arm drops what it listed and does what a search without a filter does: it walks the project's graph, or reads every vector where the project has none.
The bound follows from the walk that the list replaces (`MeaningWalkBreakEvenVectors`), so change the walk's depth and not the bound; the measured cost behind it is in [the store's rules for reading the vectors](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#how-a-search-reads-the-vectors).
Of a project's M vectors of a kind, n pass the filter, and a walk that hands up L rows tests about L × M / n vectors.
A vector read by its item costs about as much as three that a walk tests (`meaningKeptVectorWalkRows`), so a read of the n costs what the walk costs where n is the square root of L × M / 3.
A walk also stops testing after 20,000 vectors, so where fewer than L × M / 20,000 pass, it ends short and the full read follows: the bound is the larger of the two.
Both terms take a filter to have nothing to do with the query, and a wrong bound costs time and, while the graphs are warm, no result that the search has without the list: the read by the items is exact, and past the bound the arm makes the approximate walk that it makes without the list.
The bound counts vectors and not items, because each window of a long ask has a vector of its own: the list stops at one item past the bound, and the read of its vectors at one vector past it.
A project without a partition, as each private one is, has its vectors counted only up to one past the exact bound of their kind (`ExactBound`), so its lists stop at a lower bound than their real number would give.

Each list, and the count of the comments and documents that a filter keeps, starts from the searched projects and visits no item of another one, so neither a search's time nor the `filtered_pass` step in its record grows with a project that its reader may not see.
Issues of a status or a span of dates are listed from the project's rows of `issues`, because `search_items` holds the time an issue was made and not its last change.
No index holds that change, so a filter of dates alone reads the row of each issue of the project.
An author's issues, and all asks, are listed from `search_items`, whose worker is to follow 95 of 100 writes within 2 seconds (`SearchItemsQueueBatchTarget`), so such a search can miss a newer one, and nothing marks it.
Three things keep PostgreSQL from planning a read of every project's rows: a list and a count run without sequential scans and merge joins (`meaningListSettings`), they take a column of each issue that no index holds (`MeaningListedIssueFromHeap`), because the indexes of all projects' issues hold the status too, and they read an author's or a date's items by a range over the columns of the project's index (`MeaningItemsOfAuthor`, `meaningItemsWritten`), because other indexes of `search_items` start with the kind.
A list that tests an author or dates and also a status starts from the author's items, or from the asks of those dates, if they are no more than the bound.
Otherwise it looks up the items of the project's issues in that status, one issue after another, until it is past the bound, so at most it looks up each such issue once.
A list that passes its bound, runs out of its time or finds one of its indexes still being built marks nothing, because the walk and the full read follow it.

`degraded: meaning_partial` says that a search left out part of its meaning half, so an item that shares no word with the query can be missing.
A search that finds comments and documents through `meaning_vectors` leaves out those of a large project rather than read all their vectors, because at ten times production's size such a read sorts tens of millions of copies.
Where a cause below names comments or documents, it applies to such a search alone.
The cause says which part, and where several apply, the first in this order is named:

- `graph_missing`: a large project's comment or document graph is not built, or its rows stand in the default partition, as a private project's do; or a project's vectors are on their way into or out of its partition, after a change of its visibility, or moved while the search ran and it had lost the connection that holds them in place.

- `graph_cold`: a graph is not recorded as read into shared buffers, as after a restart of the database or a rebuild of the graph, until a pass of the prewarm has read it.
  An issue or ask graph in that state is still walked, so for those the cause says that the time for such walks ran out first.

- `reach_failed`: the search could not read which vectors it can reach, whether they moved while it ran, or whether the fill is done.

- `graph_held`: a rebuild swapped in a new comment or document graph while the search read the old one.

- `filter_budget`: in a search filtered by status, author or date, a large project's comments or documents ran past their time, or their walk may have missed some that pass the filter.

A comment or document that the keyword half finds takes its meaning from its own windows where its meaning arm does not run or does not list it, such as one whose text changed after it was embedded, so that it does not rank on its words alone until its new vector is written.
Those windows can hold the vector of its older text, so until the new vector is stored such a hit can still rank by that text.
Once the fill is done, a search of the present with the setting on, or with the header, finds no issue or ask by a vector whose new text is queued; with `all`, it finds no comment or document by one either.
Any other search does not make that test, so it can find an issue or an ask by its older text until the new vector is stored.
The edit of a comment, ask or document does not queue its new text itself: a background pass does, and until it reaches the item, a search by meaning can still find the item by its older text.
That pass runs every 30 seconds, and every 2 seconds while it has more items than one run takes.
On a switched database the edit of an issue does not queue its new text either: search upkeep does, which the edit wakes and which also looks for edits once a second.
Where a comment or document holds the same text twice and the first place is edited, a search by meaning can miss the second until the first has its new vector and the next maintenance pass has run, usually within about a minute.
A text that failed 10 times gets no vector, and then the second place stays missed: `select count(*) from embedding_queue where dead` counts such texts.

### Meaning slots

A search by meaning holds one meaning slot from its embedding until its page is read, and `DISPATCH_MEANING_SLOTS` sets how many slots each process has.
Related-item checks take slots too, but never the last one, so they alone cannot make a search wait.
The holder of a slot can have five connections of the system pool, the larger part of the shared pool: the search's own and those of its four helpers.
So a process with the `api` role refuses to start where `DISPATCH_MEANING_SLOTS` is set and its slots could take more than its system pool has.
That pool has `DISPATCH_POOL_SIZE_SHARED` connections, less the four of the request pool, and less the six of the background index builds where the process also has the `worker` role: at the default of 48, 8 slots fit without `worker` and 7 with it.
With `DISPATCH_MEANING_SLOTS` unset, such a process starts and logs a warning.
Every other request of the process uses that pool too, so leave room in it beside the slots.
A helper that gets no connection within 5 ms stays out, so where the pool is full, more slots leave each search with fewer helpers.

### Waiting for the query embedding

A search of the present that a caller waits on gives its query embedding `searchEmbedBudget`, or until its keyword read answers where that is later, and then answers by keywords marked `degraded: embedder_unavailable`.
The answerer's search has no such budget.
A search at a past time has none either: the statement of its page waits for the embedding.

Each query embedding sends two calls to the model service at once and takes the first answer, so that one slow call does not decide how long the search waits.
So query calls take twice the quota that their number suggests.
`DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT` sends the second call to another deployment; it must be of the same model and version, because its vectors are compared as the first deployment's.
A failing second deployment shows in no search's answer: one warning names it until a call to it answers again, and each search record names the deployment and the outcome of each embedding call.
With `DISPATCH_EMBED_KEEP_WARM_INTERVAL` set, any call to the endpoint's host restarts the interval, so a busy process sends no keep-warm call.
To compare searches with either setting on and off, tell them apart by `pipeline_version` in their [records](#search-records).

### The time a search has

The keyword transaction and the meaning transaction of a search each take a bound of their own, counted from their start, and set it before their first read.
The reads around the page share one deadline, fixed as the search starts, and PostgreSQL ends each of them under a `statement_timeout` of what is left.
Each goes as a batch on the pool, and on a connection that has not prepared its statement yet, PostgreSQL parses it before that timeout is set, so a parse that waits for a table lock ends at the role's own limit of 30 s.
What is left is counted before such a read waits for a free connection, so on a full pool it can end later than the search's deadline by the length of that wait.
The reads that complete a found page have at least `searchAfterPageBound` of their own, so that a page found at the last moment is still answered.
They read the caller's access again in their own snapshot: an item that the caller lost during the search stays on the page as it was found and gets nothing newer.
The second connection of a search at a past time can sit idle for as long as its stage by meaning may take, which is 9 s (`SearchBoundsAtACut`), and PostgreSQL ends a transaction that sits idle for 15 s (`store.IdleTransactionTimeout`).
Whoever raises that limit to near 15 s must give this connection `store.AllowIdleSetting` too, as the first one has it (`BeginMeaningRead`).

### Ranking and paging

A search finds an issue with a terse title by what its spec says, and BM25 can rank the longer issue text below the spec document.
With `DISPATCH_RERANKER=azure`, a full search of the present whose offset is below 50 sends its first 50 hits to a reranker when its request sends the header `Dispatch-Reranker: on`, and every such search does with `DISPATCH_RERANK_EVERY_SEARCH=on` too.
The header is for tests, and the server does not check who sends it: another value than `on` asks for nothing, and without `DISPATCH_RERANKER` the header changes nothing.
The issues that the query names by key stay first, in their order, and the reranker orders the rest.
An issue still stands above its own documents.
Each hit keeps its fused `rank`, so on a reranked page the ranks need not fall from one hit to the next.
The search statement itself gives the reranker step its input (each hit's kind, owner and document name, and its text as the item holds it now), so the step reads nothing of its own.
An issue's text there is its key, its title and its specification, not its indexed text, which can be older than the issue.
A comment's text there is the text its reader may see, as in the snippet.
An uploaded text file's text there is its name, its slug and its file text, as for a document, so the reranker's provider gets an opening and at most one later passage of the file's text.
In the part of a document's, a file's or an issue's text that is sent, each plan task keeps its words and leaves out its attribute set (its id, its role and its `needs` and `issue` values), for every caller.
The statement converts only the first 65,536 characters of a document's, a file's, an issue's or a post's text, the bound a block's rank reads, so no passage past that bound is sent.
In a document's, a file's or an issue's text the conversion takes out each ask as the indexed text does, from its opening line to the line that closes it ([Search](#search)); an ask that is itself a hit sends its own text.
Such a text longer than that bound is read as cut, so the conversion also takes out an ask that the cut leaves open, to the end of the cut; a line that opens no ask, such as one with a label or quoted in a sentence, keeps its words, as in the indexed text.
The name and slug or the key and title before a text do not count toward the bound.
The length test reads at most one character past the bound, and the snippet reads each whole text of every hit the reranker is given, where a page without the reranker reads only its own hits.
The step cuts each text at its blank lines into passages of at most 1,600 characters.
It sends the first 600 characters and the later passage that best matches the query's words, or, when the first passage matches best or no passage matches, the longer of the first 600 characters and the first passage.
The call ends at its timeout or 5 seconds before the search's own deadline, whichever comes first, so a slow search still has time to read its page's marks.
If the reranker fails, answers no result or is out of time, the page keeps the fused order and the answer sets `rerank_fallback`, which says nothing about the meaning half (`degraded`).
Keyword-only searches, past-time searches and pages from hit 51 on are never reranked.
Nor is a search whose every word is a key written with its hyphen, in any case, of a project its caller can read, such as `SAIL-1` or `SAIL-1, SAIL-2`, since it lists the named issues and then what references them: it has no `rerank` step in its record and no `rerank_fallback`.
Nor is a search of a bare run ID, one number of at least 10 digits with no kind named, since it lists the items that hold that number first; with a kind named, it keeps the fused order and can be reranked.
A word such as `SAIL 1`, `sail1`, `sha256` or `phase 2` is no key, and neither is `SHA-256` where no project `SHA` exists or `PRIV-1` for a caller who cannot read `PRIV`: a project hidden from the caller reads as one that does not exist.
An issue search (`kind=issue` alone) is the exception: there `SAIL 1` and `sail1` name the issue `SAIL-1`, as `SAIL-1` does, when its caller can read `SAIL`, and the search answers from that key before the reranker is asked, so it is not reranked either.
The statement that reads the search's query tests the keys' projects, and only for a search that could be reranked and whose every word has a key's form, so that test adds no statement of its own; its time counts in the request's access time.
Where it finds a key whose project the caller cannot read, the transaction that answers the search sends one more small statement, which tests the keys' projects again as that transaction sees them, and whose time counts in the request's access time too: a project given to the caller between the two reads makes the search one of keys alone, and it is not reranked.
Hits that score alike are ordered by recency and id, so that consecutive offsets walk one ranking once while neither the corpus nor its ranking changes.
A reranked search is the exception: each page makes its own reranker call, so when one call fails or orders the hits otherwise, an item can stand on two pages or on none.
A page that another reading answers, such as keywords alone, has another ranking, so a hit can repeat or be missed between it and the next.
Adding an issue that is not itself a hit, which `DISPATCH_SEARCH_ADDED_ISSUES` turns on, is never done for broadened reads, or for operator queries because checking the issue's conditions would require reading its search vector.
Go normalizes issue-key forms so the statement can join by the `issues` primary key instead of testing a pattern against every issue.
A key takes the short path of an issue-only search only where its project exists and the reader can read it, so a hidden project answers as a missing one does, and a word such as `utf-8` still gets the full search.
A full search of the present whose whole text is one issue key with its hyphen reads no text, unless issues are the only kind that it asks for: it lists the issue and then only what references it.
It takes the links that the read of an issue's references takes (`refs.ReferencingItems`), and leaves out the name that that read gives each item, because only the items of one page are shown.
Unlike that read, it lists the items of no project that the reader may read, such as a comment on a file of their own conversation.
It reads whether the reader may read the issue before it reads a reference, so a key that names no issue and the key of another person's author-only issue answer alike.
A reference counts from the time at which its link was stored, and an edit that keeps the link keeps that time.
A present search of one bare number of at least 10 digits, with no kind named, puts candidates whose own text holds that number as a whole word outside link addresses before other candidates.
The indexed vector must match the quoted number, and Dispatch's Markdown parser projects each current source field before PostgreSQL's text parser tests the whole field for that number.
Stored document and primary-spec Markdown enters the same projection as other current fields, including displayed ask blocks and plan tasks; the indexed quoted-number match remains a separate gate.
The current-field test builds no size-limited vector, so a long field cannot lose a number near its end.
Between kept text spans, a source gap containing removed markup becomes ` | `; gaps containing only white space keep white space.
Addresses that stand in text, code or raw HTML keep every character with their digits masked as `x`, so the text around them retains its PostgreSQL token context.
An address ending at a closing bracket, a `|` or a backtick gets a following space, so PostgreSQL cannot read the next number as part of it.
For addresses left in text or code, white space, quotes, backticks, `<`, `>` and `|` end the address, as does a closing bracket that the address did not open.
An item that has just lost the number loses the lead at once.
A newly added plain-text occurrence leads immediately if the indexed text already matches the number, for example through an old `?run=` address; otherwise it waits until indexing supplies that match.
A number that stands only in a document's name gives no lead: the search finds the document by it and ranks it like any other match.
Visible link labels count as text, and a candidate found only by meaning receives the same lead.
This classification reads only the finished candidates and shares the answering search's snapshot and deadline.
The source read reuses the selected identities without reapplying request filters or indexed project labels, so a pending index update cannot withhold the lead from a candidate selected by its current fields.
Keep the page's project in `number_project`, not `project`, so a bare issue number can prefer that project without narrowing the search to it.
Past-time search divides the fused scores of hits not promoted by key by `searchFusionK + 1` to retain the published `rank` scale.
Without a status, author or `updated_since` filter, and with words to rank by, it leaves out deleted posts by an anti-join on the partial index of deleted ids, so that it reads far fewer posts' rows before it ranks the matches: 38,588 matched comments took 1.7 s of a first run to read.

The scoped count and the condition-word function set `work_mem` to 16 MB because a lossy bitmap must recheck query words on heap rows: 0.72 s at 4 MB against 86 ms at 16 MB to count 50,001 rows, and 1.56 to 2.36 s against 0.17 to 0.31 s for eight scoped counts.
The measured scoped counts do not improve at 32 or 64 MB over 16 MB; 8 MB is unmeasured.
Measurements of the meaning statements of 16 searches that name a project, at 4 and 16 MB, return the same pages, in the same order and time, so they do not justify raising the meaning statements' budget.
The count of a search by an author takes the 16 MB as well, with a custom plan, so that PostgreSQL meets the author's index (`search_items_author`) with the words' index before it reads a row.
Its author condition has a second half that no item meets (`searchNobodysItem`), because PostgreSQL serves such a condition by bitmaps alone.
That half tests the author alone, so that the bitmap still meets the words' index, which tests the kind.
With `updated_since`, the count tests `written_at` of every kind but issues beside the date it already tests, so that PostgreSQL meets the author's index with those dates as well before it reads a row: 0.15 s against 3.3 s for the items of one hour and a half of an author with 279,000.
The planner takes every author to use a word as often as everyone does, so for a very common word it could otherwise scan the author's index by itself, and then read all of the author's items where that author hardly uses the word: 1.1 s for 119,000 items, against 0.05 s.
Turning index scans off for the whole count instead doubled its time for a reader of few projects, because each row's access test looks rows up by key; `search_author_words` reads one table, so it does turn them off.
On a test database of 1.19 million generated items, that took the count of one author's comments with a common word from 9,956 heap pages to 1,037, and the count of four common words by an author with few items from 11.8 s to 0.14 s.
That index holds the author's id alone: PostgreSQL did not meet it with the words' index where both test the kind, so on that database a read of the author's first 1,001 matches took 9,578 heap pages with the kind before the author, against 998 without it.
Measure any other all-project count that is filtered, or whose reader sees few projects, before extending the 16 MB to it.
An unfiltered count for a reader of most projects reaches its cap early when its words are common and no condition narrows it, so it needs no higher budget.
The count runs after the BM25 read ends, or before it starts for a search by an author, so that one read transaction holds one of the two large bitmaps at a time.
A bitmap can take more memory than PostgreSQL's estimate, because its page table doubles as it grows: at most about 36 MiB where the estimate meets 16 MB.
For a reader who cannot see every project, the count tests the visible text of a generated status comment and not its stored text, which can name what the reader may not see.

[`work_mem`](https://www.postgresql.org/docs/18/runtime-config-resource.html#GUC-WORK-MEM) is a per-operation memory budget, not a hard allocation limit or a limit on a statement's total memory.
Hash operations use `work_mem` times `hash_mem_multiplier` (2 by default); pgvector's iterative HNSW scans use `work_mem` times `hnsw.scan_mem_multiplier` (1 by default), and `hnsw.max_scan_tuples` (20,000 by default) can end one first.
The count's matching-row cap does not bound the work of building its bitmap.

Search's meaning statements inline `q`, the one-row query-parameter CTE, and use a custom plan for each execution, so costing can see the bound project and inactive filters even after the connection caches the prepared statement.
A search by meaning at a past time takes the embedded texts nearest first, and tests whether an ask stood then only when it reaches one of its texts (`searchAsOfPostWindows`).
It also compares every embedded text of the kinds it searches, in one project or in all (`search_texts_nearest`): it orders by the distance plus 0, which no vector index can serve.
The walk of a vector index is approximate and can miss a text, and PostgreSQL would choose it wherever the estimated cost of the tests hides the difference between the walk and the sort.
A text whose distance is not a number, as that of a zero vector, is left out, as a vector index leaves it out.
The comparison is a function so that PostgreSQL plans it by itself and gives it up to two parallel workers: the search's own statement gets none, because it calls functions that no worker may run.
The function lowers the planner's costs of a worker, because the planner does not count that each vector is read from outside its row, which is most of the work.
Where the fill of `meaning_vectors` has left a kind (`meaning_vectors_kind_filled`), such a search first compares that kind by the half-precision vectors in the rows of `meaning_vectors` (`search_texts_copied`), and reads from `embeddings` only the few vectors whose exact distance can change the answer.
Half precision changes a distance by less than 0.00137, so the search reads the exact distance of a text only where that margin can change the answer: for the nearest items, whose order it decides, for the texts near the last one that it keeps, and for the texts near the lowest similarity of a result.
It looks at the texts in the order of their copies, at each of them once.
It goes on past the last text that it needs by twice that margin, because a text there can be nearer by its exact distance, and then stops.
The first comparison lists 6,000 texts of a kind, or 1,500 issues; where the reader needs more, the search lists every text of that kind by the copies.
A text whose copy is missing, stands in another project, is of another model or waits for its repair is compared by its vector in `embeddings`.
So is a text whose copy stands in a partition that was attached after the search took its snapshot, because that copy can be an old one.
So the answer is that of the exact comparison, whatever state the copies are in, and `DISPATCH_MEANING_VECTOR_ARMS` has no part in it.
`search_texts_copied` turns index scans off for itself: a bitmap scan reads the pages of a kind ahead, where an index scan waits for each.
Keep the `coalesce` around its distance: without it PostgreSQL works the distance out above the join, and the join's hash holds every vector.
A search by meaning at a past time with no status, author or `updated_since` ranks the texts by their words in a statement of its own (`searchAsOfWordsQuery`), which it sends while its query is embedded.
That statement alone runs with a `work_mem` of 64 MB (`SearchWordsMemory`): with less, the bitmap of the texts that hold a common word keeps whole pages, and PostgreSQL tests every text on them again.
The page's statement takes that ranking as a parameter, and builds an issue only when its own rank, or that of a text on it, can reach the page.
It reads the ranks of the issues from one `jsonb` object, because PostgreSQL expects one row from the ranked words and would compare each of them with each issue.
The ranking reads every matching document with its project, so for a document only its issue waits for the rank.
So the search holds its connection while it waits for the embedding, as a search of the present does.
Its transaction is `REPEATABLE READ`: with a snapshot for each statement, a write between the two would give an answer that was right at no moment.
Such a search shares its reads with a second connection when the pool has one that is free at once (`shareSearchReads`): the ranking of the documents, the nearest asks, and the nearest issues.
The second connection opens in the snapshot of the first, as the same reader, and each takes the next read that the other has not taken.
The connection that finds none left plans the page's statement while the other still reads, and runs it (`Pool.PlanTxStatement`).
Without a free connection the search reads on its own, with the same answer.
It waits at most 10 ms for one (`searchBesideWait`), because it holds a connection meanwhile, and searches that wait longer for each other's connections could stop every search of a full pool.
A search whose second connection cannot open its transaction reads on its own too, and logs a warning.
So does one that cannot export its snapshot: it begins its transaction again, and asks for no second connection.
The step `second_connection` of the search's record says which it was: `ok`, `timed_out` where none was free, or `failed` where the transaction did not open.
With a second connection the step `words_read` leaves out the ranking of the documents, which has no step of its own, so a shorter `words_read` there is no gain by itself.
A statement planned ahead holds its known arguments in its text, which PostgreSQL logs when the statement fails, so the arguments with the search's words come with the late ones (`searchTypedParams`).
So that text, and with it PostgreSQL's log, can hold the caller's login, the keys of the projects that the caller may read, the project that the search names and the time that it asks for, but none of the search's words.
A search by status, author or written time plans no statement ahead.
At most four searches by meaning run in a process at a time (`MeaningSearchLimit`), so they take at most four connections more.
A search that names only projects its reader may not see answers as one of a project that does not exist, before it runs any step of the search, so that its time tells nothing of the project.
The words of a long document stand outside its row, and PostgreSQL counts no cost for reading them there.
Where many documents hold the words of a search, the whole table therefore looks cheaper than the word index, and the search would read the words of every document.
So the read of the documents at a past time has one more condition (`searchAsOfPriceOfWords`), a `case` whose dear branch never runs, because no version has a number below zero, and which lets every row pass.
It stands there for its price alone: PostgreSQL counts it for each row of the whole table, but only for the rows that the word index finds.
Where nearly every document holds the words, or the search only leaves words out, PostgreSQL still takes the whole table.
Keep the words themselves a constant: from a sub-select PostgreSQL has no estimate of the matching documents, expects few, and looks each one up in `artifacts`.
A document whose text changed after the past time is matched by the text it held then before its issue is read at that time, because reading an issue at a past time costs more than matching a text.
The search joins these documents to the whole table of documents, not to one row at a time by its key as [other reads at a past time](/legion/dispatch/server/reads-at-a-past-time/) do, because some weeks back most documents have changed, and one pass over the table then costs less than a lookup for each.
It compares the author before it looks up the version that stood then, so the documents of other authors cost no such lookup.
A document version that stands without its search words ([backfills](/legion/dispatch/server/backfills/#the-search-words-of-document-versions)) is matched by words that the search makes from its text.
The search first reads the ids of these versions into an array, because PostgreSQL takes an array for a few rows: from the table's statistics it would expect as many as the files, which have no words either, and would read whole tables to join them.
The past-time keyword statement for comments and documents alone inlines `q` too unless the caller asked for `keywords_only`, so Query Insights lists it under another statement hash than the other past-time statement.
In a search of the present, a walk of a graph of `embeddings` that ends short of its limit while more rows match is replaced by an exact sort, so that it never gives fewer candidates than an exact read.
On the graphs of `meaning_vectors`, it makes that check for issues and asks, and keeps a short walk's rows for comments and documents.
A search at a past time needs no such check, because it walks no graph.
Its window arms look up each owner by primary key, so that the join does not compare every window with every owner.
Score a ranking change on runs against production with `scripts/search-measure/score_set.py` ([Measuring Dispatch search](https://github.com/cybermonklabs/legion/blob/main/scripts/search-measure/README.md)).
Compare the reads of two checkouts on a disposable corpus database, seeded or restored, with `packages/envoy/scripts/search-reads-compare.sh`.
The API test's synthetic corpus does not measure production scale.

### Ranking without pg_textsearch

A PostgreSQL that does not offer the extension `pg_textsearch`, as Aurora PostgreSQL does not, ranks the keyword half of a search with PostgreSQL's built-in text search.
[Dispatch's architecture record](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/ARCHITECTURE.md) says why the database alone decides the ranking, with no setting for it.
Dispatch refuses to start on a database that holds the extension while its server does not load the library, because every read and write of a table with a `bm25` index would fail there.
The built-in read ranks every match of the query's words with no cap, so a search with many matches can pass the statement's bound and answer `503 SEARCH_TIMEOUT`.
Keep the access rule inside the built-in read, before its limit, so that a row the reader may not read changes nothing in the answer.
PostgreSQL limits one vector to 1 MiB, so a document whose name and body together come near that limit is scored by its body alone.

### Moving a database to BM25

A database that ranks with the built-in text search moves to BM25 once its server loads `pg_textsearch`:

1. Install `pg_textsearch` on the server and add it to `shared_preload_libraries`.
   Below version 1.6.0, also set `pg_textsearch.compress_segments` to off.
   On Cloud SQL, which offers the extension on PostgreSQL 17 and 18, set the database flag `cloudsql.enable_pg_textsearch` to `on`.
   `gcloud sql instances patch --database-flags` replaces the whole list, so name every flag that the instance keeps.

2. Restart the server, then restart every process of Dispatch.
   The boot creates the extension.
   Where its login may not, the boot logs `CREATE EXTENSION pg_textsearch WITH SCHEMA public`, which an administrator runs in Dispatch's database before one more restart of every process.
   Where the server refuses the extension for another reason, such as a lock timeout, the boot's line `dispatch: keyword search ranks with PostgreSQL's built-in text search` gives the refusal as its `reason`: mend that, then restart Dispatch again.

3. The boot logs `dispatch: keyword search ranks with BM25`, and Dispatch builds the BM25 indexes.
   A BM25 index that no boot or migrate run built is built only by a process whose roles include `worker`, and whose boot found the extension or created it.
   Until every search index but `search_items_author` and the `search_items_project_kind_*` ones is built, an answer to a question that holds a word to search by carries `degraded: indexes_building`, unless its meaning half already marked it, and can miss the items of a kind whose index is missing, as in every other index build.
   Once every process from before the restart has stopped, search with `keywords_only` for a word that an item holds, not a stop word such as `the`, and wait until the answer carries no `degraded`.

With `pg_textsearch` below 1.7.0, a database that moved with items in it needs one [repack of `search_items`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#repacking-search_items-after-a-bm25-index-build) once its indexes are built.

Before you stop using BM25, agree it with the owner of every other database of the server that holds the extension, because these steps delete that application's BM25 indexes too.
To stop using BM25, stop Dispatch and run `DROP EXTENSION pg_textsearch CASCADE` in every database of the server that holds the extension, while the server still loads the library; where it no longer does, load it again first.
Then take the library out of `shared_preload_libraries`, or on Cloud SQL set `cloudsql.enable_pg_textsearch` to `off`, restart the server and start Dispatch.
On an instance that `gcp:Dispatch` made, that lasts only until the component's next apply of the instance, which sets the flag to `on` again.

### Search records

Use search records for query text and fallback diagnosis because the access log deliberately omits query text.
Records whose `pipeline_version` differs come from another build, embedder, embedded-text version, second embedding deployment, keep-warm setting, reranker, reranker timeout or `DISPATCH_RERANK_EVERY_SEARCH`.
Turning the reranker on or off changes it too; the header `Dispatch-Reranker` does not, so a search with it and one without it on one server record the same version.
A search that the reranker does not run for, because no reranker is set or the search did not ask, has no `rerank` step.
A search that asks and could be reranked but has no hits, or whose page starts after its last hit, makes no model call, and records its `rerank` step as `skipped`.
Once any project is private, the record of a search that names no project filter, a search from the page of a project or an issue among them, is listed only to whoever sees every project and to the one who made it, because the search ran over every project.
A restricted member gets no record of a search that names neither a project filter nor the project of a page, and of a search from the page of a project only their own, where they see that project.
For a person at their own sign-in, the one who made it is the person, whichever of their credentials sent the search.
A search with a Legion daemon's own token is the exception: the token acts for its project, so the daemon's session made the search, and not the person on the token.
For every other caller, whether or not its credential lists projects, it is only the session that searched, so an agent does not read what another agent of its person or its service searched.
For a delegated token, with which a daemon sends a request for a session, the session that searched is that session, not the daemon's, so the daemon does not read the words that the session searched for.
A record that holds no session, as each one that an earlier release stored, is such a caller's own only where the record's caller is the caller's own session, and a caller whose credential proves no session, such as a personal token or the shared agent token, has none of its own.
An issue-only search of one readable key reads that issue in its `keys` step, so its record has no `statement` step.
A full search for only such a key has the `shape` `references` and no `statement` step either: its step `keys` reads the project and the issue, its step `references` reads the list, and an answer with no issue to list for has the first alone.
Such a record is listed only to a reader who may see a project that the key can name, and from whom no other such project is hidden.
`OPEN21` can name `OPEN-21` and `OPEN2-1`, so to a reader who may not see `OPEN2` a total of 1 would tell that a private issue exists.
The rule holds for a reader's own searches too, because a reader can see fewer projects than when it searched.
The `project_count` of such a record also counts each project the key can name that the record does not list, and the rule on who sees a record (`searchRecordSeenSQL`) takes that part off again before it compares the count with the list.
Keep both parts, though they cancel out in one build: a build that does not judge such a record by its key judges it by the count alone, and without the addition it lists a private project's key to every full member.
Do not remove the addition alone: a search for `OPEN-1` that names eleven other projects would then count 11 against the ten it lists and the key's own, and a reader who may not see the eleventh would get its record.
Remove them only together, and only once no build without the rule by the key can serve or be rolled back to.
The stamp of the record's access keys (`dispatch_stamp_search_record`) takes the key's projects off the count as the rule does, and puts each of them that exists among the keys, so the row policy of search records gives such a record to the readers that the rule lists it to.
The policy also gives it to some readers that the rule leaves out: a restricted member who may see the key's project, for their own search, and, to a full member, the search of an agent that has worked in a project the reader may not see, which the policy judges only by the project of the agent's session when the record's keys were stamped (`maker_project_key`), and the rule by that project and by every project that the agent has worked in since.
That project is the one that the agent had when it searched, or, for a record that `20270101164657` or the key fill stamps, the one that it has at that stamp.
None of these shows anybody a record: the list of search records keeps the server's rule in its page and its count when it reads on the request role, and the policy is the second protection on top of it.
The stamp reads the projects when it stores the record, so a project that the key can name and that is made later is not among the keys: the rule then leaves the record out for a reader who may not see that project, and the policy still gives it, though that project had no issue when the search ran.
The projects of a key are read by `searchKeyForms` when the search counts them, and by `text.WrittenKeyProjectsSQL` from its words when the stamp stores the record's keys and when the rule reads it, so change the form of a key in both together, and the stamp in a migration of its own.
A record stored before such a change is judged by the new form until it is deleted, 90 days after its search, so its count can be wrong until then, and it keeps the keys of the old form unless a migration stamps it again, as `20270101164657` does for the records that the stamp before `20270101164656` left to a reader of every project.
In a record that a build from before the BM25 ranking stored, `broadened` marks a second search over the question's rarest words, whose steps are `rarest_words` and `broadened_statement`.
The `fallback_reason` `embed_timeout` also marks a search that ended its embedding at `searchEmbedBudget`, or to keep `searchEmbedWaitReserve` for the page statement.
`embed_cancelled` is the search's own end, as when a person types on or an answer run's deadline passes.
An interactive search whose wait for a meaning slot ran out has no `fallback_reason`; its `shape` is `keyword-busy`.
Where its keyword read found a page, its `degraded_cause` is `slots_busy`; a search refused with `SEARCH_BUSY` has the same shape and a null cause.
`degraded` and `degraded_cause` are null in every record stored before migration `20261223070200`, whatever its search answered.
Beside `meaning_partial`, `degraded_cause` is the first that applied of [its causes](#meaning-search-by-project).
`fallback_reason` `meaning_timeout` also marks a search that lost its database connection in its meaning half; where its keyword read then finds nothing, that search answers `500` and not `503`.
A `shape` that ends in `+vectors` marks a search whose meaning arms read `meaning_vectors`.
The step `cold_dropped` counts the walks of cold issue and ask graphs that the search never began because the time for them had ended; a reader gets the whole count, but only the pairs of its sample whose project they may see.
A `filtered_pass` step runs within the time of the search's other steps, so leave it out of a sum of them.
The parts of a `statement` step do not overlap and sum to at most its time: `statement_count`, `statement_page`, and with the vector arms on `statement_round_1` and `statement_round_2`.
`statement_count` is there only where the search sent a count of its own; the scan that counts its own rows does so inside `bm25_read`.
A search by an author counts before its keyword read, so its count's time is in `bm25_read` and it holds no `statement_count`; where an index that this needs is missing, it counts after the read, as any other search does.
`statement_page` is the page query and the reads that draw its hits, the plan binding check among them.
`statement_slowest_walk` and `statement_slowest_exact` are the slowest single reads of round 1; they overlap the other steps, so leave them out of a sum of them.
They are zero where no such read ran, and name no kind and no project, because a reader of the record may not be allowed to see the project.
`statement_round_1` leaves out what the helper connections do before the search joins them: while its own connection runs the keyword read, and while it waits for its embedding.
Their time stands in `statement_helpers`: its `helpers` give how many connections the search `asked` the pool for and how many `opened`, and its `us` is the sum of the times that those were held.
That sum can pass the search's own time, so leave the step out of a sum of steps.
The step `bm25_read` names its `path`: `one-wide`, `one-narrow` and `one-author` for the one keyword list, `wide`, `narrow` and `author` for a list of each kind, and `builtin` without pg_textsearch.
A keyword search holds the page too, and the count where it sent one; a keyword fallback's own `bm25_read`, `statement_count` and `statement_page` stand between the failed `statement` and `keyword_fallback`.
`SearchTrace` has no lock: a helper connection of the meaning queue leaves what it found on the queue, and only the search's own goroutine writes the record.
Replace invalid UTF-8 and NUL in recorded text because PostgreSQL text cannot store them.
Keep result text out of the record and bound its query text so a record stays within its storage budget.
When paging search records to a window's end, keep that end at least the search's duration plus `SearchRecordStoreTimeout` before the read, because records are inserted after answers.
Keep `searchRecordsWindowMax` small, because each page tests every record of its window.
Retry an opened-hit report that arrived before its search record under a new key so a stored `404` is not replayed.
An opened hit of a search record that the caller may not list gets the same `404 SEARCH_RECORD_NOT_FOUND` as an id that no record has, so neither a `403` nor a `409` tells the caller that such a search exists or what it found.
The hit's read also takes a search with no project filter, neither `project` nor `number_project`, when the caller is the session that made it, the person who made it at their own sign-in, or the personal token or service account that made it, though the list leaves that search out for a restricted member or while a private project is hidden from its maker, because its maker saw its answer; a search that read an issue key directly still has to name only projects the caller sees, and a search that named a project its maker may no longer see still gets the `404`.
The row policy of search records gives such a search to a restricted member, and to their agent for its own search and for one that it made for them, as the hit's read does, so their hit is still recorded once the policies hold requests; it does not give a service account its own such search while a project is hidden from it, so that service's hit then gets the `404`.
A record does not say which personal token made it, so another personal token of the same person can also record a hit on that search; each hit is still checked against what that token may read now.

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
Changes to the words that `PickRelatedTerms` picks for the near-copy check, to their weights, or to the scoring statement, require recalibrating `duplicateRefuseScore` and `duplicateNudgeScore`: both came from a replay of the history that `packages/envoy/scripts/near-copy-replay.sh` exports, and no test repeats it.
What that script and `packages/envoy/scripts/related-recall.sh` export is production data: it is written with mode 600 and never committed.
The lexemes of the project's own issue keys are left out of the scored terms so a spec is not refused for citing an issue it ruled out.
The check reads an item that the search items worker has not taken yet from the item's own text, so it names every issue committed before it while the worker lags or is stopped.
Plan its scoring statement for its values on every run: a prepared statement's generic plan knows neither the project nor how many terms were picked.
The check reads the creator's access in its own snapshot, so an issue of a project that they lost after the create was admitted is no candidate.
A keyed replay finds the issue in a stored `near_copy_check` note by the words before its key (`NearCopyCheckUnrecordedLead`), so a change of those words leaves the notes stored before it naming their issue to a caller who may no longer read it.

### The related-item check

The related-item check prefers open-issue owners in its own project's list because a filer can act on them; otherwise keyword search can rank an issue closed as a duplicate above the open issue it was closed into.

Near the edge of a time window, or after the write of an offer row failed, `other_project_offers` can differ from what the window's checks show, because offer rows and check rows are written separately and only check rows are retried.
The related-item and near-copy checks build the text whose terms they score with `search_document_text`, as the stored document vectors are now built, so that the two compare like with like.
Both weigh a word by the counts kept on `search_items` (`search_word_counts`), which follow a write when the search items worker takes it; a project that the counts' walk has not filled yet is counted live, which costs far more.
For a reader who does not see every row, a line of a status comment about an issue of a project that the reader does not see counts as a missing line, in the kept counts and in the live count alike: the count takes the status comment's words from its text without its hidden parts (`StatusCommentCountedSQL`), and the words that stand in for those parts count nowhere.
It reads the text again only for a status comment that holds a picked word and a word of a hidden project's key, or any picked word where a hidden project's key makes no word; the server and a reader who sees every row send the statements without this step.
It reads the keys of the projects that the reader does not see as the tables' owner, under the rule that resolves what a caller sees, because the row policies hide such a project from a request, and the count takes the keys as parameters.
That read exists only for the access rules, so its time counts in the request's access time; the count itself does not, since it runs for every reader and the keys only bound it.
While a project is on the list, the near-copy check and the related-item check count the words of a new text in `search_items` itself, each for at most half a second (`RelatedCountBound`), so a new issue, which runs both, waits for these counts for a second at most.
That count reads rows of this project alone, since the planner's statistics of `search_items` cover every project, and with them a row that the reader may not read would change the reader's answer.
It counts up to 3,001 items for each word, the title's words first and then the longest first, and last the items of the project, up to 30,001 (`relatedItemsCountMax`).
So a larger project weighs as one of 30,001 items: from there on a word is common once it is in more than 3,000 items, which is also the most that a check matches.
When that limit ends the count, each word that it reached keeps its count, and the project weighs as one of 30,001 items.
Such weights are too rough for a refusal, since the words of a template can weigh as much as the name that tells two of its issues apart.
So the near-copy check then refuses only a copy of an open issue with the same title and text lexemes, and it looks for that one first.
Where there is none, and the text has at least `duplicateMinTerms` scored terms and more lexemes than that, it scores the project's issues for at most half a second (`DuplicateCutScoreBound`), with the words that the count did not reach as common ones after the counted ones, and the closest issue is only named.
The related-item check leaves such words out, and takes three of them where it has no other word.
Send the match of the chosen words and the read of the counts unnamed, so that no run takes a generic plan: one does not know the project, and the other makes the vector of the chosen words again for each row of the checked item.
Both checks read the counts as the tables' owner, under `OwnerWeighsRelatedTerms`, which each route that runs either check declares, because no request may read `search_items` or the kept counts.
The change of role wraps the whole read on the check's own transaction, so the counts come from one snapshot and both statements stay unnamed; it takes only the words of the caller's text in a project that the caller reads, and answers only their counts and the project's number of items.
A term-statistics pass applies the queued changes where it can, because a count of every item again costs far more, so both must give the same counts.
Count every queued change that a term-statistics pass's snapshot sees before the pass moves `refreshed_at`, because the related-item check of a release before the kept word counts takes each older item of its own issue or document as counted and subtracts it.
The `missing` message remains beside `outcome` so older clients can still distinguish a check not made from a search that found nothing.
The check waits for the cross-project search only within the meaning stage's deadline, so that the wait costs no caller who still waits the own-project meaning result.
A write's check gives its meaning stage `relatedWriteSearchBudget`, counted with the near-copy check's time, so that a slow model service does not hold the write's response; past it the first stage to answer decides, and the meaning answer wins where both are there.
So the embedding starts as soon as the create's request is read, and a create that is refused after that still costs the call.
The `dispatch` command knows a meaning stage that ran out by the words `search_note` opens with, `meaning search did not answer within `, and then asks the related route once, so a change of those words ends that second check.
When the wait for the meaning stage or for the cross-project leg ends, the check reads that channel once more: Go picks at random between an answer and an ended wait that are ready together.
The wait for the keyword stage has no such second read.
With `DISPATCH_MEANING_VECTOR_ARMS` on, a check that had to leave out part of its meaning half answers by keywords with the reason `meaning_failed`, because its answer has no word for such a part; a cross-project search that had to is dropped as `read_failed`.

