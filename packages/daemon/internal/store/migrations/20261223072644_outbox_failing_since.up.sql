-- Roll back only after every daemon using the database has stopped. An older
-- daemon does not read the first-failure timestamp; dropping it leaves every
-- queued effect and its retry time intact.
--
-- begin;
-- alter table outbox drop column failing_since;
-- delete from schema_version where version = 20261223072644;
-- commit;

alter table outbox add column failing_since timestamptz;
