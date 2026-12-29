-- 20261221001222_meaning_vectors_fill_progress_at.down.sql
--
-- Drops the trigger, its function and meaning_vectors_fill.progress_at. The server's builds before
-- and after the up file name no progress_at, so no image rollback is needed first; a reader of
-- progress_at outside the server finds the column gone.
--
-- Run it with `psql -v ON_ERROR_STOP=1 --single-transaction -f <file>`: the 5 s `lock_timeout` then
-- bounds its wait for meaning_vectors_fill's ACCESS EXCLUSIVE lock, so the fill's reads do not queue
-- behind it for longer than that; a wait past 5 s fails it, changing nothing, and it runs again once
-- the holder ends.
set local lock_timeout = '5s';
drop trigger if exists meaning_vectors_fill_progress on public.meaning_vectors_fill;
drop function if exists public.meaning_vectors_fill_progress();
alter table public.meaning_vectors_fill drop column if exists progress_at;
