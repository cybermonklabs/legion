-- Filled keys remain readable by older builds; rollback removes only the fill machinery.
-- The schema_migrations row remains, so rebooting the same release does not reapply this migration.
drop trigger asks_normalize_approved_carries_version on asks;
drop function asks_normalize_approved_carries_version();
drop function asks_approved_review_identity_readable(jsonb);
