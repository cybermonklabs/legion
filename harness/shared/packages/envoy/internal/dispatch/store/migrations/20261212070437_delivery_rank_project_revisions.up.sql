set local lock_timeout = '500ms';
create table delivery_rank_project_revisions (
  project_key text primary key,
  revision bigint not null
);

create function delivery_rank_advance_project(key text) returns void language sql as $$
  insert into delivery_rank_project_revisions (project_key, revision) values (key, 1)
  on conflict (project_key) do update set revision = delivery_rank_project_revisions.revision + 1;
$$;
