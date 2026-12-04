-- 20261203194600_status_count_owners.up.sql records the outbox row that owns a
-- counted status, the row on which a provisional gate mark depends, and the later
-- caller's decision when a dropped request is still in flight.
-- It is the newest migration, above 20261203194500_retention_end and main's
-- 20261203085337_phase_step_key. Its recorded version remains the highest on rollback.
-- A rollback leaves these columns, the partial index and this version in place.
-- The no-tree way back restores counts owned by queued option rows where Dispatch's last status is known.
-- It removes the project's provisional gate marks and clears the owners before deleting those rows.
-- The old daemon does not name the columns, and its inserts take the defaults.
-- The per-project way back of 20261122154645_issue_facts starts with this same SQL.
--
-- -- Restore the counted statuses owned by queued option rows before deleting those rows.
-- update issues i set status = i.dispatch_status
--   from outbox o where o.id = i.status_owner and i.project = '<PROJECT>'
--     and split_part(o.issue, '-', 1) = '<PROJECT>' and o.kind = 'dispatch_status'
--     and o.payload ?| array['includeChildren', 'unlinkChildren', 'includeParent']
--     and i.dispatch_status <> ''
--     and i.status is distinct from i.dispatch_status;
-- -- Take back provisional gate marks, leaving permanent gate marks.
-- update issues set holds_gate = holds_gate and gate_mark_owner is null,
--     gate_mark_owner = null, status_owner = null, status_unlink = false
--   where project = '<PROJECT>' and (gate_mark_owner is not null or status_owner is not null);
-- update issues set status_replay = null where project = '<PROJECT>' and status_replay is not null;
-- update outbox set attempt_body = null, attempt_number = null
--   where split_part(issue, '-', 1) = '<PROJECT>' and kind = 'dispatch_status'
--     and not (payload ?| array['includeChildren', 'unlinkChildren', 'includeParent'])
--     and attempt_body is not null;
-- delete from outbox where split_part(issue, '-', 1) = '<PROJECT>' and kind = 'dispatch_status'
--   and payload ?| array['includeChildren', 'unlinkChildren', 'includeParent'];
alter table issues
  add column status_owner bigint,
  add column status_unlink boolean not null default false,
  add column gate_mark_owner bigint,
  add column status_replay jsonb;

create index issues_gate_mark_owner on issues (gate_mark_owner) where gate_mark_owner is not null;
