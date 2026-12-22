-- Store the ID of the request that started an open next change, not the order in which it
-- carries reasons. Existing changes have no recorded initiator; do not guess from their reasons.
--
-- Stop the daemon before rollback. The request rows and close-wait records stay as they are.
--
-- begin;
-- alter table issues drop column next_change_request_id;
-- delete from schema_version where version = 20261222121631;
-- commit;
alter table issues add column next_change_request_id bigint check (next_change_request_id > 0);
