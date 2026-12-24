-- Task slugs can be reused without changing a generation. A verdict compares attempts only
-- inside the task and attester incarnations it names. A run captures its block at start; its
-- step-record ID is saved with the verdict before another role can reuse the same entry.
-- Empty identity values record that the previous daemon did not know them. An existing verdict
-- takes the step record of the one run of its attester's place and entry, in its generation or an
-- earlier one; where none or several match, its step stays empty and the verdict stays local.
-- The previous release's attestation write names the old key in its on conflict, so an image-only
-- rollback fails every attestation write until the way back runs.
-- On rollback, stop every daemon sharing this database. Keep only the evidence that still
-- matches the current plan before restoring the slug-only key. Remove the new outbox fields
-- before an older decoder reads them. See docs/rollbacks/20261222161400_attestation_block_identity.md.
--
-- begin;
-- do $$ begin
--   if exists (select 1 from pg_attribute where attrelid = 'task_attestations'::regclass and attname = 'task_block_id' and not attisdropped) then
--     delete from task_attestations a using plan_tasks t, plan_tasks c
--       where (t.issue, t.generation, t.task) = (a.issue, a.generation, a.task)
--         and (c.issue, c.generation, c.task) = (a.issue, a.generation, a.attester)
--         and (a.task_block_id, a.attester_block_id) <> (t.block_id, c.block_id);
--     alter table task_attestations drop constraint task_attestations_pkey,
--       drop column task_block_id, drop column attester_block_id, drop column step_id,
--       add primary key (issue, generation, task, attester, position);
--   end if;
-- end $$;
-- delete from outbox where kind = 'attestation_record' and (payload ? 'task_block_id' or payload ? 'attester_block_id');
-- update outbox set payload = jsonb_set(payload, '{tasks}',
--   (select jsonb_agg(task - 'block_id' order by place) from jsonb_array_elements(payload->'tasks') with ordinality as t(task, place)))
--   where kind = 'plan_record' and jsonb_path_exists(payload, '$.tasks[*].block_id');
-- alter table step_starts drop column if exists block_id;
-- alter table plan_tasks drop column if exists block_id;
-- delete from schema_version where version = 20261222161400;
-- commit;
alter table plan_tasks add column block_id text not null default '';
alter table step_starts add column block_id text not null default '';
alter table task_attestations
  add column task_block_id text not null default '',
  add column attester_block_id text not null default '',
  add column step_id text not null default '',
  drop constraint task_attestations_pkey,
  add primary key (issue, generation, task, attester, position, task_block_id, attester_block_id);
update task_attestations a set step_id = run.id
from (
  select v.issue, v.generation, v.task, v.attester, v.position, min(r.record->>'id') as id
  from task_attestations v
  join step_starts r on r.issue = v.issue and r.generation <= v.generation and r.task = v.attester
    and r.kind = 'step' and r.place = v.position and r.entry = v.entry
  group by v.issue, v.generation, v.task, v.attester, v.position
  having count(*) = 1 and count(r.record->>'id') = 1
) run
where (a.issue, a.generation, a.task, a.attester, a.position) = (run.issue, run.generation, run.task, run.attester, run.position);
