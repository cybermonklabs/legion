-- 20261220145249_check_state_serials.up.sql — the serials of the check.state_changed events the
-- daemon applied, which the move of a tested issue waits on.
--
-- Every daemon of one database moves to this release, and back from it, together. Migration
-- 20261220145250_phase_verdict_gone rewrites every project's queued phase-finished step notices
-- from `verdict` to `step_verdict`, a form the release before refuses (its outbox decoder sets
-- DisallowUnknownFields and has no `step_verdict` field), and its ways back drop
-- `phases.states_serial`, `phases.return_to` and `phases.failed_tasks`, which this release reads
-- for every project. So this is not a rolling upgrade: stop every daemon of the database before
-- the migration, and start the earlier release only after the full set of ways back has run.
--
-- Dispatch counts each issue's check.state_changed events from 1, one counter across all its heads
-- (intake.DispatchCheckState.Serial), and a test record carries the serial through which Dispatch
-- had published the states the tester's results changed (phases.states_serial, migration
-- 20261220145250_phase_verdict_gone). check_state_serials holds one row for each issue and each
-- serial the daemon applied (record.Store.PutCheckStateSerial), and the testing move decides only
-- once it holds every serial from 1 through the record's (record.Store.StatesFenceReached), since
-- below that fence the states held may be the ones from before the tester's results.
--
-- The update sets every issue's cursor of the boot's catch-up of check states
-- (issues.check_states_seq, migration 20261207134403_check_states_seq) back to 0. A boot of the
-- release before raised it past each state event it read, and that release recorded no serial, so
-- without the update this release's catch-up would read only the events after it and hold no
-- serial of an event an earlier boot read: a test record whose states came before the upgrade
-- would then wait for serials that no read after the cursor finds. With it, this release's first
-- boot reads each issue's event log from the start and holds the serial of every state event in
-- it. It applies each state again, which takes no state back, since a state and a head's set are
-- kept only over a lower sequence (record.Store.PutCheckState, PutCheckSet), and it costs that boot
-- one fact transaction for each state event of each issue it reads. A null cursor already reads as
-- 0 (record.Postgres.CheckStatesSeqs).
--
-- check_state_cursors holds that cursor for each issue the store has no issues row of, whose state
-- events the daemon holds all the same, so the boot reads such an issue's log after its own cursor
-- too and passes over an issue whose cursor reached the last sequence Dispatch's listing names
-- (record.Store.CheckStatesSeqs, SetCheckStatesSeq: the greater of the issue's row and this
-- table's). Nothing prunes it: it keeps one row for each issue whose log the boot has read without
-- an issues row.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with every daemon of the database stopped and before the
-- release before starts, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v
-- ON_ERROR_STOP=1. The release before names neither table. The drops and the delete of this
-- migration's row go together, and are owed to the roll-forward rather than to the release before,
-- which needs none of them: with the tables gone and the row deleted, store.apply finds no row of
-- this version and runs this file again, which creates both tables empty and sets every cursor back
-- to 0 again, so the roll-forward's first boot holds every serial again, those of the events the
-- release before read among them. It runs twice with no error.
--
-- begin;
-- drop table if exists check_state_serials;
-- drop table if exists check_state_cursors;
-- delete from schema_version where version = 20261220145249;
-- commit;
create table check_state_serials (
  issue text not null,
  serial bigint not null check (serial > 0),
  primary key (issue, serial));
create table check_state_cursors (issue text primary key, seq bigint not null check (seq >= 0));
update issues set check_states_seq = 0 where check_states_seq > 0;
