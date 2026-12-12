-- 20261211234937_state_snapshot_parts.up.sql — the body parts of the state snapshots the daemon
-- published, which its stream budget counts.
--
-- state_snapshot_parts is store.StateSnapshotParts: one row for each body part of an answer to a
-- Dispatch snapshot request that the daemon published, or was about to publish, on its project's
-- state lane. project is the Dispatch project key, request_id the request the part answers, part
-- its number from 1, bytes the most the part takes on the notification stream (the daemon's
-- snapshotPartStored), and published_at the moment on the daemon's clock it counted the part,
-- just before its publish. The daemon counts an answer's parts in one transaction before it
-- publishes the first of them, and only where the count of its project's parts with them stays at
-- or under its budget (store.Store.ReserveStateSnapshotParts), so a daemon that stops mid-answer
-- has counted every part it may have published. A part whose publish never went out is taken off
-- again (store.Store.ForgetStateSnapshotParts), and a part leaves the count once the stream has
-- surely dropped it, which the same reserving transaction deletes. Daemons of several projects can
-- share the database, and each counts and deletes only its own project's rows. The index serves
-- the reserving transaction's delete and sum of one project's rows.
--
-- It carries no way back: the release before this one names no such table, so it reads no row and
-- writes none, and a rollback needs no statement. The table and its rows stand through the
-- rollback, and after the roll forward the count still holds every part the rows name.
create table state_snapshot_parts (
  project text not null,
  request_id uuid not null,
  part integer not null check (part >= 1),
  bytes bigint not null check (bytes > 0),
  published_at timestamptz not null,
  primary key (project, request_id, part)
);
create index state_snapshot_parts_project_published on state_snapshot_parts (project, published_at);
