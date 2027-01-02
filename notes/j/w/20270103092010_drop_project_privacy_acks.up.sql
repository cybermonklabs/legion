set local lock_timeout = '500ms';
lock table public.projects in access exclusive mode;
lock table public.project_privacy_acks in access exclusive mode nowait;
-- squawk-ignore ban-drop-table
drop table public.project_privacy_acks;
