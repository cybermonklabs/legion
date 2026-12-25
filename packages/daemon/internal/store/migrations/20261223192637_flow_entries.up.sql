-- begin;
-- drop table if exists flow_held;
-- drop table if exists admission_flow_entries;
-- delete from schema_version where version = 20261223192637;
-- commit;

create table admission_flow_entries (
  id bigserial primary key,
  project text not null,
  at timestamptz not null,
  kind text not null check (kind in ('start', 'hold')),
  issue text not null,
  run_id bigint references flow_runs(id),
  repo text not null,
  in_flight int not null check (in_flight >= 0),
  delivered int not null check (delivered >= 0),
  target_hours text,
  flow_limit text check (flow_limit ~ '^[1-9][0-9]*$'),
  holds_on boolean not null,
  known boolean not null,
  reasons text[] not null,
  force boolean not null,
  resume boolean not null,
  check ((kind = 'start') = (run_id is not null)),
  check (kind = 'start' or not resume),
  check (kind = 'start' or not force),
  check (not (force and resume))
);
create index admission_flow_entries_window on admission_flow_entries(project,at,id);
create trigger admission_flow_entries_tree_fence after insert or update or delete on admission_flow_entries
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger admission_flow_entries_truncate_fence before truncate on admission_flow_entries
  for each statement execute function legion_tree_fence();

create table flow_held (
  project text not null,
  issue text not null,
  repo text not null,
  since timestamptz not null,
  primary key (project,issue)
);
create index flow_held_repository on flow_held(project,repo);
create trigger flow_held_tree_fence after insert or update or delete on flow_held
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger flow_held_truncate_fence before truncate on flow_held
  for each statement execute function legion_tree_fence();
