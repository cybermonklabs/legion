-- 20261205195710_pause_stop_pod.up.sql — the pod in which a project pause's stop stopped its role.
--
-- project_pause_stops.pod_uid is the uid of the pod in which the stop stopped the role, on a row
-- that ended `stopped` (store.RecordPauseStoppedTx, from supervise.PauseStop.PodUID): the pod of
-- the role's process, else the pod its launch waited on, else the issue's live pod as the runtime
-- read it at the stop. NULL names no pod: a row written before this release, or a stop whose pod
-- was not known. The daemon binds such a row to the issue's live pod at its first read of it
-- (store.Store.BindPauseStopPods), and '' is a row so bound while the issue had no pod. A stop
-- covers the pod it names until that pod goes, and a row that names no pod covers whatever pod
-- the issue has until it is bound (pods.PauseStopPods), so the daemon removes such a pod only after
-- a read of every head of its disk finds nothing that origin lacks. The partial index serves the
-- reads of an issue's stopped rows with their pods (store.Store.PauseStopPodsOf, the idle view)
-- and the binding of the rows among them that name no pod. Every row the upgrade finds reads NULL.
-- It changes no outbox kind and adds no outbox payload key.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack). Run it with every project's daemon on that
-- database stopped, in a rollback to a release that does not hold this migration, before the way
-- back of every migration below it, since the ways back of a rollback run newest first. Which ways
-- back run depends on the release the rollback goes to:
-- git ls-tree --name-only <tag> packages/daemon/internal/store/migrations, with <tag> that
-- release's tag, lists the migrations it holds, to compare with the versions the store recorded
-- (select version from schema_version order by version desc). A rollback runs the way back of each
-- migration above 20261201223437_done_by_checks that the store recorded and that release does not
-- hold, newest first, then block A of 20261201223437_done_by_checks for each project, and its
-- block B only where that release does not hold 20261201223437 either. The release before reads
-- no pod_uid, so this way back drops the index and the column and deletes this migration's
-- schema_version row, so the roll forward applies this file again: every stop row then names no
-- pod, and the daemon binds each to the issue's live pod at its first read, as it binds a row the
-- upgrade found. Each statement runs again with no error.
--
-- begin;
-- drop index if exists project_pause_stops_stopped_pods;
-- alter table project_pause_stops drop column if exists pod_uid;
-- delete from schema_version where version = 20261205195710;
-- commit;
alter table project_pause_stops add column pod_uid text;

create index project_pause_stops_stopped_pods on project_pause_stops (issue, project, pod_uid)
  where ended_as = 'stopped';
