-- Keep the commit between an owner's sign-off and the end of its acceptance run.
-- An older sign-off has no recorded read commit. Do not invent one.
--
-- When one project rolls back, stop its daemon and remove minPluginContract from
-- its queued owner-step notices. Delete its owner-step notices with no reason:
-- those need the new daemon to compose their text. Leave the schema while any
-- project runs the new daemon.
--
-- The full way back runs only with all daemons on the database stopped.
-- Completed acceptance runs keep their end commit.
--
-- begin;
-- delete from outbox where kind = 'notice' and payload->>'kind' = 'owner-step'
--   and coalesce(payload->>'reason', '') = '';
-- update outbox set payload = payload - 'minPluginContract'
--   where kind = 'notice' and payload->>'kind' = 'owner-step' and payload ? 'minPluginContract';
-- alter table if exists step_sign_offs drop column if exists read_commit;
-- delete from schema_version where version = 20261222042641;
-- commit;
alter table step_sign_offs add column if not exists read_commit text not null default '';

-- An architect can already have seen the acceptance on a plugin that cannot sign
-- off at a commit. Give that same run a new delivery unless one is still owed.
-- The executor composes its current task and resolves the required contract from
-- the running build. A migration cannot know the release's contract order.
insert into outbox (kind, issue, payload, attempts, next_at, last_error)
select 'notice', run.issue,
  jsonb_build_object('kind', 'owner-step', 'role', 'architect', 'phase', 'accepting',
    'ownerStep', jsonb_build_object('task', run.task, 'kind', run.kind, 'place', run.place, 'starts', run.starts)),
  0, now(), ''
from step_starts as run
join issues as issue on issue.key = run.issue and issue.generation = run.generation
join plan_tasks as task on task.issue = run.issue and task.generation = run.generation and task.task = run.task
join plan_steps as step on step.issue = run.issue and step.generation = run.generation
  and step.task = run.task and step.position = run.place
where run.run = 'open' and run.kind = 'step' and step.role = 'acceptance' and step.agent_key = 'owner'
  and task.state = 'running' and task.running_kind = run.kind and task.position = run.place and task.step_wait = ''
  and issue.phase <> 'done' and issue.status not in ('triage', 'icebox', 'backlog', 'done')
  and not exists (
    select 1 from outbox as owed
    where owed.kind = 'notice' and owed.issue = run.issue and owed.payload->>'kind' = 'owner-step'
      and owed.payload->'ownerStep' = jsonb_build_object('task', run.task, 'kind', run.kind, 'place', run.place, 'starts', run.starts)
  )
order by run.issue, run.task, run.place;
