-- The old executor did not record when it first posted. A retry or an unfinished
-- lease may already have sent the key, so use creation as its earliest possible
-- post time. That can expire an uncertain post early, but cannot reopen its window.
--
-- Stop the daemons and reconcile uncertain message posts before dropping the
-- first-attempt marker. After rollback an old daemon cannot read that marker.
--
-- begin;
-- alter table outbox drop column if exists first_message_post_at;
-- delete from schema_version where version = 20261223211939;
-- commit;

alter table outbox add column first_message_post_at timestamptz;

update outbox set first_message_post_at = created_at
where (attempts > 0 or lease_token <> '')
  and (kind = 'dispatch_message'
       or (kind = 'dispatch_status' and (payload->>'reason' <> '' or payload->>'kind' = 'reassert')));
