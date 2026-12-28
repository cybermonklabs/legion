-- Check-run reporting is separate from the name-level ordering fence because two workflows
-- can use the same check name. Null leaves existing rows untouched and means no report.
--
-- It carries no way back: earlier releases name their columns and ignore this reporting slot.
alter table pull_requests add column check_run_report jsonb;
