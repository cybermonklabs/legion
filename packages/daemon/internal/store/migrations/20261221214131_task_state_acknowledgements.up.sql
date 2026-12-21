-- The daemon records the exact snapshot Dispatch accepted when it finishes
-- that delivery. The next boot can distinguish an unsent plan from one that
-- Dispatch already holds after the outbox row is gone.
--
-- The way back removes only the acknowledgement; a later upgrade can publish
-- the snapshot again without changing the task records.
--
-- begin;
-- drop table task_state_acknowledgements;
-- delete from schema_version where version = 20261221214131;
-- commit;
create table task_state_acknowledgements (
  issue text primary key,
  generation bigint not null check (generation > 0),
  seq bigint not null check (seq > 0),
  snapshot jsonb not null check (jsonb_typeof(snapshot) = 'object')
);
