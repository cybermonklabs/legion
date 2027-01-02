set local lock_timeout = '500ms';
drop index public.delivery_runs_kind_created_or_started;
drop index public.delivery_runs_head;
drop index public.delivery_runs_pull_request;
drop index public.delivery_runs_run;
