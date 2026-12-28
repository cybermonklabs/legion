-- These timestamps do not change the due time.
-- Roll back only after every daemon using the database has stopped. An older
-- daemon does not read these timestamps; dropping them keeps queued effects
-- and their retry times intact.
--
-- begin;
-- alter table outbox drop column failing_since, drop column lease_slot_admitted_at, drop column hold_released_at, drop column deferred_until;
-- delete from schema_version where version = 20261228193502;
-- commit;

alter table outbox add column failing_since timestamptz,
    add column lease_slot_admitted_at timestamptz, add column hold_released_at timestamptz,
    add column deferred_until timestamptz;
