-- It carries no way back: several saved requests can now share one readiness revision.

alter table task_take_requests drop constraint if exists task_take_requests_pkey;
create index if not exists task_take_requests_by_readiness on task_take_requests (issue, task_key, team_run, readiness_revision);
