-- The projects of a pod's BROKER_EXCHANGE_ACCOUNTS or BROKER_EXCHANGE_JOB_ACCOUNTS entry that its
-- role front roles covered when it enrolled (dispatch://INFRA-10531). Under the exchange family of
-- BROKER_ROLE_FRONT_FAMILIES, enroll.Service.Create refuses a pod whose roles do not cover every
-- project its entry maps it to, and writes those projects here. At each later request the pod
-- names only those of its entry's projects that this list holds (requests.Machine.credentialProjects),
-- so an entry that gains a project after the pod enrolled gives it none: the roles decide, and the
-- list can only narrow what they gave.
--
-- It is null for every row written before this migration, for every enrollment a broker writes
-- without the exchange family, and for every enrollment that is not such a pod's. A broker
-- without the exchange family never reads it. Under that family a null names no project, so a pod
-- enrolled before the family turned on names none until it enrolls again.
--
-- It is not enrollments.projects, which holds the projects a person's session or a person's pod
-- named and which every reader of a person's projects reads: this column changes none of them.
--
-- A column with no default adds no row data and reads no row; its check reads every row once,
-- each of them null, under the lock the runner's one transaction already holds.
alter table enrollments add column if not exists role_projects text[];
alter table enrollments add constraint enrollments_role_projects_no_null
  check (array_position(role_projects, null) is null);
