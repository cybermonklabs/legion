-- begin;
-- drop trigger if exists messages_tree_fence on messages;
-- drop trigger if exists messages_truncate_fence on messages;
-- drop trigger if exists worker_event_ids_tree_fence on worker_event_ids;
-- drop trigger if exists worker_event_ids_truncate_fence on worker_event_ids;
-- delete from schema_version where version = 20261224055525;
-- commit;
create trigger messages_tree_fence after insert or update or delete on messages
  for each row execute function legion_tree_fence('exclusive');
create trigger messages_truncate_fence before truncate on messages
  for each statement execute function legion_tree_fence();

create trigger worker_event_ids_tree_fence after insert or update or delete on worker_event_ids
  for each row execute function legion_tree_fence('exclusive');
create trigger worker_event_ids_truncate_fence before truncate on worker_event_ids
  for each statement execute function legion_tree_fence();
