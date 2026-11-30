-- 20261129041016_drop_merge_holds.up.sql — the end of the project merge holds
-- (dispatch://INFRA-6534 R15).
--
-- The merge holds were one Dispatch document of each project, merge-holds-md, which the controller
-- wrote and which the architect read before each sign_off and the merger before each merge. At
-- each change of the document the daemon told the architect of each issue in accepting by a notice
-- of the kind merge-holds-changed, and the merger of each issue in merging by an outbox row of the
-- kind merge_holds_changed (20261126110259_merge_holds_changed). This release reads the document
-- no more, and its daemon decodes neither row: record.DecodeOutboxPayload knows no kind
-- merge_holds_changed, and validNoticeKind no notice merge-holds-changed, so a row left queued
-- would fail at every attempt and hold its lane. The migration deletes both. Each deleted row is a
-- telling of a change of a document that no role of this release reads.
--
-- The outbox's kind check is one list, so it is rewritten whole naming every kind: the list of
-- 20261126164240_run_retros.up.sql, its thirty-seven kinds in its order, with merge_holds_changed
-- taken out, thirty-six in all. Its version stands above that list's, and so above every list
-- that names merge_holds_changed (20261126110259 and 20261126163320), so on any database this list
-- is the last word: Migrate applies every unrecorded migration in version order, and a list at a
-- lower version that this one did not stand above would admit the kind again. This list must name
-- every other kind of that list, the three state kinds and retro_bound among them, because a
-- database main's release migrated can hold a pending row of each of those kinds when this
-- migration is applied over it, and a list without the kind would fail its ADD CONSTRAINT on that
-- row (SQLSTATE 23514), and Migrate with it. The deletes run before the check is written, so the
-- check finds no row of the kind it leaves out.
--
-- The list also names retention_end, the kind dispatch://INFRA-4730's 20261122154645 adds, thirty-seven
-- kinds in all: a database a build of this branch migrated before this merge can hold a pending
-- retention_end row when it first applies this migration, and a list without it would fail the
-- upgrade on that row (SQLSTATE 23514). A database main migrated already recorded this version and
-- does not run it again; 20261130080806_outbox_kinds_after_the_merge_holds writes this same list
-- last above 20261129140936_pull_request_conflict_notice on every database.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with every daemon of the database stopped and before the
-- release before starts, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v
-- ON_ERROR_STOP=1 (docs/kubernetes.md, "Reaching the daemon's database by hand"). It writes the
-- kind check again as 20261126164240 wrote it, with merge_holds_changed, because the release before
-- queues a row of that kind at each change of a project's merge holds document, and a check without
-- it would refuse that row and fail the transaction that applies the document's event. It deletes
-- this migration's version row, so the roll-forward's Migrate runs this file again, which deletes
-- the rows the release before queued in the meantime and writes this list again. The release before
-- decodes every kind this release queues, so the way back deletes no row. What the way back costs is
-- each telling the deletes above took: after the rollback, no architect and no merger is told of a
-- change of the merge holds document made before it, and each reads the document again only at its
-- next sign-off or merge. The outbox holds the rows of every project that shares the database, so
-- every daemon of one database moves back, and forward, together.
--
-- begin;
-- alter table outbox drop constraint if exists outbox_kind_check;
-- alter table outbox add constraint outbox_kind_check check (kind in (
--   'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
--   'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
--   'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
--   'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
--   'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
--   'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
--   'merge_holds_changed', 'state_change', 'state_admission', 'state_boot', 'retro_bound'));
-- delete from schema_version where version = 20261129041016;
-- commit;
delete from outbox where kind = 'merge_holds_changed';
delete from outbox where kind = 'notice' and payload->>'kind' = 'merge-holds-changed';

alter table outbox drop constraint if exists outbox_kind_check;
alter table outbox add constraint outbox_kind_check check (kind in (
  'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
  'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
  'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
  'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
  'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
  'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
  'retention_end', 'state_change', 'state_admission', 'state_boot', 'retro_bound'));
