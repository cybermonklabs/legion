-- A retry must send the same body under the same key, even if an earlier answer was lost.
-- The old artifact field cannot be reconstructed without a backup. Its removal
-- does not change the message body. Stop the daemon before clearing the version.
--
-- begin;
-- delete from schema_version where version = 20261223113345;
-- commit;

update outbox set payload = payload - 'artifact'
where kind = 'dispatch_message' and payload ? 'artifact';
