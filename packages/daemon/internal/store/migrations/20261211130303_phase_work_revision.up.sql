-- A claim's work revision orders phase completion against later invalidation.
-- A delivery and its completion record name the revision they belong to.
--
-- Each check is added NOT VALID, in an ALTER TABLE of its own, so PostgreSQL holds every row
-- written after this migration to it and reads none of the rows already there. The daemon runs
-- this migration at boot, before it serves, under an ACCESS EXCLUSIVE lock on claims and
-- pending_task_deliveries, so a check added valid, which reads every row, would hold both tables
-- and the boot for the whole read: INFRA's claims heap is 3.49 GB. A row already there takes the
-- column's default, 0, which meets its check, so a VALIDATE CONSTRAINT, which reads the table,
-- runs outside the boot or not at all.
--
-- A release that does not read the revision leaves these columns unchanged. It cannot
-- invalidate a certificate when it replaces a process or interrupts work, so remove this
-- evidence before rolling back. With the daemon stopped, run this transaction:
--
-- begin;
-- update claims set completed_phase_session='', completed_phase_generation=0, completed_phase_name='', completed_phase_task='', completed_phase_entry=0;
-- update pending_task_deliveries set phase_assignment_id='', phase_assignment_entry=0;
-- alter table pending_task_deliveries drop column if exists phase_assignment_revision;
-- alter table claims drop column if exists completed_phase_revision, drop column if exists work_revision_op, drop column if exists work_revision;
-- delete from schema_version where version = 20261211130303;
-- commit;
alter table claims
  add column work_revision bigint not null default 0,
  add column work_revision_op text not null default '',
  add column completed_phase_revision bigint not null default 0;
alter table claims add constraint claims_work_revision_check check (work_revision >= 0) not valid;
alter table claims add constraint claims_completed_phase_revision_check check (completed_phase_revision >= 0) not valid;

alter table pending_task_deliveries add column phase_assignment_revision bigint not null default 0;
alter table pending_task_deliveries add constraint pending_task_deliveries_phase_assignment_revision_check
  check (phase_assignment_revision >= 0) not valid;
