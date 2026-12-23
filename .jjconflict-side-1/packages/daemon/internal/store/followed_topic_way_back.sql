-- Rewrite the queued followed-topic starts of <PROJECT> as agent-message starts.
-- Replace <PROJECT> with the project key, with its daemon stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-that-wakes-a-role-on-a-followed-topic.md.
-- followed_topic_way_back_test.go runs this artifact over a store.
update outbox set payload = jsonb_set(payload, '{wakeKind}', '"agent_message"')
  where kind = 'supervise' and payload->>'op' = 'start'
    and payload->>'wakeKind' = 'followed_topic'
    and split_part(issue, '-', 1) = '<PROJECT>';
