-- This migration carries no way back because rollback must not recreate the obsolete notices,
-- and the release before cannot read a pod observation that names no controller notice.
DELETE FROM outbox
WHERE kind = 'controller_notice'
  AND payload->>'kind' IN (
    'architect-stalled', 'intake-gave-up', 'provider-errors', 'memory-guard-kill',
    'core-obligation-controller', 'claim-write-refused', 'update-stalled', 'pod-wait-held',
    'workspace-kept', 'workspace-taken', 'workspace-no-reader',
    'closed-check-failed', 'merge-unread', 'production-check-held',
    'session-store-fault', 'worker-stalled', 'core-obligation-alert'
  );

DELETE FROM outbox
WHERE kind = 'notice' AND payload->>'kind' = 'provider-errors';

ALTER TABLE workspace_no_reader_observations ALTER COLUMN controller_outbox_id DROP NOT NULL;
