-- 20261211013535_text_tree_builds.up.sql
-- One row for each build that reads display trees: its stamped build commit (the empty string for
-- an unstamped build), the display parser version it reads, and when it last started. Every boot
-- inserts or updates its build's row. Retention reads the most recently started other build's
-- version to keep the trees a rolling deploy or rollback reads. A build that does not record
-- itself, one before this release, gets a row with a null version, its version unknown, when its
-- fleet announced it in server_build_announcements or a process of it is seen in
-- server_processes; while the most recently started other build is such a row, retention keeps
-- the two newest versions the table holds.
--
-- This is a new table; the previous release never reads or writes it, so it rolls beside this one.
create table text_tree_builds (
    build_commit text primary key,
    version bigint,
    last_started timestamptz not null default now()
);
