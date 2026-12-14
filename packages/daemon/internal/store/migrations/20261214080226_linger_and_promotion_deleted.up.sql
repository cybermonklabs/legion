-- 20261214080226_linger_and_promotion_deleted.up.sql — a tree no longer lingers after its root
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
-- step_run_witness read issues.linger_until; it reads the root's phase instead. It is no longer
-- called by the daemon (only 20261117064152's roll-forward used it), and is kept for that history.
--
-- It carries no way back: the linger's deadlines and the hand-overs it deletes are gone, and a
-- release before this one would read every tree left by this one as lingering for ever.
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
    'left', root.phase = 'done')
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
    'task_copy_remove', 'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due'
  );
