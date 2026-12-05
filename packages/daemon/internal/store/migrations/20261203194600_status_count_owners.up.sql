-- 20261203194600_status_count_owners.up.sql records the outbox row that owns a
-- counted status, the row on which a provisional gate mark depends, and the later
-- caller's decision while an earlier request may still write to Dispatch.
-- It follows 20261203194500_retention_end and precedes the four task migrations
-- ending at 20261204000300_delivery_branch. It remains recorded on rollback.
-- A rollback leaves these columns, the partial index and this version in place.
-- The no-tree way back restores counts owned by queued option rows or dependent phase writes
-- where Dispatch's last status is known. It removes provisional gate marks and clears the owners.
-- The old daemon does not name the columns, and its inserts take the defaults.
-- The per-project way back of 20261122154645_issue_facts starts with this same SQL.
--
-- -- Remove phase writes whose return is being deleted, then restore counts still owned by either.
-- with option_rows as (
--   select id, issue, payload from outbox where split_part(issue, '-', 1) = '<PROJECT>' and kind = 'dispatch_status'
--     and payload ?| array['includeChildren', 'unlinkChildren', 'includeParent']
-- ), dependent_phases as (
--   delete from outbox p using option_rows o
--     where p.kind = 'dispatch_status' and (p.issue = o.issue
--       or (o.payload->>'includeParent' = 'true'
--         and o.payload->'moved' @> jsonb_build_array(jsonb_build_object('issue', p.issue))))
--       and split_part(p.issue, '-', 1) = '<PROJECT>'
--       and p.payload->>'after' = o.id::text and p.payload->>'tracksCount' = 'true'
--       and coalesce(p.payload->>'call', '') = '' and p.payload->>'kind' = 'ordinary'
--       and not (p.payload ?| array['includeChildren', 'unlinkChildren', 'includeParent'])
--     returning p.id
-- ), removed as (
--   select id from option_rows union all select id from dependent_phases
-- )
-- update issues i set status = i.dispatch_status
--   from removed r where r.id = i.status_owner and i.project = '<PROJECT>'
--     and i.dispatch_status <> '' and i.status is distinct from i.dispatch_status;
-- -- Take back provisional gate marks, leaving permanent gate marks, and clear saved decisions.
-- update issues set holds_gate = holds_gate and gate_mark_owner is null,
--     status_unlink = case when gate_mark_owner is not null or status_owner is not null then false else status_unlink end,
--     gate_mark_owner = null, status_owner = null, status_replay = null
--   where project = '<PROJECT>' and (gate_mark_owner is not null or status_owner is not null or status_replay is not null);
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
