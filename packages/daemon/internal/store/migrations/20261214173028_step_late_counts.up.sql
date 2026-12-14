-- A step whose end found a launch of its agent ended, with no final totals kept yet and no read of
-- it, records that it does not know its calls. One row here keeps what that end counted, so the
-- write of those final totals, when it lands, counts the run and writes its calls onto the record
-- that ended (workflow's CountLateFinal). id is the step record's id, agent the step's agent, and
-- awaits each generation of that agent whose final totals the count still lacks. A row whose final
-- totals never land is dropped, with a log line naming it, once it is older than
-- record.LateCountKept.
--
-- A release that does not read this table leaves its rows unchanged; they count nothing there. To
-- roll back, with the daemon stopped, run this transaction:
--
-- begin;
-- drop table if exists step_late_counts;
-- delete from schema_version where version = 20261214173028;
-- commit;
create table step_late_counts (
  id text primary key,
  issue text not null,
  agent text not null,
  awaits bigint[] not null,
  count jsonb not null,
  kept_at timestamptz not null default now()
);
create index step_late_counts_agent on step_late_counts (agent);
