-- 20261223101322_drop_worker_silent_notices.up.sql — remove queued notices of silent workers.
--
-- The daemon no longer sends a task or notifies an architect when a phase worker goes silent,
-- and no longer tells an architect of a worker's long background work: the silence sweep that
-- wrote `worker-silent` and `worker-background-stalled` is gone, as is the working-copy adoption
-- hold that also wrote the second. Delete the queued notices of both kinds an older daemon left
-- rather than leave rows this daemon cannot decode.
--
-- The way back puts no deleted notice back: each told of a silence or a background stretch that
-- has passed. It only forgets this version, so the release before's schema holds again. Stop the
-- daemons first.
--
-- begin;
-- delete from schema_version where version=20261223101322;
-- commit;
delete from outbox where kind in ('notice', 'controller_notice')
  and payload->>'kind' in ('worker-silent', 'worker-background-stalled');
