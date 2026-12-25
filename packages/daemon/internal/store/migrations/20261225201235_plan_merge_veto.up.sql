-- It carries no way back: leave the column in place so stored merge vetoes survive a daemon rollback.
alter table plan_tasks add column merge_veto boolean not null default false;
