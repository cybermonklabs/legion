-- An architect can declare a wait without taking a phase step. Keep it on the claim,
-- independently of claim saves and the phase workers' waits on step_starts.
alter table claims add column architect_wait jsonb;
create index claims_architect_wait_id on claims (issue, (architect_wait->>'id'))
    where architect_wait is not null;
