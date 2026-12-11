alter table claims
  add column completed_phase_session text not null default '',
  add column completed_phase_generation bigint not null default 0,
  add column completed_phase_name text not null default '',
  add column completed_phase_task text not null default '',
  add column completed_phase_entry bigint not null default 0;

alter table pending_task_deliveries
  add column phase_assignment_id text not null default '',
  add column phase_assignment_entry bigint not null default 0;
