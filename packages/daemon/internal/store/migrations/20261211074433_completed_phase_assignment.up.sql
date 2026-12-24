-- A claim's completed phase assignment is evidence for suppressing a repeated level resume.
-- phase_assignment_id holds the delivery id, so a delivery changed by an older release cannot
-- inherit the earlier one's assignment mark when this release reads it after an upgrade.
-- A release before this one names its own columns and ignores these additions, but cannot clear
-- them when it delivers another task. A rollback must therefore remove them before a later
-- upgrade can use them again. With the daemon stopped, run this transaction:
--
-- begin;
-- alter table pending_task_deliveries drop column if exists phase_assignment_entry, drop column if exists phase_assignment_id;
-- alter table claims drop column if exists completed_phase_entry, drop column if exists completed_phase_task, drop column if exists completed_phase_name, drop column if exists completed_phase_generation, drop column if exists completed_phase_session;
-- delete from schema_version where version = 20261211074433;
-- commit;
alter table claims
  add column completed_phase_session text not null default '',
  add column completed_phase_generation bigint not null default 0,
  add column completed_phase_name text not null default '',
  add column completed_phase_task text not null default '',
  add column completed_phase_entry bigint not null default 0;

alter table pending_task_deliveries
  add column phase_assignment_id text not null default '',
  add column phase_assignment_entry bigint not null default 0;
