-- 20261130205627_check_state_serials.up.sql — the serials of the check.state_changed events the
-- daemon applied, which the move of a tested issue waits on.
--
-- Dispatch counts each issue's check.state_changed events from 1, one counter across all its heads
-- (intake.DispatchCheckState.Serial), and a test record carries the serial through which Dispatch
-- had published the states the tester's results changed (phases.states_serial, migration
-- 20261130205628_phase_verdict_gone). check_state_serials holds one row for each issue and each
-- serial the daemon applied (record.Store.PutCheckStateSerial), and the testing move decides only
-- once it holds every serial from the lowest held through the record's
-- (record.Store.StatesFenceReached), since below that fence the states held may be the ones from
-- before the tester's results.
--
-- The update sets every issue's cursor of the boot's catch-up of check states
-- (issues.check_states_seq, migration 20261130161825_check_states_seq) back to 0. A boot of the
-- release before raised it past each state event it read, and that release recorded no serial, so
-- without the update this release's catch-up would read only the events after it and hold no
-- serial of an event an earlier boot read: a test record whose states all came before the upgrade
-- would then wait on an empty table until another state event of its issue arrived. With it, this
-- release's first boot reads each issue's event log from the start and holds the serial of every
-- state event in it. It applies each state again, which takes no state back, since a state and a
-- head's set are kept only over a lower sequence (record.Store.PutCheckState, PutCheckSet), and it
-- costs that boot one fact transaction for each state event of each issue it reads. A null cursor
-- already reads as 0 (record.Postgres.CheckStatesSeqs).
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists. The release before this one names no such table, so it runs on the
-- database this one migrated, during a roll or a rollback. The drop and the delete of this
-- migration's row go together, and are owed to the roll-forward rather than to the release before,
-- which needs neither: with the table gone and the row deleted, store.apply finds no row of this
-- version and runs this file again, which creates the table empty and sets every cursor back to 0
-- again, so the roll-forward's first boot holds every serial again, those of the events the
-- release before read among them. The way back, run with this release's daemon stopped and before
-- the release before starts, through psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1:
--
-- begin;
-- drop table if exists check_state_serials;
-- delete from schema_version where version = 20261130205627;
-- commit;
create table check_state_serials (
  issue text not null,
  serial bigint not null check (serial > 0),
  primary key (issue, serial));
update issues set check_states_seq = 0 where check_states_seq > 0;
