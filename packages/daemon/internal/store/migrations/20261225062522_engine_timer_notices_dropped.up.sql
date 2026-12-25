-- 20261225062522_engine_timer_notices_dropped.up.sql — remove the queued notices of the timers the
-- daemon no longer runs on its own.
--
-- The daemon no longer reminds an architect of an overdue design gate (`design-gate-overdue`), no
-- longer tells the controller of a stalled tree (`tree-stalled`), and its tick no longer lists
-- silent workers (`silent`) or overdue merges (`stalledMerges`). Delete the queued notices of both
-- kinds and take both keys off each queued tick, rather than leave rows this daemon cannot decode.
--
-- The way back puts nothing back: each told of a quiet stretch that has passed, and the release
-- before reads a tick without either key. It only forgets this version, so the release before's
-- schema holds again. Stop the daemons first.
--
-- begin;
-- delete from schema_version where version=20261225062522;
-- commit;
delete from outbox where kind in ('notice', 'controller_notice')
  and payload->>'kind' in ('design-gate-overdue', 'tree-stalled');
update outbox set payload = payload - 'silent' - 'stalledMerges'
  where kind = 'controller_notice' and payload->>'kind' = 'tick'
    and (payload ? 'silent' or payload ? 'stalledMerges');
