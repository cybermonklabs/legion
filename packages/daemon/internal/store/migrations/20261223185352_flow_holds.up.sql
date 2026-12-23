-- An older daemon does not read this table and can serve with it in place.
-- Way back, with all daemons sharing the database stopped:
-- begin;
-- drop table if exists project_flow_holds_changes;
-- delete from schema_version where version = 20261223185352;
-- commit;

create table project_flow_holds_changes (
  id bigserial primary key,
  project text not null check (project ~ '^[A-Z][A-Z0-9]*$'),
  holds boolean not null,
  by_kind text not null check (by_kind in ('operator', 'controller')),
  by_session text not null,
  reason text not null check (btrim(reason) <> ''),
  changed_at timestamptz not null,
  check ((by_kind = 'controller') = (by_session <> ''))
);
create index project_flow_holds_changes_latest on project_flow_holds_changes(project,id desc);
create trigger project_flow_holds_changes_tree_fence after insert or update or delete on project_flow_holds_changes
  for each row execute function legion_tree_fence('exclusive');
create trigger project_flow_holds_changes_truncate_fence before truncate on project_flow_holds_changes
  for each statement execute function legion_tree_fence();
