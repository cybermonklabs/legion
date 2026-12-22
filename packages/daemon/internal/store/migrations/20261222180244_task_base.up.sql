-- plan_tasks.base is the base a task's pull request was given at its first step's start
-- (record.PlanTask.Base, record.Store.KeepTaskBase), which record.StoredPlan.BaseOf reads from then
-- on, so a later version that changes the needs of a started task moves no pull request. A null
-- base, every row an earlier release wrote and every task that has not started, is derived from the
-- task's needs as before. Nothing is back-filled.
--
-- alter table plan_tasks drop column if exists base;

alter table plan_tasks add column base text;
