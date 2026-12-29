-- 20261220022005_claim_answered_model.up.sql — keep the model a retired claim's machine named last.
--
-- A retired claim's write keeps the model that answered last in its session (store.upsertClaim,
-- supervise.Claim.AnsweredModel), so the record of a step that ends after the daemon evicted the
-- claim's machine names the model the held machine named. The nullable column adds no value to
-- existing rows and does not rewrite claims: PostgreSQL changes only its catalog. The previous
-- release neither reads nor writes it. Each model carries the claim's session, state and
-- generation as the writing release saved them, and a read drops a model whose claim has since
-- moved to another session, state or generation (store.scanClaim): a write of the previous
-- release, which leaves the column as it stands, makes the model it did not update stale.
--
-- To roll back, with every daemon of this database stopped, run this transaction before the old
-- release starts. It removes the kept models and makes the migration run again on roll-forward:
--
-- begin;
-- alter table claims drop column if exists answered_model;
-- delete from schema_version where version = 20261220022005;
-- commit;

alter table claims add column answered_model jsonb;
