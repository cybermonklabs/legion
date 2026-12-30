-- 20261221001222_meaning_vectors_fill_progress_at.up.sql
--
-- meaning_vectors_fill.progress_at is the database's time of the meaning vector fill's last
-- change: the last statement that moved its cursor (kind, id), finished it (done), or paused or
-- resumed it (paused). A reader that must know whether the fill has moved since a given time reads
-- it, as a resume does that measures the database's load over a past hour and must not count the
-- fill's own load in it.
--
-- The trigger meaning_vectors_fill_progress sets it, before each update that changes one of those
-- four columns, to clock_timestamp(), a time inside that statement. So every writer of the row
-- moves it with no change of its own: meaning_vectors_fill_batch, an operator's UPDATE, and any
-- command or release that writes the row. An update that changes none of the four leaves it as it
-- was: backup_ref or requires_backup alone, a pause of a paused fill, and an update that writes a
-- column with the value it holds.
--
-- The column is added with the default now(), which is stable, so PostgreSQL evaluates it once and
-- adds the column without rewriting the row. The update then sets the existing row's value to
-- clock_timestamp() under the ACCESS EXCLUSIVE lock the column's addition holds: every earlier
-- change of the row committed before that lock was granted, so the value is no earlier than the
-- fill's last change, and every change after this migration commits sets it again. The default is
-- then clock_timestamp(), so a row inserted later takes the time of its insert, as the trigger
-- gives an update, and not its transaction's start.
--
-- Locks: `alter table` takes ACCESS EXCLUSIVE on meaning_vectors_fill, the update ROW EXCLUSIVE,
-- and `create trigger` SHARE ROW EXCLUSIVE; this migration locks no other existing table. Only the
-- server's fill and its index passes read or write that one-row table, each in a short statement,
-- and no request does. The 500 ms `lock_timeout`, shorter than `deadlock_timeout`, bounds the
-- migration's wait for each lock, and so how long a statement queued behind that wait waits; once
-- granted, the lock lasts for these statements on one row and the migration's commit. The runner
-- tries the migration again after a timeout.
--
-- The build before reads and writes the table by naming its columns, and meaning_vectors_fill_batch
-- reads the row into a %rowtype variable, which PL/pgSQL fits to the row type as it stands at each
-- call, so that build rolls beside this one and its writes move progress_at too.
--
-- Rollback: 20261221001222_meaning_vectors_fill_progress_at.down.sql drops the trigger, its
-- function and the column.
set local lock_timeout = '500ms';

alter table public.meaning_vectors_fill
  add column progress_at timestamptz not null default now();

update public.meaning_vectors_fill set progress_at = clock_timestamp();

alter table public.meaning_vectors_fill
  alter column progress_at set default clock_timestamp();

create function public.meaning_vectors_fill_progress() returns trigger
language plpgsql as $$
begin
  new.progress_at := clock_timestamp();
  return new;
end;
$$;

create trigger meaning_vectors_fill_progress
  before update on public.meaning_vectors_fill
  for each row
  when ((old.kind, old.id, old.done, old.paused) is distinct from (new.kind, new.id, new.done, new.paused))
  execute function public.meaning_vectors_fill_progress();
