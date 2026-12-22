-- Before stopping the daemons for rollback, let them publish all attestation_record rows whose
-- payload names a pull request. The older daemon cannot decode them. After stopping, confirm
-- that no such row remains (`kind = 'attestation_record' and payload ? 'pull_request'`).
-- Do not strip the fields: a linked pull request's attestation could then count for the task's own.
-- The way back loses launch snapshots and the saved publication batches, not the work or
-- the attestations that Dispatch received.
--
-- begin;
-- alter table step_starts drop column if exists attestation_pulls;
-- alter table task_attestations drop column if exists publication_pulls;
-- delete from schema_version where version = 20261221103934;
-- commit;
alter table step_starts
  add column attestation_pulls jsonb,
  add constraint step_starts_attestation_pulls_array
    check (jsonb_typeof(attestation_pulls) = 'array') not valid;

alter table task_attestations
  add column publication_pulls jsonb,
  add constraint task_attestations_publication_pulls_array
    check (jsonb_typeof(publication_pulls) = 'array') not valid;
