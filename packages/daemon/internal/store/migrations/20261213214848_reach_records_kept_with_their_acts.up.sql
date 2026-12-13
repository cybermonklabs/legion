-- A held message must remain bound to the session and step it waited for, so a later session
-- or another task of the same role cannot receive its stale copy. Legacy holds carry no binding
-- until the new code establishes one. The relaunch generation distinguishes its successor from
-- later ordinary launches.
--
-- This migration carries no way back: the previous release names none of these additive
-- columns and leaves their values untouched.
alter table outbox add column held_at timestamptz;
alter table outbox add column held_session text not null default '';
alter table outbox add column held_step jsonb;
alter table claims add column relaunch_generation bigint;
