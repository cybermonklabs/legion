-- 20261130141611_observed_step_role.up.sql — the role of the step an issue stands at, as the
-- issue's last write left it.
--
-- An issue at step, or held from it, is worked by the role of its task's step, a role the
-- deployment defines, which no phase names. That role lives in the plan rows of the issue's
-- generation, not on the issues row (pods.StepRoleSQL reads it there). issues.observed_step_role
-- records it on the issues row: record's PutIssue writes the column on every write of an issue,
-- the role of the step the issue stands at where it stands at step (record.StandsAt), read from
-- the plan rows as that write finds them, which a move of the task wrote first, and empty at every
-- other phase. No statement of this release reads the column, and no surface serves it.
--
-- Every row takes the default, empty, but an issue at step or held from step whose plan rows of
-- its generation place its task at a step, which takes that step's role: the value its next write
-- would write.
--
-- The release before this one names each column of the table it writes (record's PutIssue) and
-- reads none of this one, so every row it inserts takes the default, and the next write of this
-- release writes the column again.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with every daemon of the database stopped and before the
-- release before starts, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v
-- ON_ERROR_STOP=1. issues holds the rows of every project that shares the database, and a daemon of
-- this release names the column in every write of an issue (record's PutIssue), so one still
-- running for another project after the drop would fail every write of an issue.
--
-- The drop and the delete of this migration's row go together. The release before this one needs
-- neither to run, since it never names the column: the delete is what makes the version the store
-- reports, its highest recorded row (store.SchemaVersionTx), that release's own again. Both are
-- owed to the roll-forward. With the column dropped and the row deleted, store.apply finds no row
-- of this version and runs this file again, which adds the column again and fills it as the
-- paragraph above says; an add of a column that stands would fail.
--
-- begin;
-- alter table issues drop column if exists observed_step_role;
-- delete from schema_version where version = 20261130141611;
-- commit;
alter table issues add column observed_step_role text not null default '';

update issues set observed_step_role = coalesce((
  select s.role from plan_tasks t
    join plan_steps s on s.issue = t.issue and s.generation = t.generation and s.task = t.task and s.position = t.position
   where t.issue = issues.key and t.generation = issues.generation and t.running_kind = 'step'), '')
 where phase = 'step' or (phase = 'held' and held_from = 'step');
