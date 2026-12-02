-- 20261202160500_branch_refusals.up.sql — the refusal for good of an issue's branch row, which the
-- state names (record's BranchRefusal).
--
-- branch_refusals holds, for each issue and generation, the first issue_branch row refused for
-- good: the row's id, whether it created or moved the branch, the refusal's kind, the row's error
-- as the row kept it, and when. The table keeps one refusal for each issue and generation, its
-- primary key, so a second refused row of the same generation finds the first already recorded
-- (record's RefuseBranch), and a later branch row of the issue clears its records
-- (ClearBranchRefusals). Every database the upgrade finds holds none: no release before this one
-- ended a branch row on a refusal. Its version stands above 20261202072600_task_copies. It writes
-- no list of a constraint, outbox_kind_check, defects_kind_check and issues_phase_check among them,
-- so the lists the migrations below it wrote stay the last word on any database. The notice kind
-- branch-refused is a value of a notice row's payload, which no constraint lists.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack). Run it with every project's daemon on that
-- database stopped. A rollback past 20261202072600_task_copies or 20261201223438_merged_new_work
-- runs it before the way back of either, since the ways back of a rollback run newest first. It
-- deletes the unsent branch-refused notices, which the release before does not decode, drops the
-- table, and deletes this migration's schema_version row, so the roll forward applies this file
-- again. Each statement runs again with no error.
--
-- begin;
-- delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'branch-refused';
-- drop table if exists branch_refusals;
-- delete from schema_version where version = 20261202160500;
-- commit;
create table branch_refusals (
  issue text not null references issues (key) on delete cascade,
  generation bigint not null check (generation >= 1),
  row_id bigint not null,
  branch_write text not null check (branch_write in ('create', 'move')),
  kind text not null check (btrim(kind) <> ''),
  reason text not null,
  refused_at timestamptz not null,
  primary key (issue, generation));
