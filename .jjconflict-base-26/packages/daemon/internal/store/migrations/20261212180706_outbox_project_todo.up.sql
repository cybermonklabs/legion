-- Index controller todo notices by project and due moment for the held todo wake read
-- (record.HeldTodoWake). Every project's held wakes share one next_at, so only an index that
-- leads with project keeps that read to its own project's rows; holding the todo notices alone
-- puts every filter of the read and of its exists in the index.
-- Run the way back with every daemon sharing the database stopped.
--
-- begin;
-- drop index if exists outbox_project_todo;
-- delete from schema_version where version = 20261212180706;
-- commit;
create index outbox_project_todo on outbox (project, next_at, id)
  where kind = 'controller_notice' and payload->>'kind' = 'todo';
