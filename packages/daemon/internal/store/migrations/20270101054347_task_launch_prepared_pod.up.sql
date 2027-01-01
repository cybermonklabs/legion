-- begin;
-- alter table task_agent_launches drop column if exists prepared_pod, drop column if exists checkout_refusal_generation;
-- delete from schema_version where version = 20270101054347;
-- commit;
alter table task_agent_launches add column prepared_pod jsonb, add column checkout_refusal_generation bigint;
