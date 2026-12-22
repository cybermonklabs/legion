-- This migration carries no way back: restoring the required controller ID would
-- need a false delivery receipt or would discard new workspace observations.
alter table workspace_no_reader_observations alter column controller_outbox_id drop not null;

-- A decline can hold the pod after its fault has been recorded, without a controller delivery.
alter table idle_release_declines add column operator_recorded boolean not null default false;
