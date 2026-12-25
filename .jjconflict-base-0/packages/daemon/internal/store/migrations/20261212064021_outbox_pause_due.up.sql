-- Index due rows a pause holds; the predicate matches record.pauseHolds.
-- Run the way back with every daemon sharing the database stopped.
--
-- begin;
-- drop index if exists outbox_pause_due;
-- delete from schema_version where version = 20261212064021;
-- commit;
create index outbox_pause_due on outbox (project, next_at)
  where kind in ('notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message',
                 'update_ask', 'merge_forward', 'merge_queue_removal', 'check_wake',
                 'check_look', 'check_bound')
     or (kind = 'supervise' and payload->>'op' = 'start');
