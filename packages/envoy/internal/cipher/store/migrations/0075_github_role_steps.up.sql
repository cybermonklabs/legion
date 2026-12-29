create table github_role_steps (
  enrollment_id uuid primary key references enrollments(id) on delete cascade,
  step text not null,
  role text not null,
  active boolean not null
);

alter table requests add column github_role_step text;
