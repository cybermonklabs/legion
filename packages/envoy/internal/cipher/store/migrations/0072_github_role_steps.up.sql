-- The daemon changes this row using the launcher identity of the enrollment.
-- An ended step stays as the fence for later updates. A replacement enrollment starts empty.
create table github_role_steps (
  enrollment_id uuid primary key references enrollments(id) on delete cascade,
  step text not null,
  role text not null,
  active boolean not null
);

alter table requests add column github_role_step text;
