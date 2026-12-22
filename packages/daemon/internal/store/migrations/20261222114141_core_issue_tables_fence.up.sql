-- 20261222114141_core_issue_tables_fence.up.sql — the write fence of each issue's obligation table.
--
-- 20261222113925_core_issue_tables split the composed workflow's project obligation table into one
-- row per issue (core_issue_tables), which only an apply to that issue writes, under its issue's
-- tree key. 20261222035058_tree_fence does not list that table. This gives core_issue_tables the
-- trigger of the issue class, keyed by its issue column, as core_live_obligations has: a write of an
-- issue's table under tree keys that do not hold the issue's tree raises LGT01 and runs again
-- exclusive (treelock.Next). The project's outage row (core_obligation_tables) and its outage
-- origins stay open: the outage row is the project's, read and written under its own row lock by
-- whichever tree's apply reaches an outage step.
-- The statement trigger refuses TRUNCATE under any fence, since truncation is not scoped to
-- the transaction's held trees or projects and does not fire the row trigger.
--
-- The table is new in the same release as this migration, so no daemon of an earlier release
-- writes it, and the trigger's ShareRowExclusive lock waits on no writer of another release.
--
-- Way back, with every daemon sharing this database stopped, before the way back of
-- 20261222113925_core_issue_tables, which drops the table:
--
-- begin;
-- drop trigger if exists core_issue_tables_truncate_fence on core_issue_tables;
-- drop trigger if exists core_issue_tables_tree_fence on core_issue_tables;
-- delete from schema_version where version = 20261222114141;
-- commit;
set local lock_timeout = '500ms';

create trigger core_issue_tables_tree_fence after insert or update or delete on core_issue_tables
  for each row execute function legion_tree_fence('issue', 'issue');

create trigger core_issue_tables_truncate_fence before truncate on core_issue_tables
  for each statement execute function legion_tree_fence();
