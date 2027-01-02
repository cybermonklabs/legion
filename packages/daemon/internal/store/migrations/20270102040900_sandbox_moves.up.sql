-- 20270102040900_sandbox_moves.up.sql — the record of each old Agent Sandbox that a project's move onto
-- Agent Substrate actors takes.
--
-- A row names one old Sandbox by its UID, which Kubernetes gave it and never gives another. phase is
-- how far its move has come: listed, drained, fenced, saved, deleted, in that order. The daemon writes a
-- phase only after the act before it, and only over the phase it read (package sandboxmove), so a daemon
-- that restarts takes each Sandbox up again where it stopped. record is the move's whole record, as
-- sandboxmove.Record encodes it: the fence time, the work pushed or rescued, the controller's
-- conversation as the session store holds it, the saved reports with no answer, the newest write the
-- move read, and why the move holds the Sandbox.
-- project is in capitals, as issues.project holds it. A row of kind issue names its issue; no other
-- row does.
--
-- The table carries the write fence of the exclusive class (record/fence_test.go): the store writes it
-- in transactions of its own, which hold no tree keys.
--
-- The way back. An older daemon does not read this table, and a daemon of the Sandbox runtime starts
-- an issue's pod again over a Sandbox whose move is not finished. Stop the rollback while a row is at
-- listed, drained or fenced with a Sandbox that still stands and holds work no push carried: read the
-- row's record first. A row at saved or deleted names work that is on GitHub, or a controller whose
-- conversation the session store holds, and the way back drops it with the rest.
-- 1. Stop every daemon that shares the database.
-- 2. List the rows whose move is not finished:
--      select project, sandbox, kind, issue, phase, record->>'Held' from sandbox_moves where phase <> 'deleted';
-- 3. For each, read the record and the Sandbox; carry its work out by hand if it holds any.
-- 4. Run the way back.
--
-- begin;
-- drop table sandbox_moves;
-- delete from schema_version where version = 20270102040900;
-- commit;
create table sandbox_moves (
    sandbox_uid text        primary key check (sandbox_uid <> ''),
    project     text        not null check (project ~ '^[A-Z][A-Z0-9]*$'),
    sandbox     text        not null check (sandbox <> ''),
    kind        text        not null check (kind in ('issue', 'controller', 'cache', 'probe', 'unknown')),
    issue       text        not null default '',
    phase       text        not null check (phase in ('listed', 'drained', 'fenced', 'saved', 'deleted')),
    record      jsonb       not null,
    created_at  timestamptz not null default clock_timestamp(),
    updated_at  timestamptz not null default clock_timestamp(),
    constraint sandbox_moves_issue check ((kind = 'issue') = (issue <> ''))
);
create index sandbox_moves_project on sandbox_moves (project, sandbox);
create trigger sandbox_moves_tree_fence after insert or update or delete on sandbox_moves
    for each row execute function legion_tree_fence('exclusive');
create trigger sandbox_moves_truncate_fence before truncate on sandbox_moves
    for each statement execute function legion_tree_fence();
