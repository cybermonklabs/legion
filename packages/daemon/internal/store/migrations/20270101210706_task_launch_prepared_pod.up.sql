-- It carries no way back. Keep both columns and the recorded migration on rollback.
-- Legion v51.0.0 leaves the columns alone, so a later upgrade can read their saved values.
alter table task_agent_launches add column prepared_pod jsonb, add column checkout_refusal_generation bigint;
