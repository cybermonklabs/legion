-- replaces: 20261127133240_delivery_changes_drain_at.up.sql sha256:5215100d27c09b0a74bddfb0df0cda44883f718b80b8a7e731668f1171d6d5e0
-- replaces: 20261127133240_delivery_changes_drain_at.up.sql sha256:439899a6be6050085d0fd9390a75892df252a5b86d1ef9ce0a44458a6b7f31fb
-- replaces: 20261127133240_delivery_changes_drain_at.up.sql sha256:2dde777a3166f590b3882da6142b221b766a0ad8b97198e1bb48f42a49e28a48
create or replace function delivery_changes_drain(p_batch integer) returns bigint language plpgsql as $$
declare
  moved bigint;
begin
  if not exists (select 1 from delivery_changes_pending) then
    return 0;
  end if;
  perform pg_advisory_xact_lock(6900, 0);
  with taken as (
    delete from delivery_changes_pending
    where id in (select id from delivery_changes_pending order by id limit p_batch)
    returning id, kind, run_kind, repo, ref, t_old, t_new
  )
  insert into delivery_changes (kind, run_kind, repo, ref, t_old, t_new)
  select kind, run_kind, repo, ref, t_old, t_new from taken order by id;
  get diagnostics moved = row_count;
  if moved > 0 then
    perform pg_notify('delivery_changes', '');
  end if;
  return moved;
end $$;
