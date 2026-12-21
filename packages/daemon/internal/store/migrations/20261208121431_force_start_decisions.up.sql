-- 20261208121431_force_start_decisions.up.sql — one immutable decision for each Dispatch Force
-- start request.
--
-- force_start_decisions holds, by the request's id, the decision the project's daemon made on it
-- (record.ForceStartDecision), so a replay of the request reads that decision and decides nothing
-- again. The checks refuse a decision whose request id, project or issue in its JSON is absent,
-- null or different from the row's columns, whose action is not force-start, or whose result state
-- is not started or refused. A trigger refuses every update and delete of a decision. The migration
-- changes no run-permit column.
--
-- The outbox kind force_start_publish, which publishes a decision to Dispatch, is the Go constant
-- record.OutboxKindForceStartPublish alone: 20261207062440_drop_outbox_kinds removed the registry
-- table and its foreign key. The release before leaves force_start_publish rows unrun: none of its
-- outbox lanes lists the kind (record.LaneKinds), and its sweep starts no lane for a kind in no lane
-- (record.Store.UnfinishedLanes). It ignores a new Dispatch Force start request and cannot report a
-- start for it, and a request whose deadline passes before a decision is refused as expired once
-- this release runs again, never started late.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack). Before it, while this release still runs,
-- let the project's daemon publish its pending decisions, as
-- docs/rollbacks/20261208121431_force_start_decisions.md says. Then run it with the project's
-- daemon stopped and before the earlier image is pinned, with <PROJECT> the project's key, through
-- PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1, in its place among the ways
-- back of the rollback ("The ways back a rollback runs" in docs/kubernetes.md). It deletes only
-- that project's publication rows still queued, which abandons those publications. It keeps the
-- table, its decisions and this migration's schema_version row: other projects may still use them,
-- a committed decision is never deleted to let an earlier daemon read it, and a roll forward, which
-- does not run this migration again, answers each replayed request from its stored decision. It
-- undoes no started run and removes no permit, task, phase entry, claim or slot; the way back of
-- 20261208082032_run_permit clears permits. Where the rollback also runs the way back of
-- 20261207062440_drop_outbox_kinds, run this block for every project first: that way back restores a
-- foreign key that refuses any queued force_start_publish row with SQLSTATE 23503. Each statement
-- runs again with no error.
--
-- begin;
-- delete from outbox where kind = 'force_start_publish' and split_part(issue, '-', 1) = '<PROJECT>';
-- commit;
create table force_start_decisions (
 request_id uuid primary key,
 project text not null,
 issue text not null,
 decision jsonb not null,
 check (split_part(issue, '-', 1) = project),
 -- A CHECK passes when its expression is null, so each JSON check below reads an absent key or
 -- JSON null as a failure.
 check (coalesce(decision->'request'->>'request_id' = request_id::text, false)),
 check (coalesce(decision->'request'->>'project' = project, false)),
 check (coalesce(decision->'request'->>'issue' = issue, false)),
 check (coalesce(decision->'result'->>'request_id' = request_id::text, false)),
 check (coalesce(decision->'result'->>'issue' = issue, false)),
 check (coalesce(decision->>'action' = 'force-start', false)),
 check (coalesce(decision->'result'->>'state' in ('started', 'refused'), false))
);

create function keep_force_start_decision() returns trigger language plpgsql as $$
begin
 raise exception 'a force start decision is immutable';
end;
$$;
create trigger force_start_decision_immutable before update or delete on force_start_decisions
 for each row execute function keep_force_start_decision();
