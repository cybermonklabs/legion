-- Remove generation from the queued state changes of <PROJECT> so the earlier daemon can read them.
-- A state change with no fields is invalid, and other fields must still reach Dispatch.
-- Replace <PROJECT> with the project key.
-- Run once per project after stopping every daemon on the database, before pinning the earlier image.
-- Operator instructions: docs/rollbacks/20261222161319_blocker_merge_reads.md.
-- TestTheGenerationWayBackLeavesStateChangesTheReleaseBeforeDecodes in generation_way_back_test.go runs this artifact over a store.
begin;
delete from outbox
where kind = 'state_change' and issue = '<PROJECT>'
  and payload @> '{"changes":[{"field":"generation"}]}'
  and not exists (
    select 1 from jsonb_array_elements(payload->'changes') as moved(change)
    where moved.change->>'field' <> 'generation');
update outbox set payload = jsonb_set(payload, '{changes}', (
    select jsonb_agg(remaining.change order by remaining.place)
    from jsonb_array_elements(payload->'changes') with ordinality as remaining(change, place)
    where remaining.change->>'field' <> 'generation'))
where kind = 'state_change' and issue = '<PROJECT>'
  and payload @> '{"changes":[{"field":"generation"}]}';
commit;
