-- 20261126011110_memory_kills.up.sql — the memory kills of each project's issue pods, kept for the
-- kills signal of admission by signals, and the moment the daemon began keeping each input of a
-- signal.
--
-- Adds two tables written by admit's keepSignalFacts:
--   - memory_kills: one row per issue-pod memory kill (record.Store.KeepMemoryKill,
--     signals.KillsAt, shimwire.LauncherMemoryKill), indexed by (project, at).
--   - signal_inputs: one row per project and signal input recording kept_since
--     (record.Store.BeginSignalInput, record.Store.SignalInputStatus).
--
-- Every time is written by the daemon, never by a column default: a kill's is the moment its
-- report names (memory_kills.at), and kept_since is the daemon's clock's.
--
-- The migration adds two tables and changes none that an earlier release reads, so a daemon of the
-- release before runs over the migrated database, as a rollback leaves it: it keeps no kill and
-- moves no row. That is also what makes the rows wrong after a roll-forward: signal_inputs still
-- says the kills were kept from the first upgrade on, while no kill of the time the release before
-- ran was kept, so for up to an hour after the roll-forward the kills signal would count too few
-- kills as if it held them all.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with every daemon that shares the database stopped and before
-- the release before starts, through psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1. The tables hold
-- the rows of every project of the database, so every daemon of it moves together. The release
-- before needs none of it, since it names neither table; it is owed to the roll-forward. The delete
-- is what makes the version the store reports, its highest recorded row (store.SchemaVersionTx),
-- that release's own again, and at the roll-forward store.apply finds no row of this version and
-- runs this file again, which creates the tables anew; the drops are what let it run again at all.
-- The roll-forward's first boot then writes each project's kept_since anew, so the kills signal
-- reads as not recorded for the hour after it, rather than as a count that misses kills. What the
-- drops cost is the kills of that hour, which the signal could not have counted whole anyway.
--
-- begin;
-- drop table if exists memory_kills;
-- drop table if exists signal_inputs;
-- delete from schema_version where version = 20261126011110;
-- commit;
create table memory_kills (
    project  text        not null check (project <> ''),
    guard    text        not null check (guard <> ''),
    sequence bigint      not null check (sequence >= 1),
    at       timestamptz not null,
    cause    text        not null check (cause in ('', 'guard-agent', 'kernel', 'kernel-protected')),
    no_role  boolean     not null,
    primary key (project, guard, sequence)
);
create index memory_kills_by_time on memory_kills (project, at);
create table signal_inputs (
    project    text        not null check (project <> ''),
    input      text        not null check (input <> ''),
    kept_since timestamptz not null,
    primary key (project, input)
);
