-- The reader must support a missing controller row before the new writer omits it.
-- Outbox rows belong to a project; the shared schema migration does not retire them.

ALTER TABLE workspace_no_reader_observations ALTER COLUMN controller_outbox_id DROP NOT NULL;
