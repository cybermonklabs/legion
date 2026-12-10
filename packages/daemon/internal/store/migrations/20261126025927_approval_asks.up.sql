-- 20261126025927_approval_asks.up.sql — the asks of each project's issues, each issue's assignee
-- and the project's default assignee, kept for the approvals signal of admission by signals.
--
-- Adds three tables for the approvals signal (signals.WaitsOnDefault, signals.NextAsk), written
-- by admit's keepSignalFacts (record.Store.KeepAskEvent, KeepIssueAssignee, KeepDefaultAssignee,
-- KeepApprovalsRead):
--   - approval_asks: one row per ask (record.ApprovalAsk), with a partial index on open rows so
--     reads stay bounded by open asks while closed rows fence older redeliveries.
--   - approval_assignees: one row per issue (record.IssueAssignee).
--   - approval_default_assignees: one row per project (record.ApprovalsRead, DefaultAssigneeSeq).
--
-- Every time is written from Dispatch's own times, never by a column default.
--
-- The migration adds three tables and changes none that an earlier release reads, so a daemon of
-- the release before runs over the migrated database, as a rollback leaves it: it keeps nothing
-- here and moves no row.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with every daemon that shares the database stopped and before
-- the release before starts, through psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1. Dropping the
-- three tables, deleting the approvals row of signal_inputs and deleting this version row lets the
-- roll-forward apply this migration anew, record a fresh kept_since at its first boot, and read the
-- open asks, their issues and the default assignee again at that boot.
--
-- begin;
-- drop table if exists approval_asks;
-- drop table if exists approval_assignees;
-- drop table if exists approval_default_assignees;
-- delete from signal_inputs where input = 'approvals';
-- delete from schema_version where version = 20261126025927;
-- commit;
create table approval_asks (
    project  text    not null check (project <> ''),
    ask      text    not null check (ask <> ''),
    issue    text    not null check (issue <> ''),
    open     boolean not null,
    human    boolean not null,
    asked_of text    not null,
    seq      bigint  not null check (seq >= 1),
    primary key (project, ask)
);
create index approval_asks_open on approval_asks (project) where open;
create table approval_assignees (
    project  text   not null check (project <> ''),
    issue    text   not null check (issue <> ''),
    assignee text   not null,
    seq      bigint not null check (seq >= 1),
    primary key (project, issue)
);
create table approval_default_assignees (
    project  text        primary key check (project <> ''),
    assignee text        not null check (assignee <> ''),
    seq      bigint      not null check (seq >= 0),
    at       timestamptz not null
);
