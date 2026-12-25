-- 20261225101501_tree_linger_removed.up.sql — a tree no longer lingers after its root leaves the workflow.
--
-- A root moved to backlog or icebox keeps its tree stopped until it is moved back, and a done
-- root's tree closes once no retro after its close and no production check holds it: no 72-hour
-- deadline and no hand-over of unfinished children. linger_close rows become tree_close_due:
-- a stopped tree's deadline row is deleted, a done tree's comes due now, and a row carrying
-- retrosEnded keeps its time. issues.linger_until and its index go; step_run_witness reads a
-- root at phase done where it read the deadline.
--
-- The release before reads issues.linger_until and the kind linger_close, so a rollback past this
-- migration runs its way back first, the last paragraph of this header (migrations.WayBack), with
-- every daemon of the database stopped. It adds the column back and gives each root at phase done
-- whose tree has not been cleaned up a deadline 72 hours from the way back, restores the index and
-- step_run_witness, renames the close rows back, puts back the predicate of outbox_project_kind_due,
-- and deletes this migration's version row, so a roll forward runs this file again. The deleted
-- deadline rows of stopped trees do not come back: the release before reads such a tree as
-- lingering until the new deadline, and closes it then.
--
-- begin;
-- alter table issues add column if not exists linger_until timestamptz;
-- update issues i set linger_until = now() + interval '72 hours'
--   where i.key = i.tree and i.phase = 'done'
--     and not exists (select 1 from tree_lifecycles l where l.tree = i.key and l.cleanup_confirmed_at is not null);
-- create index if not exists issues_lingering_roots on issues (project, linger_until) where linger_until is not null and key = tree;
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
-- update outbox set kind = 'linger_close' where kind = 'tree_close_due';
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
--     'wait_due', 'core_point');
-- delete from schema_version where version = 20261225101501;
-- commit;

delete from outbox o
where o.kind = 'linger_close' and not (o.payload ? 'retrosEnded')
  and not exists (select 1 from issues i where i.key = o.issue and i.status = 'done');

update outbox set kind = 'tree_close_due', next_at = least(next_at, now())
where kind = 'linger_close' and not (payload ? 'retrosEnded');

update outbox set kind = 'tree_close_due' where kind = 'linger_close';

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend', 'issue_bundle',
    'tree_close_due', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
    'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
    'wait_due', 'core_point');

create or replace function step_run_witness(issue_key text, tree_key text) returns jsonb language sql stable as $$
  select jsonb_build_object(
    'at', coalesce(case when i.phase = 'held' then i.held_from end, i.phase),
    'generation', i.generation,
    'pass', (select p.pass from phases p where p.issue = i.key and p.role = 'implementer'),
    'entries', (select jsonb_object_agg(p.role, p.entry) from phases p where p.issue = i.key),
    'root_generation', root.tree_generation,
    'lingers', root.key = root.tree and root.phase = 'done')
  from issues i left join issues root on root.key = tree_key
  where i.key = issue_key
$$;

drop index if exists issues_lingering_roots;
alter table issues drop column linger_until;
