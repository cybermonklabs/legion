-- A failed delivery of a recorder that a kept review holds back names that review (its hold)
-- until a delivery's fact commits and deletes the open failure, or until that review is deleted.
-- The intake's redelivery check reads it to forgive one delivery a crash or a stop ended.
--
-- Run the way back with every daemon sharing the database stopped. Removing the column removes
-- only the marker; the failure records and kept facts stay.
--
-- begin;
-- alter table intake_failures drop column if exists held_review_id;
-- delete from schema_version where version = 20261215015540;
-- commit;
alter table intake_failures add column held_review_id bigint references kept_pull_request_facts(id) on delete set null;
create index intake_failures_held_review on intake_failures (held_review_id) where held_review_id is not null;
