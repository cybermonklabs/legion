-- 20261225062522_engine_timer_notices_dropped.up.sql — delete the queued notices of kinds this daemon
-- no longer has, and take the tick keys it no longer has off queued ticks: the outbox decodes strictly.
--
-- The way back puts nothing back; it only forgets this version. Stop the daemons first.
--
-- begin;
-- delete from schema_version where version=20261225062522;
-- commit;
delete from outbox where kind in ('notice', 'controller_notice')
  and payload->>'kind' in ('design-gate-overdue', 'tree-stalled');
update outbox set payload = payload - 'silent' - 'stalledMerges'
  where kind = 'controller_notice' and payload->>'kind' = 'tick'
    and (payload ? 'silent' or payload ? 'stalledMerges');
