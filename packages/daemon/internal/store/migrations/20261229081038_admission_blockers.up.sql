-- 20261229081038_admission_blockers.up.sql — the blockers Dispatch showed of each project's issues.
--
-- Dispatch's typed answer says whether an issue can take a slot. For an issue that answer decides,
-- the daemon clears the copy of the issue's links (dispatch_issues.blockers), since admission, holds
-- and slot returns read that copy as authority. observed keeps, by issue key, the unfinished blockers
-- the same answer showed and its revision (record.VisibleBlockers), so the state can name them. No
-- admission decision reads this table: Dispatch can refuse an issue and show none of its blockers.
--
-- One row holds a project's issues, and only a holder of the admission lock writes it. A row for each
-- issue, or columns on dispatch_issues, would make an admission pass lock rows that an issue's own
-- fact locks before it asks for the admission lock.
--
-- A project starts with no row. The first admission pass that reads Dispatch writes it.
--
-- It carries no way back: an older daemon does not use this table, and a later upgrade's first
-- admission pass replaces what the row holds of every issue it reads.
create table admission_blockers (
    project text primary key,
    observed jsonb not null
);
