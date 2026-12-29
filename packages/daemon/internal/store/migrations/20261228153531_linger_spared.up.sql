-- 20261228153531_linger_spared.up.sql — the members of a lingering tree its close leaves as they run.
--
-- A stop of a tree root R leaves some members of R's tree as they stand: a member whose claim of the
-- stop already stood, one that has run again since on its own move, and one that joined R's tree
-- after the stop's move (workflow.WithStopJoinedAfter), which Dispatch's stop did not reach. R's
-- leave starts R's linger (workflow's beginLinger), which skips those members, the set its caller
-- fences. The linger's close at its deadline (lingerExpired) closes R's tree: a tree_close of each
-- member's claims, a workspace removal of each member and the end of each member's flow run. That
-- close would end the run of a member the stop left running. beginLinger writes one row for each
-- fenced member of R's tree, keyed by R and R's generation at the linger, and the linger's close of
-- that generation leaves each member it names that no stop holds as it runs.
--
-- A row of an earlier generation of R names a linger that has ended, and no reader reads it again.
-- issue references issues, so a row does not outlive its member. The table carries the write fence
-- every issue-scoped table carries (legion_tree_fence over its issue column, and the BEFORE TRUNCATE
-- fence), which record/fence_test.go's census requires: each row belongs to one member of R's tree
-- and is written in a transaction that holds that tree.
--
-- A rollback past this migration runs its way back first, the last paragraph of this header
-- (migrations.WayBack), with every daemon of the database stopped. It drops the table, which takes
-- its two fence triggers with it, and deletes this migration's version row, so a roll forward runs
-- this file again. The release before never reads or writes the table; its linger's close then
-- closes every member again, as before this release. Each statement runs again with no error.
--
-- begin;
-- drop table if exists linger_spared;
-- delete from schema_version where version = 20261228153531;
-- commit;

create table linger_spared (
  issue      text   not null references issues(key) on delete cascade,
  root       text   not null,
  generation bigint not null,
  primary key (issue, root, generation)
);
create trigger linger_spared_tree_fence after insert or update or delete on linger_spared
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger linger_spared_truncate_fence before truncate on linger_spared
  for each statement execute function legion_tree_fence();
