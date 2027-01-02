set local lock_timeout = '500ms';
lock table "public"."route_roster_session_projects",
  "public"."session_projects",
  "public"."session_reached_projects"
  in access exclusive mode nowait;
alter table only "public"."route_roster_session_projects" enable row level security;
create policy dispatch_row_security on "public"."route_roster_session_projects" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."route_roster_session_projects" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."route_roster_session_projects" from dispatch_app;
alter table only "public"."session_projects" enable row level security;
create policy dispatch_row_security on "public"."session_projects" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."session_projects" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."session_projects" from dispatch_app;
alter table only "public"."session_reached_projects" enable row level security;
create policy dispatch_row_security on "public"."session_reached_projects" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."session_reached_projects" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."session_reached_projects" from dispatch_app;
