-- 20261205195710_pause_stop_pod.up.sql — the pod in which a project pause's stop stopped its role,
-- and the reason of the last notice a decline row queued for the controller.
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
-- It changes no outbox kind. Its release adds two outbox payload keys on issue_release rows:
-- readScope (record.IssueRelease.ReadScope), the scope of the workspace read the release made
-- before its teardown, which the teardown's line names; and readConfirmed
-- (record.IssueRelease.ReadConfirmed), true when explicit no-reader confirmation let the check
-- proceed rather than a read proving the workspace clean. Missing or false preserves existing
-- clean checks. Every other row it queues carries only keys the release before knows: the idle
-- release's read of every head of a pod a stop covers is a workspace check with launcher, allHeads
-- and podUid, as the release of a pod no claim owns already queued one.
--
-- idle_release_declines.told_reason is the reason of the last update-stalled notice the issue's
-- decline row queued for the project's controller (store's recordDecline): a Kept decline whose
-- role is the controller and that tells writes it, and NULL is a row that queued the controller no
-- such notice. The controller's told check compares it, not the row's reason, which is the result
-- of the last read: a launch's silent keep, or the idle release's, of a read that could not be made
-- moves that reason and tells nobody. Before this release the told check read a row whose role is
-- the controller as told of its reason, so the upgrade sets told_reason to the reason of each such
-- row that names a told pod (told_pod), but leaves NULL on such a row whose reason is
-- workspace_unread: under the release before, a silent failed read can have moved the row's reason
-- to workspace_unread while it told nobody, and the upgrade cannot tell that row from one whose
-- failed read the controller was told of. So the controller's next keep of that pod tells it,
-- whatever that read finds. Where that read fails too and the controller was told of the failed
-- read before, the notice is a duplicate, which costs the controller one turn; a missed notice of a
-- failed read would hide that notice's remedy from it, that repeating replace_pod will not make the
-- same read succeed. Every other row the upgrade finds reads NULL.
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
-- no pod_uid and no told_reason, and it decodes outbox rows strictly, so it refuses an
-- issue_release row that carries readScope or readConfirmed on every attempt and the issue's
-- lifecycle lane stalls behind it. So this way back takes both keys off each queued issue_release
-- row, which leaves the teardown in the shape the release before decodes, with no scope or
-- confirmation flag, drops the index and both columns and deletes this migration's schema_version
-- row, so the roll forward applies this file again: every stop row then names no pod, and the
-- daemon binds each to the issue's live pod at its first read, as it binds a row the upgrade found,
-- and each decline row's told_reason is set again as the upgrade sets it. Each statement runs
-- again with no error.
--
-- begin;
-- update outbox
-- set payload = payload - 'readScope' - 'readConfirmed'
-- where kind = 'issue_release' and (payload ? 'readScope' or payload ? 'readConfirmed');
-- drop index if exists project_pause_stops_stopped_pods;
-- alter table project_pause_stops drop column if exists pod_uid;
-- alter table idle_release_declines drop column if exists told_reason;
-- delete from schema_version where version = 20261205195710;
-- commit;
alter table project_pause_stops add column pod_uid text;

create index project_pause_stops_stopped_pods on project_pause_stops (issue, project, pod_uid)
  where ended_as = 'stopped';

alter table idle_release_declines add column told_reason text;

update idle_release_declines set told_reason = reason where role = 'controller' and told_pod is not null and reason <> 'workspace_unread';
