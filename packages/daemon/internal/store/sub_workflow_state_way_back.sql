-- Remove queued subWorkflows snapshots of <PROJECT> before starting an older daemon.
-- Replace <PROJECT> with the project key while that project's daemon is stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-that-publishes-sub-workflow-readiness.md.
with affected as materialized (
    select o.id, (
        select jsonb_agg(moved.change order by moved.position)
        from jsonb_array_elements(o.payload->'changes') with ordinality as moved(change, position)
        where moved.change->>'field' is distinct from 'subWorkflows'
    ) as kept
    from outbox o
    where o.issue = '<PROJECT>' and o.kind = 'state_change'
      and o.payload @> '{"changes":[{"field":"subWorkflows"}]}'
), rewritten as (
    update outbox o set payload = jsonb_set(o.payload, '{changes}', a.kept)
    from affected a
    where o.id = a.id and a.kept is not null
)
delete from outbox o using affected a
where o.id = a.id and a.kept is null;
