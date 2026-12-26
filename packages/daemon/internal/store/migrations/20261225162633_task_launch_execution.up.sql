-- Deduplicate the first exact observation and its queued Dispatch write in one transaction.
--
-- It carries no way back: older daemons can leave the observation columns and uninterpreted outbox rows in place.
alter table task_agent_launches
  add column execution_model text,
  add column execution_ended_at timestamptz;
