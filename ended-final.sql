-- #17925's migration as it was at 017e4127 is recorded in the prepared copies. This puts its final text in its place: the one function that differs, its closed right, and the record.
-- A copy with any other recorded text is left alone, so the program's own migrations refuse it.
begin;
do $own$ begin if not exists (select from public.schema_migrations where version = 20261230191500 and checksum = 'aa44ef0abe33edc2573f0886265b416ab78e212d9d057bfb9c33c142913e6e9b') then raise exception 'the recorded text is another one'; end if; end $own$;
create or replace function public.search_text_versions_inserted() returns trigger
language plpgsql
set search_path = pg_catalog
as $$
declare
  beside record;
begin
  perform set_config('lock_timeout',
    (greatest(1, floor(extract(epoch from current_setting('deadlock_timeout')::interval) * 250))::bigint)::text, true);
  select * into beside from public.search_text_versions_beside(new.kind, new.id, new.event_seq, new.started_at);
  if beside.stored then
    return new;
  end if;
  new.ended_at := beside.ends_at;
  for at in 1 .. coalesce(cardinality(beside.ended_seqs), 0) loop
    execute 'update public.search_text_versions v set ended_at = $1
              where v.kind = $2 and v.id = $3 and v.event_seq = $4 and v.started_at = $5'
      using new.started_at, new.kind, new.id, beside.ended_seqs[at], beside.ended_starts[at];
  end loop;
  return new;
end
$$;
revoke execute on function public.search_text_versions_inserted() from public;
update public.schema_migrations set checksum = '1f376159458dceb6f835bd4c28fc9cf8d79fd0ab9a2d39b5cf04751c19479df6', applied_checksum = '1f376159458dceb6f835bd4c28fc9cf8d79fd0ab9a2d39b5cf04751c19479df6' where version = 20261230191500;
commit;
