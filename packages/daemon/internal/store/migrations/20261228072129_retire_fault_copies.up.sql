-- The reader must support a missing controller row before the new writer omits it.
-- Outbox rows belong to a project; the shared schema migration does not retire them.
-- This migration carries no way back: restoring NOT NULL would reject workspace observations
-- that have no controller notice. Roll back to a release that reads both forms.

ALTER TABLE workspace_no_reader_observations ALTER COLUMN controller_outbox_id DROP NOT NULL;
