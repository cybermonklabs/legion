-- Remove cycle from the blocked rows of queued controller notices of <PROJECT>.
-- Replace <PROJECT> with the project key, with its daemon stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-that-names-a-blocked-by-cycle.md.
-- blocked_cycle_way_back_test.go runs this artifact over a store.
update outbox set payload = jsonb_set(payload, '{blocked}',
    (select jsonb_agg(element - 'cycle' order by place) from jsonb_array_elements(payload->'blocked') with ordinality as b(element, place)))
  where kind = 'controller_notice' and project = '<PROJECT>' and jsonb_path_exists(payload, '$.blocked[*].cycle');
