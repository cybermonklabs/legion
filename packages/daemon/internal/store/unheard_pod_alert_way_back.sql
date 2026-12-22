-- Remove only the queued deployment alerts the target release cannot decode.
-- Replace <PROJECT> with the project key before running, with its daemon stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-that-alerts-on-unheard-pod-notices.md.
-- unheard_pod_alert_way_back_test.go runs this artifact over a store.
delete from outbox
  where project = '<PROJECT>'
    and kind = 'controller_notice'
    and payload->>'kind' = 'unheard-pod-alert'
  returning id, issue, payload->>'reason' as reason;
