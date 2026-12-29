-- 20261228153529_admission_timer_notices_dropped.up.sql — delete every queued notice of a kind this daemon no
-- longer has, and take the tick keys it no longer has off each queued tick: the outbox decodes strictly. The
-- admission timers are gone: the architect's design-gate reminder (notice kind design-gate-overdue), the
-- stalled-tree notice to the controller (controller_notice kind tree-stalled), and the tick's lists of silent
-- workers (silent) and stalled merges (stalledMerges). Each was a reminder, so nothing is owed in its place: the
-- pass a fact causes starts a missing agent, and a live agent asks for its own work.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends this header, its
-- last paragraph (migrations.WayBack). It deletes this migration's version row, so a roll forward runs this file
-- again. The rows this deleted and the lists it took off queued ticks do not come back. Each statement runs again
-- with no error.
--
-- begin;
-- delete from schema_version where version = 20261228153529;
-- commit;
delete from outbox where kind in ('notice', 'controller_notice')
  and payload->>'kind' in ('design-gate-overdue', 'tree-stalled');

update outbox set payload = payload - 'silent' - 'stalledMerges'
  where kind = 'controller_notice' and payload->>'kind' = 'tick'
    and (payload ? 'silent' or payload ? 'stalledMerges');
