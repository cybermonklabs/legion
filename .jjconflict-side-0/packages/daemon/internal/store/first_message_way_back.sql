-- Take the first-message mark off the queued supervise starts of <PROJECT>.
-- Replace <PROJECT> with the project key, with every daemon of the database stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-that-starts-a-role-on-its-first-message.md.
-- first_message_way_back_test.go runs this artifact over a store.
update outbox set payload = payload - 'firstMessage'
  where kind = 'supervise' and payload ? 'firstMessage'
    and split_part(issue, '-', 1) = '<PROJECT>';
