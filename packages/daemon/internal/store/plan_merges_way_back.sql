-- Remove merges and branch from the tasks in queued plan records of <PROJECT>.
-- Replace <PROJECT> with the project key, with its daemon stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-that-records-each-tasks-merge-and-branch.md.
-- plan_merges_way_back_test.go runs this artifact over a store.
update outbox set payload = jsonb_set(payload, '{tasks}',
    (select jsonb_agg(task - 'merges' - 'branch' order by place) from jsonb_array_elements(payload->'tasks') with ordinality as t(task, place)))
  where kind = 'plan_record' and split_part(issue, '-', 1) = '<PROJECT>'
    and (jsonb_path_exists(payload, '$.tasks[*].merges') or jsonb_path_exists(payload, '$.tasks[*].branch'));
