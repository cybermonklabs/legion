set local lock_timeout = '500ms';
lock table "public"."podview_metric_cache",
  "public"."push_deliveries",
  "public"."push_subscriptions",
  "public"."session_moves"
  in access exclusive mode nowait;
alter table only "public"."podview_metric_cache" enable row level security;
create policy dispatch_row_security on "public"."podview_metric_cache" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."podview_metric_cache" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."podview_metric_cache" from dispatch_app;
alter table only "public"."push_deliveries" enable row level security;
create policy dispatch_row_security on "public"."push_deliveries" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."push_deliveries" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."push_deliveries" from dispatch_app;
alter table only "public"."push_subscriptions" enable row level security;
create policy dispatch_row_security on "public"."push_subscriptions" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."push_subscriptions" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."push_subscriptions" from dispatch_app;
alter table only "public"."session_moves" enable row level security;
create policy dispatch_row_security on "public"."session_moves" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."session_moves" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."session_moves" from dispatch_app;
