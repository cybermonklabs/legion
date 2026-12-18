-- 20261212070919_claim_wake_place.up.sql — keep a stopped launch's pacing position.
--
-- The nullable column adds no value to existing rows and does not rewrite claims. The previous
-- release neither reads nor writes it. Each position carries the claim's state and generation as
-- the writing release saved them (store.upsertClaim), and a read drops a position whose claim
-- has since moved to another state or generation (store.scanClaim): a write of the previous
-- release, which leaves the column as it stands, makes the position it did not update stale.
--
-- To roll back, with every daemon of this database stopped, run this transaction before the old
-- release starts. It removes the saved positions and makes the migration run again on roll-forward:
--
-- begin;
-- alter table claims drop column if exists wake_place;
-- delete from schema_version where version = 20261212070919;
-- commit;

alter table claims add column wake_place jsonb;
