-- 20261203094524_issue_last_event.up.sql — the id of each issue's newest event, in a table of its
-- own, with the two indexes that hold it in the order the /api/v2 issue list reads it.
--
-- INFRA-7548: the /api/v2 issue list's changed_after cursor reads issues in the order of their
-- newest event's id without reading the event log, and each /api/v2 issue-list item answers that
-- id. A row holds an issue's key, its project's key (an issue's project never changes) and the
-- largest events.id of its events; an issue with no event has no row. The row goes with its issue
-- (on delete cascade), as the rows of the other tables keyed on issues(key) do, and no code
-- changes an issue's key.
--
-- The id is kept apart from issues so that every write of issues stays what it was before it:
-- the append's update of an issue (events.Broker.QueueAppendWithLogins) changes no column an
-- index of issues covers, so it can be a heap-only (HOT) update, which an indexed column on
-- issues made it no longer, and the index writes each append owes fall on this table's indexes.
--
-- issue_last_event_last_event_id holds (last_event_id, key), the order changed_after= reads across
-- every project, and issue_last_event_project_last_event_id holds (project_key, last_event_id,
-- key), the same order within one project. The table is new and holds no row, so each index is a
-- plain create index in the migration's transaction, which reads no row.
--
-- The foreign key takes SHARE ROW EXCLUSIVE on issues for the migration's short transaction, so a
-- write of an issue waits for it, under the runner's lock_timeout (pgmigrate.LockTimeout, 5 s).
-- 20261203094525_events_issue_last_event creates the statement triggers on events that keep the
-- table for every writer of an event, events.Broker.QueueAppendWithLogins writes it in the
-- statement that appends the event, and store.FillIssueLastEventIDs writes the row of each issue
-- whose events were stored before those triggers, in committed batches at boot before the server
-- listens.
--
-- An earlier release serving beside this build neither reads nor writes the table, and
-- 20261203094525's insert trigger keeps it for the events that release appends.
create table issue_last_event (
  key text primary key references issues(key) on delete cascade,
  project_key text not null,
  last_event_id bigint not null
);

create index issue_last_event_last_event_id on issue_last_event (last_event_id, key);

create index issue_last_event_project_last_event_id on issue_last_event (project_key, last_event_id, key);
