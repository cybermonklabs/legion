-- Starts keep the Envoy delivery IDs that woke them beside the strict outbox payload.
-- Existing rows and rows written by an earlier daemon have a null array.
-- The two tables of removed outbox rows need the same column for their ways back.
-- Rolling back removes the linkage metadata and leaves the queued starts and their payloads intact.
--
-- begin;
-- set local lock_timeout = '2s';
-- alter table if exists task_branch_rows_removed drop column if exists deliveries;
-- alter table if exists daemon_task_writes_removed drop column if exists deliveries;
-- drop table if exists architect_start_causes;
-- alter table outbox drop column if exists deliveries;
-- delete from schema_version where version = 20270102073852;
-- commit;
set local lock_timeout = '2s';
alter table if exists task_branch_rows_removed add column if not exists deliveries text[];
alter table if exists daemon_task_writes_removed add column if not exists deliveries text[];
create table architect_start_causes (
  architect text not null,
  kind text not null check (kind in ('delivery', 'notice', 'task')),
  cause text not null,
  start_row bigint not null,
  accepted_event text,
  accepted_alias text,
  accepted_holder text,
  primary key (architect, kind, cause)
);
alter table outbox add column deliveries text[];
