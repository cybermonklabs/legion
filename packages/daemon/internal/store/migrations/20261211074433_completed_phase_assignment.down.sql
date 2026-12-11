alter table pending_task_deliveries
  drop column phase_assignment_entry,
  drop column phase_assignment_id;

alter table claims
  drop column completed_phase_entry,
  drop column completed_phase_task,
  drop column completed_phase_name,
  drop column completed_phase_generation,
  drop column completed_phase_session;
