-- 20261218151056_search_condition_words.up.sql
--
-- search_condition_words(condition, most, budget) answers the kind and ctid of the first `most`
-- rows of search_items that meet `condition`, a tsquery of a condition's words: the scan of a
-- condition's words that the BM25 read's condition-first gate counts
-- (api.searchBM25ConditionCandidates). It is a function, not a scan in the read's text, for its
-- settings and its budget:
--
-- - The read turns sequential and bitmap scans off (api.searchBM25PlanSettings), so both count one
--   disabled plan node there and the planner chose between them by cost. Where many rows hold the
--   words, it chose the sequential scan, which tests each row's stored vector: on production on
--   2026-12-18 that took 0.80 s to count 50,001 rows. Here sequential scans are off and bitmap scans
--   on, so the scan reads the GIN index search_items_search.
-- - work_mem 16MB keeps the bitmap exact. At the server's 4 MB, a bitmap of a condition whose words
--   many rows hold went lossy and the recheck tested each row's stored vector anyway (0.72 s to
--   count 50,001 rows); at 16 MB the same count took 86-109 ms. PostgreSQL 18 holds a bitmap exact
--   while its estimate of 64 bytes a heap page fits work_mem, so 16 MB keeps about 262,000 pages
--   exact, and search_items had 155,902.
-- - The scan reads one heap page for each page that holds a matching row. Warm, the 11 searches of
--   the words read took at most 148 ms to count 100,001 rows; cold, each page is a read of storage,
--   and at 0.687 ms a read the same counts would take 3.3 to 36.8 s. So the function stops once
--   `budget` has passed, checked every 256 rows, and answers one more row with no kind and no ctid,
--   which marks the count incomplete: the read's gate then fails and the read takes its ordered
--   scans (api.searchBM25ConditionGate).
--
-- PostgreSQL never inlines a function that sets a setting, nor one in PL/pgSQL: it plans the
-- function's statement on its own under these settings, and restores each when the function
-- returns, so no other statement of the read, and no later statement of the search, runs under
-- them. search_path is pg_catalog, and the table is named with its schema, so no object of another
-- schema stands in for either.
--
-- `create function` changes no row and takes no lock on search_items stronger than ACCESS SHARE,
-- which the validator of the function's body takes, and no build that serves while a release rolls
-- calls it but the one that ships with it.
create function public.search_condition_words(condition tsquery, most integer, budget interval)
returns table (kind text, item tid)
language plpgsql stable
set enable_seqscan = off
set enable_bitmapscan = on
set work_mem = '16MB'
set search_path = pg_catalog
as $$
declare
  stop timestamptz := clock_timestamp() + budget;
  seen integer := 0;
begin
  for kind, item in select s.kind, s.ctid from public.search_items s where s.search @@ condition limit most loop
    return next;
    seen := seen + 1;
    if seen % 256 = 0 and clock_timestamp() > stop then
      kind := null;
      item := null;
      return next;
      return;
    end if;
  end loop;
end $$;
