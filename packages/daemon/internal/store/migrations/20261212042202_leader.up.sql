-- 20261212042202_leader.up.sql — the leader epoch of each project, which fences a deposed daemon's
-- writes.
--
-- A daemon's boot takes the next epoch of its project after the project hold and the migrations
-- (platform/pg's TakeEpoch): it writes epoch 1 for a project with no row, and one more for each
-- later boot, and clears boot, which the boot's record then sets to its daemon_boot id. Each write
-- transaction of a daemon takes the gate's shared lock and reads its project's epoch in its opening
-- batch, and one that reads another epoch than its daemon took rolls back and stops that daemon.
-- The migration inserts no row: several projects' daemons can share one database, and each
-- project's first take writes its own.
--
-- It carries no way back: a release before this one reads and writes no leader table, so a
-- rollback leaves the table standing and unused.
create table leader (
    project text primary key,
    epoch bigint not null,
    boot bigint
);
