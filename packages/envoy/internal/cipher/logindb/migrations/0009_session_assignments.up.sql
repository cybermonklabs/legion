-- Where each workload session runs, as its owner registered it at Envoy (internal/workloadsession): the
-- listener writes a row on the owner's registration, and the listener and the NATS auth service admit a
-- session only where its row says it runs. version counts the session's moves; each NATS connection of a
-- session carries the label session/version of the row it was admitted under, so the connection cut that a
-- move writes in its own transaction (nats_cuts, kind assignment) ends the old assignment's connections.
-- A move's row is admitted only from in_force_at, the move's commit plus the hold, and only once that cut
-- is finished.
create table session_assignments (
	session text collate "C" primary key,
	principal text not null,
	runtime text not null check (runtime in ('actor', 'pod')),
	issuer text not null,
	account text not null,
	workload_uid text not null,
	thumbprint text not null,
	generation bigint not null check (generation >= 0),
	version bigint not null check (version > 0),
	owner text not null,
	released boolean not null,
	set_at timestamptz not null,
	in_force_at timestamptz not null
);

-- The login's migrations run in a transaction (Migrate leaves none of a stopped run's changes), where
-- CONCURRENTLY is refused, and a non-transactional migration holds one concurrent index statement, so the
-- swept index's drop and its build could not commit together. nats_cuts keeps a finished cut for a day only
-- (ends.Sweep), so each build is short.
-- squawk-ignore require-concurrent-index-creation
create index nats_cuts_open_assignments on nats_cuts (session) where finished_at is null and kind = 'assignment';

-- A cut of an assignment is swept a day after it finished, as a cut of a token or a path is (ends.Sweep).
-- squawk-ignore require-concurrent-index-deletion
drop index nats_cuts_swept;
-- squawk-ignore require-concurrent-index-creation
create index nats_cuts_swept on nats_cuts (finished_at) where finished_at is not null and kind in ('token', 'path', 'assignment');
