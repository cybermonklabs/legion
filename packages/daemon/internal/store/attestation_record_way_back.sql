-- Delete the queued attestation records of <PROJECT>, and remove attesters from the tasks in its queued plan records.
-- Replace <PROJECT> with the project key, with its daemon stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-that-publishes-attestations.md.
-- attestation_record_way_back_test.go runs this artifact over a store.
delete from outbox where kind = 'attestation_record' and split_part(issue, '-', 1) = '<PROJECT>';
update outbox set payload = jsonb_set(payload, '{tasks}',
    (select jsonb_agg(task - 'attesters' order by place) from jsonb_array_elements(payload->'tasks') with ordinality as t(task, place)))
  where kind = 'plan_record' and split_part(issue, '-', 1) = '<PROJECT>' and jsonb_path_exists(payload, '$.tasks[*].attesters');
