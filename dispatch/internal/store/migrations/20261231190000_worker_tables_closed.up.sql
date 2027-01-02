set local lock_timeout = '500ms';
lock table "public"."embedding_window_membership_owed",
  "public"."embedding_window_membership_repair",
  "public"."meaning_vectors_stale_sweep",
  "public"."task_run_starts_fill_unreadable"
  in access exclusive mode nowait;
alter table only "public"."embedding_window_membership_owed" enable row level security;
create policy dispatch_row_security on "public"."embedding_window_membership_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."embedding_window_membership_owed" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."embedding_window_membership_owed" from dispatch_app;
alter table only "public"."embedding_window_membership_repair" enable row level security;
create policy dispatch_row_security on "public"."embedding_window_membership_repair" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."embedding_window_membership_repair" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."embedding_window_membership_repair" from dispatch_app;
alter table only "public"."meaning_vectors_stale_sweep" enable row level security;
create policy dispatch_row_security on "public"."meaning_vectors_stale_sweep" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."meaning_vectors_stale_sweep" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."meaning_vectors_stale_sweep" from dispatch_app;
alter table only "public"."task_run_starts_fill_unreadable" enable row level security;
create policy dispatch_row_security on "public"."task_run_starts_fill_unreadable" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."task_run_starts_fill_unreadable" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."task_run_starts_fill_unreadable" from dispatch_app;
