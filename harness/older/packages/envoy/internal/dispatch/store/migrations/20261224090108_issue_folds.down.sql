set local lock_timeout = '500ms';

drop trigger issue_folds_insert on public.issues;
drop trigger issue_folds_update on public.issues;
drop trigger issue_folds_delete on public.issues;
drop trigger issue_folds_truncate on public.issues;
drop function public.issue_folds_write();
drop function public.issue_folds_truncate();
drop function public.issue_fold(text);
drop table public.issue_folds;
delete from public.schema_migrations where version = 20261224090108;
