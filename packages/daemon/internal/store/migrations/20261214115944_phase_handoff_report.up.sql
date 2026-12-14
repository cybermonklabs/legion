-- 20261214115944_phase_handoff_report.up.sql — the daemon writes a phase's handoff record itself,
-- so a phases row keeps the report it wrote and the session it wrote it for, and no longer the
-- record a role last named.
--
-- phases.handoff_report is the body of the Dispatch handoff record the daemon wrote for the role's
-- completion of its current phase, the report that completion carried, and
-- phases.handoff_session the session the record was written for, the completing claim's
-- (record.PhaseRow.HandoffReport, HandoffSession). Both are text, '' on every row this migration
-- finds: no record before this release was written by the daemon, so none of them has a report the
-- row could hold. The next worker's task carries both with the record's version and head
-- (workflow's startReport), and both are cleared wherever handoff_record is.
--
-- phases.last_handoff is dropped. It held the record a role last named, so a completion naming it
-- again could be refused HANDOFF_NOT_NEW; a completion now names no record, the daemon writes a new
-- one for each completion it takes, and nothing reads the column. Its values are dropped with it,
-- with no conversion: the projects move to this release while paused.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with every daemon of the database stopped and before the
-- release before starts, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v
-- ON_ERROR_STOP=1. It adds last_handoff again, '' on every row, which the release before reads as
-- a role that has named no record yet, drops the two columns with the reports they hold, and
-- deletes this migration's row, so the version the store reports is that release's own again and
-- store.apply runs this file again at the roll-forward.
--
-- begin;
-- alter table phases add column if not exists last_handoff text not null default '', drop column if exists handoff_report, drop column if exists handoff_session;
-- delete from schema_version where version = 20261214115944;
-- commit;
alter table phases
	add column handoff_report text not null default '',
	add column handoff_session text not null default '',
	drop column last_handoff;
