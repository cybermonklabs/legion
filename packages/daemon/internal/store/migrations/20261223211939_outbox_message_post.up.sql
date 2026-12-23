-- Stop the daemons and reconcile uncertain message posts before dropping the
-- first-attempt marker. After rollback an old daemon cannot read that marker.
--
-- begin;
-- alter table outbox drop column if exists first_message_post_at;
-- delete from schema_version where version = 20261223211939;
-- commit;

alter table outbox add column first_message_post_at timestamptz;
