-- Run by hand, after the image is rolled back past this migration: the release before reads
-- neither table and neither column.
drop view pull_request_serving_window_checks;
drop table pull_request_event_window_checks;
drop function pull_request_event_window_checks_cause();
drop view ci_lane_serving;
alter table ci_check_suites drop column created_at;
alter table ci_check_runs drop column check_suite_created_at;
drop table ci_lane_head_holds;
drop table ci_lane_covers;
drop table ci_lane_controls;
