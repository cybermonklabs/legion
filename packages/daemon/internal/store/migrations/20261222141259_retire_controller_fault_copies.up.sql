-- This migration carries no way back: restoring the required controller ID would
-- need a false delivery receipt or would discard new workspace observations.
-- An older daemon cannot read observations with no controller ID. A rollback
-- must use a daemon that accepts a nullable receipt.
alter table workspace_no_reader_observations alter column controller_outbox_id drop not null;

-- A decline can hold the pod after its fault has been recorded, without a controller delivery.
alter table idle_release_declines add column operator_recorded_at timestamptz;

-- An empty claim can name the role's own token or a read that told nobody.
-- Historical rows keep their old suppression behavior.
alter table idle_release_declines add column work_told boolean not null default true;
