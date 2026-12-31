-- 20261230232303_issue_versions.up.sql — the version of an issue's row (record.Issue.RowVersion), and the revision of Dispatch
-- that its recorded priorities come from (record.Issue.PrioritySeq).
--
-- issues.row_version counts the writes of the columns that a write of the whole row (record's putIssueSQL) sets from its
-- copy. A write of the whole row raises it, and so does a statement that sets one of those columns alone. A transaction
-- writes the whole row only over the version that its copy was read from, since an older copy would put back what another
-- transaction changed meanwhile. A statement that sets other columns, such as the mark of a stop or the time of the last
-- move, leaves it.
--
-- issues.priority_seq holds the sequence, in the issue's Dispatch event log, of the event or the read that showed the
-- priorities the row holds (priority, resolved_known, resolved_priority and priority_from), or 0 where no writer said it.
-- Events and listings reach the daemon in no fixed order, and issues.last_dispatch_seq does not order them: a listing
-- records the priority of a running issue and leaves that sequence, since no event of the listing's status was applied.
-- A priority shown at an older revision than this one is not recorded. A listing that shows the recorded priorities again
-- raises the revision.
--
-- The release before names each column of issues it reads and writes (record's issueColumns and putIssueSQL), so it
-- neither reads nor writes these two, and its insert takes their defaults. A priority that release records would keep the
-- revision this release wrote for an earlier one, and its writes raise no version. So the way back drops both columns: run
-- it with every daemon of the database stopped and before the release before starts. A roll forward adds them again, with
-- version 1 and revision 0 on every row, which every later event and listing passes.
--
-- begin;
-- alter table issues drop column if exists row_version, drop column if exists priority_seq;
-- delete from schema_version where version = 20261230232303;
-- commit;
alter table issues
    add column row_version bigint not null default 1,
    add column priority_seq bigint not null default 0;

-- Evidence for the pull-request daemon rollback check (INFRA-10310). Do not merge.
