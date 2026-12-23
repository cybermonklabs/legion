-- The overdue gauge tracks a row's first failure and the slot grant that its
-- current lease claimed under. Neither timestamp changes the row's due time.
-- Roll back only after every daemon using the database has stopped. An older
-- daemon does not read these timestamps; dropping them keeps queued effects
-- and their retry times intact.
--
-- begin;
-- alter table outbox drop column failing_since, drop column lease_slot_admitted_at;
-- delete from schema_version where version = 20261223072644;
-- commit;

alter table outbox add column failing_since timestamptz, add column lease_slot_admitted_at timestamptz;
