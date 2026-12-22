-- Replace <PROJECT> with the project key, with its daemon stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-that-publishes-attestations.md.
begin;

delete from outbox where kind = 'attestation_record' and project = '<PROJECT>';
update outbox set payload = jsonb_set(payload, '{tasks}',
    (select jsonb_agg(task - 'attesters' order by place) from jsonb_array_elements(payload->'tasks') with ordinality as t(task, place)))
  where kind = 'plan_record' and project = '<PROJECT>' and jsonb_path_exists(payload, '$.tasks[*].attesters');

commit;
