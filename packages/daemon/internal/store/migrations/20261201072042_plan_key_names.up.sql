-- 20261201072042_plan_key_names.up.sql — the lasting record of every name a key's agent held on an
-- issue (record's agents.go and plan.go).
--
-- plan_key_names is record.KeyName: record.PutPlan writes one row for each name a step of a key
-- (but the owner's) holds, with the latest generation whose steps gave the key that name, and
-- record.KeyNames reads them, which record.NameAgents and record.UnnamedAgents take as held to
-- reserve each name for its key beside the plan_steps rows (workflow's versionRefusal and
-- defaultRows). The rows of a plan go when a later version gives the task again (PutPlan) or the
-- first step of a run passes over an earlier owner's plan (DeletePlan); no deletion of a plan
-- touches this table, CarryPlan copies nothing of it, and no code removes a row of it: a name a
-- key held stays that key's for as long as the issue does. The table names no issues row, as the
-- plan tables name none (20261117034837_issue_plans), because an owner can give a plan before the
-- daemon records its issue, at generation 0, and PutPlan writes this table with it; so an
-- operator who removes an issue's record by hand removes its rows here too.
--
-- The insert below fills the table from the plan_steps rows the table already holds, each named
-- by 20261128145833_plan_step_agent or by a plan write since: for each name a row of a key but
-- the owner's holds on an issue, the key of the latest such row by generation, task and place, and
-- that row's generation, as record.NameAgents reads a name's holder from the rows. The release
-- before this one took no key but the owner's (plan.Supported), so on a database only it wrote the
-- insert finds no row; a keyed row is one this release wrote before a rollback, and the insert
-- keeps its name that key's.
--
-- The release before this one names no such table, so the table stands unread through a
-- rollback, and no plan write of that release adds a row to it.
--
-- There is no down file. This directory keeps none, so the way back is the one transaction that
-- closes this header, its last paragraph (migrations.WayBack), run with every daemon of the
-- database stopped and before the release before starts, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v
-- ON_ERROR_STOP=1. The release before needs neither statement to run, since it never names the
-- table: the delete of this migration's row is what makes the version the store reports, its
-- highest recorded row (store.SchemaVersionTx), that release's own again, and the drop is what
-- lets this file run again at the roll-forward, which then fills the table again from the
-- plan_steps rows that stand. What the drop costs is the names only the record kept: a name whose
-- key's rows a later version or a passed-over plan deleted is no longer reserved for that key
-- after the roll-forward, and an agent of a later version may take it.
--
-- begin;
-- drop table if exists plan_key_names;
-- delete from schema_version where version = 20261201072042;
-- commit;
create table plan_key_names (
  issue text not null,
  name text not null check (name <> ''),
  agent_key text not null check (agent_key <> '' and agent_key <> 'owner'),
  generation bigint not null check (generation >= 0),
  primary key (issue, name));
insert into plan_key_names (issue, name, agent_key, generation)
select distinct on (s.issue, s.agent) s.issue, s.agent, s.agent_key, s.generation
from plan_steps s
where s.agent_key <> '' and s.agent_key <> 'owner' and s.agent <> ''
order by s.issue, s.agent, s.generation desc, s.task desc, s.position desc;
