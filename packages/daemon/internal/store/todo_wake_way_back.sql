-- Release the held controller todo notices of <PROJECT> at their original due time.
-- Replace <PROJECT> with the project key, with its daemon stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-that-holds-a-todo-wake-until-admission-judges-it.md.
-- todo_wake_way_back_test.go runs this artifact over a store.
update outbox set next_at = created_at + interval '30 seconds'
  where kind = 'controller_notice' and payload->>'kind' = 'todo'
    and next_at = timestamptz '2100-01-01 00:00:00+00'
    and split_part(issue, '-', 1) = '<PROJECT>';
