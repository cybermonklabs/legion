-- Rebuild outbox_pause_due so its predicate matches record.pauseHolds, which holds
-- github_review_notice rows as well: a pause of the project holds the notice of an outside review
-- as it holds every other notice. 20261228153501_workflow_report_launches.up.sql last made the
-- index, before that kind existed, and an applied migration is never run again, so this one
-- replaces the index under its name with that predicate and github_review_notice. Which rows a
-- pause holds is record's pauseFreeClause, built from pauseHolds; the predicate chooses only the
-- rows the index covers.
-- Run the way back with every daemon sharing the database stopped. It restores the predicate of
-- 20261228153501 and changes no outbox row.
--
-- begin;
-- drop index if exists outbox_pause_due;
-- create index outbox_pause_due on outbox (project, next_at) where kind in ('notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message', 'update_ask', 'merge_forward', 'merge_queue_removal', 'agent_message', 'report_return', 'check_wake', 'check_look', 'check_bound', 'wait_due', 'goal_check_due') or (kind = 'supervise' and payload->>'op' = 'start');
-- delete from schema_version where version = 20270102103321;
-- commit;
drop index if exists outbox_pause_due;
create index outbox_pause_due on outbox (project, next_at)
  where kind in ('notice', 'github_review_notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message',
                 'update_ask', 'merge_forward', 'merge_queue_removal', 'agent_message', 'report_return',
                 'check_wake', 'check_look', 'check_bound', 'wait_due', 'goal_check_due')
     or (kind = 'supervise' and payload->>'op' = 'start');
