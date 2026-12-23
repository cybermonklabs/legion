-- A person's approval no longer moves a backlog or icebox root to todo.
-- Triage handovers from a person's legion label stay.
--
-- This migration carries no way back. The gate or Dispatch still holds the approval itself.
DELETE FROM outbox
WHERE kind = 'dispatch_status'
  AND payload->>'kind' = 'person-handover'
  AND payload->>'observedStatus' IN ('backlog', 'icebox');
