-- 20261216023658_defect_place.up.sql — the task and place of a defect the workflow core recorded
-- (design row 1 of dispatch://INFRA-3570, LEGION's ruling of 22:33Z: record_defect is recorded once).
--
-- defects.task, place_kind and place_position name the step whose failure the core's record_defect
-- found (workflow.Defect's Task and Place, record's Defect.Task and Place): the plan task and its
-- place as plan_tasks names one (running_kind and position: 'step' at a position from 1, 'retro' or
-- 'merge' at 0). The core reads each open defect that names a task and that no change of the issue's
-- generation carries back as its OpenDefects, and records no second defect of the same task, place
-- and words. A defect a role reported, a check's reason, a production check's and a request name no
-- task and no place: '' and 0. Every row the release before wrote is one of those.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack). Run it with every project's daemon on that
-- database stopped and before the earlier image is pinned, in a rollback to a release that does not
-- hold this migration, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1,
-- in its place among the ways back of the rollback ("The ways back a rollback runs" in
-- docs/kubernetes.md). It drops the three columns: each defect stays with its words, and a failure
-- the core finds again before the defect's next change starts is matched by its words alone
-- (workflow's Engine.RecordDefect) under the earlier release. Each statement runs again with no
-- error.
--
-- begin;
-- alter table defects drop constraint if exists defects_place_check;
-- alter table defects drop column if exists place_position;
-- alter table defects drop column if exists place_kind;
-- alter table defects drop column if exists task;
-- delete from schema_version where version = 20261216023658;
-- commit;
alter table defects add column task text not null default '';
alter table defects add column place_kind text not null default '';
alter table defects add column place_position integer not null default 0;
alter table defects add constraint defects_place_check
  check (place_kind in ('', 'step', 'retro', 'merge') and place_position >= 0
    and (place_kind = 'step') = (place_position >= 1) and (task = '' or place_kind <> ''));
