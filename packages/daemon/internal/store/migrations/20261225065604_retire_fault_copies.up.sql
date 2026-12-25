-- This migration carries no way back because rollback must not recreate the obsolete notices.
DELETE FROM outbox
WHERE kind = 'controller_notice'
  AND payload->>'kind' IN (
    'architect-stalled', 'intake-gave-up', 'provider-errors', 'memory-guard-kill',
    'core-obligation-controller', 'claim-write-refused', 'update-stalled', 'pod-wait-held',
    'workspace-kept', 'workspace-taken', 'workspace-no-reader',
    'closed-check-failed', 'merge-unread', 'production-check-held'
  );

DELETE FROM outbox
WHERE kind = 'notice' AND payload->>'kind' = 'provider-errors';
