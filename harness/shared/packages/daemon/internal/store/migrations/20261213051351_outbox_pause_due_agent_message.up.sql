-- Rebuild outbox_pause_due so its predicate matches record.pauseHolds, which holds agent_message
-- rows as well. 20261213032308_outbox_lifecycle_pause_indexes.up.sql last made the index, before
-- that kind was held, and an applied migration is never run again, so this one replaces the index
-- under its name with that predicate and agent_message.
-- Run the way back with every daemon sharing the database stopped. It restores the predicate of
-- 20261213032308 and changes no outbox row.
-- Run this way back before 20261211095539's: dropping outbox.project also drops this index.
--
-- begin;
-- drop index if exists outbox_pause_due;
-- create index outbox_pause_due on outbox (project, next_at) where kind in ('notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message', 'update_ask', 'merge_forward', 'merge_queue_removal', 'check_wake', 'check_look', 'check_bound', 'wait_due') or (kind = 'supervise' and payload->>'op' = 'start');
-- delete from schema_version where version = 20261213051351;
-- commit;
drop index if exists outbox_pause_due;
create index outbox_pause_due on outbox (project, next_at)
  where kind in ('notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message',
                 'update_ask', 'merge_forward', 'merge_queue_removal', 'agent_message',
                 'check_wake', 'check_look', 'check_bound', 'wait_due')
     or (kind = 'supervise' and payload->>'op' = 'start');
