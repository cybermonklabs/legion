-- Keep each task's explicit merge veto when the daemon rolls back.
-- A rollback past the issue-plans migration drops that table and clears this version.
--
-- It carries no way back: older daemons ignore the column, and dropping it would lose the vetoes.
alter table plan_tasks add column if not exists merge_veto boolean not null default false;
