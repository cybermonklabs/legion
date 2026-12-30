-- An older broker can replace the step without updating its App ID.
alter table github_role_steps
  add column app_id bigint not null default 0 check (app_id >= 0),
  add column app_id_step text not null default '';
