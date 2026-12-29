-- Drops the BM25 word counts of migration 20261213152844: the table search_items_bm25_counts, the
-- record of its fill search_items_bm25_fill, the two triggers on search_items that wrote the
-- counts, and the functions only they and the planned reader used. Nothing reads the counts: the
-- read that was to score from them (cybermonklabs/legion#9413) is closed, and the read scores each
-- candidate from its text or from its scan (api/search_bm25.go). Every write of a long search item
-- paid to tokenize its text for a table nobody reads.
--
-- search_items_bm25_config stays: the index builder resolves the configuration through it for
-- every build of a bm25 index (store.searchBM25ConfigLiteralSQL).
--
-- The fill's record goes first. An older build's fill batch holds that record's row FOR UPDATE, and
-- dropping it waits for that batch alone, before this transaction takes any lock on search_items.
--
-- Dropping a trigger takes ACCESS EXCLUSIVE on search_items (RemoveTriggerById), and so does
-- dropping the counts table, whose foreign key keeps its action triggers there. That waits for
-- every open reader and writer of search_items, each search of the present included, and new ones
-- queue behind it while it waits. lock_timeout bounds that wait, and so the stall each attempt can
-- give the searches behind it, to 500 ms; the runner then pauses and tries again within its
-- three-minute budget (pgmigrate.LockTimeoutRetryBudget). A boot whose budget runs out exits, and
-- the next start tries again while the older processes go on serving. The table's other locks are
-- brief, and a search holds its reader's lock for its own transaction: on production on 2026-12-17
-- the searches of real callers ran 3.7 s at the median, at 0.115 a second.
set local lock_timeout = '500ms';

-- Derived data no build reads; the older build's fill stops on its absence.
-- squawk-ignore ban-drop-table
drop table if exists search_items_bm25_fill;
drop trigger if exists search_items_bm25_counts_insert on search_items;
drop trigger if exists search_items_bm25_counts_update on search_items;
-- Called only by the two triggers dropped above.
-- squawk-ignore ban-drop-function
drop function if exists search_items_bm25_counts_write();

-- An older build's process that still runs its fill during a roll reads the dropped record when it
-- next asks whether the fill is done, and that build's store wraps the missing table in its stop
-- sentinel (ErrBM25CountsFillGone of that build): the fill logs one line and stops for good. Its
-- worker, scorer and index builder use none of what is dropped. No search of either build reads it.
-- Derived data no build reads: 2,410 MB on production on 2026-12-17.
-- squawk-ignore ban-drop-table
drop table if exists search_items_bm25_counts;
-- Used only to write the counts dropped above.
-- squawk-ignore ban-drop-function
drop function if exists search_items_bm25_chunks(text);
-- Used only to stamp the counts dropped above.
-- squawk-ignore ban-drop-function
drop function if exists search_items_bm25_fingerprint(regconfig);
-- Used only by the dropped triggers' condition.
-- squawk-ignore ban-drop-function
drop function if exists search_items_bm25_min_bytes();
-- Used only by the closed reader and a test, never by the scorer.
-- squawk-ignore ban-drop-function
drop function if exists search_items_bm25_index_matches(text);
-- Called only by search_items_bm25_index_matches, dropped above.
-- squawk-ignore ban-drop-function
drop function if exists search_items_bm25_read_config();
