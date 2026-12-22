-- 20261222043503_pause_stops_of_the_controller.up.sql — an operator's pause records its stop of
-- the controller.
--
-- A person stops the project's controller by pausing its project (design row 32 of
-- dispatch://INFRA-3570): an operator's pause asks the controller's live claim to stop as it asks
-- every other (store.Pause.HoldsController), and records that stop as it records every other. The
-- controller's claim names no issue, so its stop names none either: the check on
-- project_pause_stops.issue admits an empty issue for the controller's role alone. The
-- controller's own pause asks no stop of the controller.
--
-- The release before writes no stop of no issue, and none of its readers names one. Its way back
-- deletes every stop of no issue and puts back the check this file widens. The controller's
-- pause_stop rows run under that release as they do here, finding no stop to end, so they stay.
--
-- begin;
-- delete from project_pause_stops where issue = '';
-- alter table project_pause_stops drop constraint project_pause_stops_issue_check;
-- alter table project_pause_stops add constraint project_pause_stops_issue_check check (issue ~ '^[A-Z][A-Z0-9]*-[0-9]+$');
-- delete from schema_version where version = 20261222043503;
-- commit;
alter table project_pause_stops drop constraint project_pause_stops_issue_check;
alter table project_pause_stops add constraint project_pause_stops_issue_check
  check (issue ~ '^[A-Z][A-Z0-9]*-[0-9]+$' or (issue = '' and role = 'controller'));
