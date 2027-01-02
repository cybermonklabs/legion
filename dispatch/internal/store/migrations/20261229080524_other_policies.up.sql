set local lock_timeout = '500ms';
lock table "public"."anchor_artifact_spelling_fill",
  "public"."duty_lease_generations",
  "public"."issue_folds",
  "public"."issue_last_event",
  "public"."issues_never_appended",
  "public"."outbox_role_undelivered_notes",
  "public"."search_builtin_ranking",
  "public"."workflow_run_launch_seals",
  "public"."workflow_run_launches",
  "public"."workflow_run_reports"
  in access exclusive mode nowait;
alter table only "public"."anchor_artifact_spelling_fill" enable row level security;
create policy dispatch_row_security on "public"."anchor_artifact_spelling_fill" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."anchor_artifact_spelling_fill" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."anchor_artifact_spelling_fill" from dispatch_app;
alter table only "public"."duty_lease_generations" enable row level security;
create policy dispatch_row_security on "public"."duty_lease_generations" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."duty_lease_generations" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."duty_lease_generations" from dispatch_app;
alter table only "public"."issue_folds" enable row level security;
create policy dispatch_row_security on "public"."issue_folds" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."issue_folds" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."issue_folds" to dispatch_open using (true) with check (true);
alter table only "public"."issue_last_event" enable row level security;
create policy dispatch_row_security on "public"."issue_last_event" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."issue_last_event" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."issue_last_event" to dispatch_open using (true) with check (true);
alter table only "public"."issues_never_appended" enable row level security;
create policy dispatch_row_security on "public"."issues_never_appended" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."issues_never_appended" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."issues_never_appended" to dispatch_open using (true) with check (true);
alter table only "public"."outbox_role_undelivered_notes" enable row level security;
create policy dispatch_row_security on "public"."outbox_role_undelivered_notes" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."outbox_role_undelivered_notes" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."outbox_role_undelivered_notes" from dispatch_app;
alter table only "public"."search_builtin_ranking" enable row level security;
create policy dispatch_row_security on "public"."search_builtin_ranking" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_builtin_ranking" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_builtin_ranking" from dispatch_app;
alter table only "public"."workflow_run_launch_seals" enable row level security;
create policy dispatch_row_security on "public"."workflow_run_launch_seals" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."workflow_run_launch_seals" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."workflow_run_launch_seals" to dispatch_open using (true) with check (true);
alter table only "public"."workflow_run_launches" enable row level security;
create policy dispatch_row_security on "public"."workflow_run_launches" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."workflow_run_launches" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."workflow_run_launches" to dispatch_open using (true) with check (true);
alter table only "public"."workflow_run_reports" enable row level security;
create policy dispatch_row_security on "public"."workflow_run_reports" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."workflow_run_reports" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."workflow_run_reports" to dispatch_open using (true) with check (true);
