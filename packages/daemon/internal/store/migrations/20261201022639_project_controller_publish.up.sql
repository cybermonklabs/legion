-- Allow project_controller_publish and keep at most one pending publication per project.
-- Existing outbox rows and controller records keep their shape. Migrate before running the
-- new daemon. Dispatch may deploy later: a missing route leaves the publication queued.
--
-- On rollback or a switch to dispatch_token_file, stop all publishers for the affected
-- project. If Dispatch still serves the route, clear the published controller with its
-- authorized PUT and confirm GET returns a null session before restarting the project.
-- The older daemon cannot maintain that registration. It ignores the unknown outbox kind.
-- The additive schema can stay unless the rollback restores or reruns an older
-- outbox_kind_check. To discard one project's pending publication, delete only its
-- project_controller_publish row, whose issue column is its bare project key. Before restoring
-- or rerunning an older outbox_kind_check, delete all such rows, drop
-- outbox_project_controller_publish_project_unique and delete this version's row
-- (docs/kubernetes.md, "Rolling back or recovering controller publication"). A broker-enabled
-- boot queues the current controller again, even if the project had no pending row.

alter table outbox drop constraint outbox_kind_check;
alter table outbox add constraint outbox_kind_check check (kind in (
  'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
  'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
  'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
  'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
  'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
  'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
  'state_change', 'state_admission', 'state_boot', 'retro_bound', 'project_controller_publish'));

create unique index outbox_project_controller_publish_project_unique
  on outbox (issue) where kind = 'project_controller_publish';
