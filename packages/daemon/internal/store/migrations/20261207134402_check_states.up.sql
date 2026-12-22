-- 20261207134402_check_states.up.sql — the daemon keeps the newest state of each before_merge
-- check at each head of an issue, and each head's set of checks, from Dispatch's
-- check.state_changed (intake.DispatchCheckState).
--
-- check_states holds one row for each issue, repository, head and check: the check's state (yes,
-- no or unknown), why it is not yes, the roles whose pass counts there and the ci.case of a check
-- CI proves (record.HeldCheckState). check_state_sets holds one row for each issue, repository and
-- head: the head's whole set of checks, empty for a head with no check. Each row keeps dispatch_seq,
-- the sequence of the event that wrote it in the issue's Dispatch event log, and a write at a lower
-- sequence changes nothing (record.Store.PutCheckState, PutCheckSet), so an event delivered late,
-- behind a newer one, never takes a state back. Nothing deletes a row of either table.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists. The release before names neither table, so it runs with them in place.
-- Run the way back that closes this header, its last paragraph (migrations.WayBack), with every
-- daemon of the database stopped and before the earlier release starts, in its place among the
-- ways back of the rollback ("The ways back a rollback runs" in docs/kubernetes/the-ways-back-a-rollback-runs.md).
-- It drops both tables and deletes this migration's version row.
--
-- The drops and the delete of this migration's row go together, and are owed to the roll-forward
-- rather than to the release before, which needs none of them. With the tables gone and the row
-- deleted, store.apply finds no row of this version and runs this file again, which creates the
-- tables empty. Without the way back, the rows this release held stand, and the roll-forward's
-- catch-up of check states holds the state events the release before took as no fact, which come
-- after its cursor. With it, and with the way back of 20261207134403_check_states_seq, which runs
-- with it, the roll-forward's catch-up reads each issue's event log after a cursor of 0 and holds
-- that issue's states again: the recorded issues that are not done and do not linger at the boot,
-- before the durable consumers start, and every other issue Dispatch's listing names once they
-- run. A rollback past this migration runs the way back of 20261220145249_check_state_serials
-- first, which drops check_state_cursors, the cursors of the issues the store holds no row of.
--
--   begin;
--   drop table if exists check_states;
--   drop table if exists check_state_sets;
--   delete from schema_version where version = 20261207134402;
--   commit;
create table check_states (
  issue text not null,
  repo text not null,
  head text not null,
  check_id text not null,
  state text not null check (state in ('yes', 'no', 'unknown')),
  reason text not null default '',
  roles text[] not null default '{}',
  ci_case text not null default '',
  dispatch_seq bigint not null check (dispatch_seq > 0),
  primary key (issue, repo, head, check_id));
create table check_state_sets (
  issue text not null,
  repo text not null,
  head text not null,
  checks text[] not null default '{}',
  dispatch_seq bigint not null check (dispatch_seq > 0),
  primary key (issue, repo, head));
