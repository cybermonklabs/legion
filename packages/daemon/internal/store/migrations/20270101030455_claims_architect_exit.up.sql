-- Run the way back before starting an older daemon. Older daemons do not
-- settle an owed exit step after a new start or a stop.
--
-- begin;
-- alter table claims drop column architect_exit_streak, drop column architect_exit_step;
-- delete from schema_version where version = 20270101030455;
-- commit;
alter table claims
  add column architect_exit_streak integer not null default 0,
  add column architect_exit_step text not null default '';
