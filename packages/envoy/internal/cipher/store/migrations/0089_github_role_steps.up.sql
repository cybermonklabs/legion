create table github_role_steps (
  enrollment_id uuid primary key references enrollments(id) on delete cascade,
  step text not null,
  role text not null,
  active boolean not null,
  app_id bigint not null default 0 check (app_id >= 0)
);

create table github_role_step_ends (
  enrollment_id uuid not null references enrollments(id) on delete cascade,
  step text not null,
  primary key (enrollment_id, step)
);

alter table requests add column github_role_step text;
