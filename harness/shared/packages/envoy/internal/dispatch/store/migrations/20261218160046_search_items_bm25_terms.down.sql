-- 20261218160046_search_items_bm25_terms.down.sql
--
-- Drops the stored word counts, their fill's record, the two triggers that write them and the
-- functions only they use. Only the release that ships with them reads them, so roll the image back
-- past that release first. Dropping a trigger takes ACCESS EXCLUSIVE on search_items; lock_timeout
-- bounds the wait.
set local lock_timeout = '500ms';

drop table if exists public.search_items_bm25_terms_fill;
drop trigger if exists search_items_bm25_terms_insert on public.search_items;
drop trigger if exists search_items_bm25_terms_update on public.search_items;
drop function if exists public.search_items_bm25_terms_write();
drop table if exists public.search_items_bm25_terms;
drop function if exists public.search_items_bm25_terms_of(text);
drop function if exists public.search_items_bm25_min_bytes();
drop function if exists public.search_items_bm25_fieldnorm(integer);
drop function if exists public.search_items_bm25_fingerprint(regconfig);
