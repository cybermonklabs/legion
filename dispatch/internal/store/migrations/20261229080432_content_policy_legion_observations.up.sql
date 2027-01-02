-- Stored-key policies restrict legion_observations without locking another existing table.
set local lock_timeout = '3s';
alter table only "public"."legion_observations" enable row level security;
create policy dispatch_row_security on "public"."legion_observations" to dispatch_app using ((("project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project" is null and ((select public.dispatch_viewer_open()))))) with check ((("project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."legion_observations" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."legion_observations" to dispatch_open using (true) with check (true);
