-- A step whose end found a launch of its agent ended, with no final totals kept yet and no read of
-- it, records that it does not know its calls. One row here keeps what that end counted, so the
-- write of those final totals, when it lands, counts the run and writes its calls onto the record
-- that ended (workflow's CountLateFinal). id is the step record's id, project the Dispatch project
-- key of the daemon that keeps the row, agent the step's agent, and awaits each generation of that
-- agent whose final totals the count still lacks. Several projects' daemons share one database, so
-- each daemon reads and drops only its own project's rows (record.DropStaleLateCounts). A row whose
-- final totals never land is dropped the next time its own project's daemon keeps or counts a late
-- count, with a log line naming it, once it is older than record.LateCountKept; nothing drops it on
-- a timer.
--
-- A release that does not read this table leaves its rows unchanged; they count nothing there. To
-- roll back, with every daemon on that database stopped, run this transaction. It costs each late
-- count still waiting: its record keeps saying it does not know its calls, and a daemon left on
-- this release after the table is gone fails each fact whose step end keeps a late count.
--
-- begin;
-- drop table if exists step_late_counts;
-- delete from schema_version where version = 20261214234842;
-- commit;
create table step_late_counts (
  id text primary key,
  project text not null,
  issue text not null,
  agent text not null,
  awaits bigint[] not null,
  count jsonb not null,
  kept_at timestamptz not null default now()
);
create index step_late_counts_project on step_late_counts (project);
create index step_late_counts_agent on step_late_counts (agent);
