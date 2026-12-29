-- 20261201074923_fleet_alert_lines.up.sql — open alert lines that a daemon reads at its next boot.
--
-- Each row represents one open alert line: its project, the case's word (the line's `case`
-- attribute), and the claim the line names ('' for a case of the whole project).
-- Through the daemon's store adapter, internal/fleetalert's Writer inserts the row when it writes
-- the line and deletes the row when the caller ends the case. At the daemon's boot, the Writer
-- reads the project's rows so that it does not write a second line for a case still open.
--
-- There is no down file: migrations here are forward-only. The release before this one names no
-- such table, so it reads no row and leaves every row as it stands. Rolling back needs no
-- statement. After a roll forward, a row for a case that ended while an earlier release ran still
-- reads as open until the caller of that case closes it.
--
-- It carries no way back: rolling back needs no statement, since the release before this one names
-- no such table.
create table fleet_alert_lines (
	project text not null,
	case_word text not null,
	claim_token text not null default '',
	opened_at timestamptz not null default now(),
	primary key (project, case_word, claim_token)
);
