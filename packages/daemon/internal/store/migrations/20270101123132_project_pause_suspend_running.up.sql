-- Run the way back before starting an older daemon. An older daemon reads no
-- suspend_running, so it neither holds the pods of a pause that suspended the
-- project's Sandboxes nor sets those Sandboxes running again at its resume.
--
-- begin;
-- alter table project_pauses drop column suspend_running;
-- delete from schema_version where version = 20270101123132;
-- commit;
alter table project_pauses
  add column suspend_running boolean not null default false;
