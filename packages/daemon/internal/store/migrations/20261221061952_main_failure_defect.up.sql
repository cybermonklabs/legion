-- A step's accepted failure on main suppresses rejoining only while its report and source run
-- still stand. The pointer is set only after the defect is recorded in the same transaction.
-- Older rows have no pointer and therefore retain the previous rejoin behavior.
-- main_failure_no_run marks a failure recorded while its step had no run (entry 0): it stands
-- only while the step still has no run.
--
-- begin;
-- alter table phases drop column if exists handoff_key, drop column if exists main_failure_defect_id,
--   drop column if exists main_failure_generation, drop column if exists main_failure_entry,
--   drop column if exists main_failure_attempt, drop column if exists main_failure_task,
--   drop column if exists main_failure_place, drop column if exists main_failure_no_run;
-- delete from schema_version where version = 20261221061952;
-- commit;

alter table phases
    add column handoff_key text not null default '',
    add column main_failure_defect_id bigint references defects(id) on delete set null,
    add column main_failure_generation bigint not null default 0 check (main_failure_generation >= 0),
    add column main_failure_entry bigint not null default 0 check (main_failure_entry >= 0),
    add column main_failure_attempt bigint not null default 0 check (main_failure_attempt >= 0),
    add column main_failure_task text not null default '',
    add column main_failure_place bigint not null default 0 check (main_failure_place >= 0),
    add column main_failure_no_run boolean not null default false;
