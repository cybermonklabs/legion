-- 20261206230001_claim_waits.up.sql — the waits a phase worker declares, one standing wait per
-- claim, each kept with its end once it has one (dispatch://INFRA-2040 R2, R3, R4).
--
-- A row is one declaration: the claim that made it (project, claim_token) on its issue and role,
-- the issue's generation and phase and the role's phases row entry it was declared at, the entry
-- of the task the claim had taken (taken_entry), the session it was declared in, what the worker
-- waits on (waiting_on) and when the wait's time comes (wake_at). id is minted by the daemon. A
-- standing wait has no end; an ended one carries when it ended, its cause and the fact that
-- ended it (ended_at, end_cause, ended_by), and is never written again.
--
-- The wait is a table of its own, not a column of claims: putClaim writes every column of
-- claims a claim's machine holds in memory, and clears the activity columns on every write that
-- moves the launch generation, so a wait kept there would be put back from memory or lost at a
-- relaunch. Only record's own statements write this table, each in the transaction of the fact
-- that declares or ends a wait (record.Postgres.DeclareWait, EndWait), and keeping the ended
-- rows keeps the count of how each wait ended.
--
-- claim_waits_standing is what holds one standing wait per claim: a second row of the same claim
-- with no end is refused, so a declaration ends the standing row (cause replaced) before it
-- inserts its own, and the claim's reads (readRoleClaims) find at most one.
--
-- Earlier builds of this branch numbered this migration below main's 20261127193428, and then
-- 20261129050000, above main's newest at the forward merge of 2026-11-29. The forward merge of
-- 2026-12-06 moved it, with this change's two other migrations, 20261206230100_wait_due_kind and
-- 20261206230200_pending_delivery_gate_message, above main's newest again,
-- 20261205174728_release_cyber_policy_holds. No deployment ran an older version. A database a
-- build of this branch migrated before this merge records the older version, and it is a test's
-- own, to make again.
--
-- The release before this one names the table in no statement, so it reads and writes around it,
-- and a daemon rolled forward again finds the rows as they stood: the table needs no restore.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with every daemon of the database stopped and before the
-- release before starts, through psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1. It is run at every
-- rollback to a release before dispatch://INFRA-2040: this is the lowest version of its three, so
-- a rollback past any of them is a rollback past this one. The ways back of a rollback run newest
-- first, so this one runs after the ways back of 20261206230200_pending_delivery_gate_message and
-- 20261206230100_wait_due_kind, and before the way back of
-- 20261205174728_release_cyber_policy_holds and every migration below it that the rollback runs.
-- The release before decodes an outbox payload strictly (record.DecodeOutboxPayload,
-- DisallowUnknownFields, and the validation that decode runs), and it knows neither a supervise
-- start's waitId (record.SuperviseRequest.WaitID, the mark of the start of a wait's own task) nor
-- the wake kind wait_time (pods.WakeWaitTime, the wake of a released worker at its wait's time), so
-- it would fail each such row at every attempt, and its issue's lifecycle lane behind it. The
-- block keeps each such start, its task and its resume row, so the role still comes back: it
-- rewrites the wake kind of a start of a wait's time to backstop, which the release before knows
-- and which is what such a wake is to it, the daemon bringing the role back on its own with no
-- message or settlement behind it, and takes off its wakeDetail, which the release before would
-- read as a backstop's detail to render that task again (store's retellStarts); with none, the
-- task is kept as it is, as an earlier daemon's start's is. Then it takes the waitId mark off every
-- supervise row. It keeps this version's row: the table stands, and a roll-forward that ran this
-- file again would fail creating it. What the way back costs is the marks: after the roll-forward
-- such a start still queued is a start like any other, which the outbox no longer finishes unsent
-- while a newer wait of its claim stands, and its resume's kind stays wait_time while its start's
-- reads backstop. The outbox holds the rows of every project that shares the database, so every
-- daemon of one database moves back, and forward, together.
--
-- begin;
-- update outbox set payload = jsonb_set(payload - 'wakeDetail', '{wakeKind}', '"backstop"') where kind = 'supervise' and payload->>'wakeKind' = 'wait_time';
-- update outbox set payload = payload - 'waitId' where kind = 'supervise' and payload ? 'waitId';
-- commit;
create table claim_waits (
  id text primary key,
  project text not null,
  claim_token text not null,
  issue text not null,
  role text not null,
  generation bigint not null,
  phase text not null,
  phase_entry bigint not null,
  taken_entry bigint not null,
  session text not null,
  waiting_on text not null check (length(btrim(waiting_on)) > 0),
  wake_at timestamptz not null,
  declared_at timestamptz not null,
  ended_at timestamptz,
  end_cause text,
  ended_by text);
create unique index claim_waits_standing on claim_waits (project, claim_token) where ended_at is null;
