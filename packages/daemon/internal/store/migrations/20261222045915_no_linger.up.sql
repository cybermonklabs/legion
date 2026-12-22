-- Retire the linger deadline after moving queued expiry rows to the front of the outbox, so the
-- first daemon of this release closes each lingering tree as its rows come due, under the root
-- generation each row names. Rows for the end of retros retain their due time so the existing
-- wake window remains intact. A queued hand-over write goes with the handovers table: no child is
-- handed over to a root of its own. step_run_witness stops reading the deadline: its lingers key
-- reads whether the tree's root has left the workflow (record.Stopped). The way back writes the
-- witness as 20261204000400_tree_run wrote it, after the column it reads is back.
--
-- issues.tree_reopened_epoch is the epoch of a closed root's tree the workflow reopened for
-- its members' work (record.Issue.TreeReopenedEpoch); null on every row this migration finds. The
-- earlier release names it nowhere, so the way back drops it.
--
-- Run the way back with every daemon sharing this database stopped.
--
-- begin;
-- alter table issues drop column if exists tree_reopened_epoch;
-- alter table issues add column if not exists linger_until timestamptz;
-- update issues set linger_until = now() where key = tree and phase = 'done';
-- create index if not exists issues_lingering_roots on issues (project, linger_until)
--     where linger_until is not null and key = tree;
-- create table if not exists handovers (
--     issue text primary key references issues(key) on delete cascade,
--     tree text not null,
--     linger_generation bigint not null check (linger_generation > 0),
--     cancelled boolean not null default false
-- );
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
-- delete from schema_version where version = 20261222045915;
-- commit;
update outbox set next_at = now()
where kind = 'linger_close' and not (payload ? 'retrosEnded') and next_at > now();

delete from outbox where kind = 'dispatch_status' and payload->>'kind' = 'hand-over';
drop table handovers;
alter table issues drop column linger_until;
alter table issues add column tree_reopened_epoch bigint check (tree_reopened_epoch > 0);
create index issues_reopened_roots on issues (project) where tree_reopened_epoch is not null;

-- The key keeps its name: a rollback's stored witness (step_starts_rollback) carries it, and the
-- roll forward compares the two witnesses key by key.
create or replace function step_run_witness(issue_key text, tree_key text) returns jsonb language sql stable as $$
  select jsonb_build_object(
    'at', coalesce(case when i.phase = 'held' then i.held_from end, i.phase),
    'generation', i.generation,
    'pass', (select p.pass from phases p where p.issue = i.key and p.role = 'implementer'),
    'entries', (select jsonb_object_agg(p.role, p.entry) from phases p where p.issue = i.key),
    'root_generation', root.tree_generation,
    'lingers', coalesce(root.phase = 'done' or root.status in ('triage', 'icebox', 'backlog', 'done'), false))
  from issues i left join issues root on root.key = tree_key
  where i.key = issue_key
$$;
