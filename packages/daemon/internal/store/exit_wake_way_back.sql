-- Delete the queued exit wakes of <PROJECT>: the starts of a tree root's architect that its own exit stopped.
-- Replace <PROJECT> with the project key, with its daemon stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-that-wakes-a-root-architect-its-own-exit-stopped.md.
-- exit_wake_way_back_test.go runs this artifact over a store.
delete from outbox
  where kind = 'supervise' and payload->>'op' = 'start'
    and payload ? 'exitWake'
    and split_part(issue, '-', 1) = '<PROJECT>';
