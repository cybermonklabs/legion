-- Include native task dequeue wakes in the due rows a project pause holds.
-- It carries no way back: project pause queries still select the same rows with this index in place.
drop index outbox_pause_due;
create index outbox_pause_due on outbox (project, next_at)
  where kind in ('notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message',
                 'update_ask', 'merge_forward', 'merge_queue_removal', 'agent_message', 'report_return',
                 'check_wake', 'check_look', 'check_bound', 'wait_due', 'goal_check_due', 'task_pull_dequeued')
     or (kind = 'supervise' and payload->>'op' = 'start');
