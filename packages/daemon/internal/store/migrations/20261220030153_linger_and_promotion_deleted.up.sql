-- 20261220030153_linger_and_promotion_deleted.up.sql — a tree no longer lingers after its root
-- leaves the workflow, and no member is promoted to a root of its own when it closes
-- (dispatch://INFRA-3570).
--
-- A root's done now queues its tree's close due at once (record.CloseTree, kind close_tree), and a
-- root's park queues none. That a tree has left the workflow is read from its root's phase alone
-- (record.Issue.Left), so issues.linger_until goes, and with the promotion gone the handovers table
-- and the hand-over status rows go too.
--
-- The rows the release before queued are carried across, since the new code refuses their shape
-- (record.DecodeOutboxPayload reads with DisallowUnknownFields and knows no linger_close kind):
--
--   * a linger_close row becomes a close_tree row of the same payload, due no later than now. A
--     tree whose root is done closes at once, as the new rule says; a parked root's row applies to
--     nothing (the workflow's closeTree leaves its fact unspent), which is the park's new rule;
--   * a tree close (a supervise row, op tree_close) and a workspace removal name the root
--     generation of the close they belong to as treeClose, which they named linger;
--   * a hand-over status row (dispatch_status, kind hand-over) is deleted: nothing hands a member
--     over any longer, and its rule is gone;
--   * the processed event of a close already applied is renamed from linger:<root>:<generation>
--     to close-tree:<root>:<generation> (workflow.CloseTreeEventID), so the end of the last retro
--     after a close of a tree that closed before this release still finds that close applied and
--     closes what it left.
--
-- step_run_witness read issues.linger_until; it reads the root's phase instead, keeping the key
-- `lingers` its one reader (20261117064152's roll forward) reads: that reader runs again on a
-- rollback past that migration, and the daemon no longer calls it otherwise, so the key stays for
-- that history.
--
-- There is no down file. The way back is the transaction that ends this header, its last
-- paragraph (migrations.WayBack). Run it with every project's daemon on that database stopped, in
-- a rollback to a release that does not hold this migration, through
-- PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1. It puts back
-- issues.linger_until, empty, with the index 20261211045931 built on it (issues_lingering_roots,
-- which the drop of the column drops), and the handovers table, empty, which the release before
-- reads and which 20261117064152 reads when a rollback past it runs it again. Every root at phase
-- done that the operator does not hold gets a linger that ends at the rollback, so the release
-- before reads it as a tree that left the workflow — parked or closed — and closes or keeps it as
-- its own expired linger would have; a root the operator holds keeps linger_until NULL, since the
-- workflow records nothing of such a tree. It writes the close rows,
-- the tree closes and workspace removals and the processed closes back in the release before's
-- words, and step_run_witness and outbox_project_kind_due as that release wrote them, and deletes
-- this migration's schema_version row, so the roll forward applies this file again. The deleted
-- hand-over status rows do not come back: the release before writes one only when a linger ends.
-- It deletes each unsent controller notice of the kind tree-member-moved, which this release adds
-- (record.TreeMemberMovedNotice) and the release before does not decode. Each statement runs again
-- with no error.
--
-- begin;
-- alter table issues add column if not exists linger_until timestamptz;
-- create index if not exists issues_lingering_roots on issues (project, linger_until)
--   where linger_until is not null and key = tree;
-- create table if not exists handovers (
--     issue text primary key references issues(key) on delete cascade,
--     tree text not null,
--     linger_generation bigint not null check (linger_generation > 0),
--     cancelled boolean not null default false
-- );
-- update issues root set linger_until = now()
--   where root.key = root.tree and root.phase = 'done' and root.linger_until is null
--     and not exists (select 1 from tree_lifecycles l
--       where l.project = regexp_replace(lower(root.project), '[^a-z0-9]', '', 'g')
--       and l.tree = root.tree and l.authority = 'operator' and l.cleanup_confirmed_at is null);
-- update outbox set kind = 'linger_close' where kind = 'close_tree';
-- update outbox set payload = (payload - 'treeClose') || jsonb_build_object('linger', payload -> 'treeClose')
--   where kind in ('supervise', 'workspace_remove') and payload ? 'treeClose';
-- update processed_events set event_id = 'linger:' || substr(event_id, length('close-tree:') + 1)
--   where source = 'outbox' and event_id like 'close-tree:%';
-- create or replace function step_run_witness(issue_key text, tree_key text) returns jsonb language sql stable as $$
--   select jsonb_build_object(
--     'at', coalesce(case when i.phase = 'held' then i.held_from end, i.phase),
--     'generation', i.generation,
--     'pass', (select p.pass from phases p where p.issue = i.key and p.role = 'implementer'),
--     'entries', (select jsonb_object_agg(p.role, p.entry) from phases p where p.issue = i.key),
--     'root_generation', root.tree_generation,
--     'lingers', root.linger_until is not null)
--   from issues i left join issues root on root.key = tree_key
--   where i.key = issue_key
-- $$;
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in (
--     'supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed',
--     'reparent_seed', 'issue_branch', 'task_branch', 'task_pull_requests_close',
--     'task_copy_remove', 'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due',
--     'core_point'
--   );
-- delete from outbox where kind = 'controller_notice' and payload->>'kind' = 'tree-member-moved';
-- delete from schema_version where version = 20261220030153;
-- commit;
update outbox
set kind = 'close_tree', next_at = least(next_at, now())
where kind = 'linger_close';

update outbox
set payload = (payload - 'linger') || jsonb_build_object('treeClose', payload -> 'linger')
where kind in ('supervise', 'workspace_remove') and payload ? 'linger';

delete from outbox where kind = 'dispatch_status' and payload ->> 'kind' = 'hand-over';

update processed_events
set event_id = 'close-tree:' || substr(event_id, length('linger:') + 1)
where source = 'outbox' and event_id like 'linger:%';

create or replace function step_run_witness(issue_key text, tree_key text) returns jsonb language sql stable as $$
  select jsonb_build_object(
    'at', coalesce(case when i.phase = 'held' then i.held_from end, i.phase),
    'generation', i.generation,
    'pass', (select p.pass from phases p where p.issue = i.key and p.role = 'implementer'),
    'entries', (select jsonb_object_agg(p.role, p.entry) from phases p where p.issue = i.key),
    'root_generation', root.tree_generation,
    'lingers', coalesce(root.phase = 'done', false))
  from issues i left join issues root on root.key = tree_key
  where i.key = issue_key
$$;

alter table issues drop column linger_until;
drop table handovers;

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in (
    'supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
    'close_tree', 'workspace_remove', 'gate_seed', 'pending_basis_seed',
    'reparent_seed', 'issue_branch', 'task_branch', 'task_pull_requests_close',
    'task_copy_remove', 'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due',
    'core_point'
  );
