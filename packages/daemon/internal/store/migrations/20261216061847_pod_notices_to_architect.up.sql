-- 20261216061847_pod_notices_to_architect.up.sql — the daemon tells the issue's architect, and not
-- the project's controller, of a pod an update round holds or keeps and of a pod no path can read,
-- and the issue's architect confirms the release of its own issue's pod.
--
-- workspace_no_reader_observations.controller_outbox_id takes null: the observation of a pod no path
-- can read queues the owning architect's workspace-no-reader notice alone (store's recordNoReader),
-- so a new observation names no controller row. An observation an earlier release wrote keeps the
-- controller's row it names, and the daemon still records how that row ends (store's
-- EndNoReaderNoticeTx).
--
-- The daemon queues the architect's notices of kind update-stalled and pod-wait-held (outbox rows of
-- kind notice), where an earlier release queued controller notices of those kinds (internal/daemon's
-- tellUpdateStalled, recordPodKept and tellWaitOnce, the release of a pod no claim owns,
-- releaseUnownedPod, and the fence of a start that waits on its pod, podlessWaitNotice). The
-- controller rows an earlier release queued still decode. The keep of a held pod that a waiting
-- launch needs keeps its decline row's role, controller, as the mark that its notice was queued, so
-- this migration changes no decline row.
--
-- workspace_release_confirmations.caller_kind takes architect: the issue's architect confirms the
-- release of its own issue's pod with its session, as the controller does, and gives the person's
-- word as its source. The two checks that name the caller kinds are written again with architect
-- added, under the names they have.
--
-- The release before decodes an outbox payload strictly and refuses an architect's notice of either
-- kind at every attempt. It reads the marks this release writes when it queues such a notice
-- (claims.update_told_at, the keep's decline row of role controller, and the hold that the release
-- of a pod no claim owns records) as the marks of a controller notice it queued, so it does not tell
-- those holds again. So the way back makes each unsent architect's notice of either kind a controller
-- notice of the same kind, which the release before decodes and publishes to the controller. The
-- payload stays the same, less the architect's delivery records (resend_of, resends) and less the role
-- of an update-stalled notice, which the release before does not write on its controller notices. A
-- start that waits on its pod keeps the mark of its notice in its last error, with the words of the
-- recipient. The way back writes this release's words there as the words of the release before, so
-- that release reads the wait as told and does not tell the controller a second time. The walk keeps
-- its marks of a held wait in the daemon's memory, so the release before tells those waits again
-- when it starts, as it does at each start: the controller can then read such a wait two times.
--
-- It reads each observation's controller_outbox_id as the id of an outbox row, fails on null, and
-- serves that id to the plugins, whose schema takes only a positive id. So the way back gives each
-- observation that names no controller row a new id from the outbox's own sequence, which no outbox
-- row has or gets, with an outcome that says why, and then sets not null again. The release before
-- refuses a caller kind of architect, so the way back writes each architect's confirmation as the
-- controller's, with the architect's session, which the release before shows as the controller's
-- confirmation, and writes the two checks again as 20261207034849 wrote them. Run the way back, the
-- last paragraph of this header (migrations.WayBack), with every project's daemon on the database
-- stopped and before the earlier image is pinned, through PGPASSFILE=<pgpass file>
-- psql '<postgres_url>' -X -v ON_ERROR_STOP=1. Each statement runs again with no error.
--
-- begin;
-- update outbox set kind = 'controller_notice', payload = payload - case when payload->>'kind' = 'update-stalled' then '{role,resend_of,resends}'::text[] else '{resend_of,resends}'::text[] end where kind = 'notice' and payload->>'kind' in ('update-stalled', 'pod-wait-held');
-- update outbox set last_error = 'the start waits for its issue''s pod: the controller is told: ' || substr(last_error, length('the start waits for its issue''s pod: the issue''s architect is told: ') + 1) where kind = 'supervise' and starts_with(last_error, 'the start waits for its issue''s pod: the issue''s architect is told: ');
-- update workspace_no_reader_observations set controller_outbox_id = nextval(pg_get_serial_sequence('outbox', 'id')), controller_outcome = 'not queued: the daemon told the architect alone' where controller_outbox_id is null;
-- alter table workspace_no_reader_observations alter column controller_outbox_id set not null;
-- update workspace_release_confirmations set caller_kind = 'controller' where caller_kind = 'architect';
-- alter table workspace_release_confirmations drop constraint if exists workspace_release_confirmations_caller_kind_check;
-- alter table workspace_release_confirmations add constraint workspace_release_confirmations_caller_kind_check check (caller_kind in ('operator', 'controller'));
-- alter table workspace_release_confirmations drop constraint if exists workspace_release_confirmations_check1;
-- alter table workspace_release_confirmations add constraint workspace_release_confirmations_check1 check (caller_kind = 'controller' or caller_session = '');
-- delete from schema_version where version = 20261216061847;
-- commit;
alter table workspace_no_reader_observations alter column controller_outbox_id drop not null;

alter table workspace_release_confirmations drop constraint workspace_release_confirmations_caller_kind_check;
alter table workspace_release_confirmations add constraint workspace_release_confirmations_caller_kind_check
  check (caller_kind in ('operator', 'controller', 'architect'));
alter table workspace_release_confirmations drop constraint workspace_release_confirmations_check1;
alter table workspace_release_confirmations add constraint workspace_release_confirmations_check1
  check (caller_kind in ('controller', 'architect') or caller_session = '');
