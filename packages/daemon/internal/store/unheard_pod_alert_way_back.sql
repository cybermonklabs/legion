-- Remove only the queued deployment alerts the target release cannot decode.
-- Replace <PROJECT> with the project key before running, with its daemon stopped.
delete from outbox
  where project = '<PROJECT>'
    and kind = 'controller_notice'
    and payload->>'kind' = 'unheard-pod-alert'
  returning id, issue, payload->>'reason' as reason;
