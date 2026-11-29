-- 20261129060709_plan_step_leave_session_dropped.up.sql — the session a step's agent leaves,
-- carried into the records this release reads and then dropped (record's plan.go and outbox.go).
--
-- plan_steps.leave_session (20261128145833_plan_step_agent) is the session the claim of a step's
-- agent must not resume, where that agent took a name a key's agent held in an earlier generation,
-- and each start of that agent carries it as the key `leaveSession` of its supervise row. The
-- release before writes both. The first step of a run on the project's default steps gives an
-- agent of those steps with no key the name a key's agent held, and writes the session that name's
-- claim records then, the key's, as that step's leave_session (workflow's leaveKeySessions); every
-- start of that agent carries it (workflow's started), and the claim forgets its session at that
-- start where it still records it (supervise's revive). This release writes neither:
-- record.NameAgents gives no agent a name a key held, and a claim begins a new session where the
-- agent the start names (record.SuperviseRequest.Agent) is not the agent the claim records as its
-- session's (claims.session_agent, 20261128190001_claim_session_agent, and
-- supervise.Claim.SessionOfAnotherAgent). So this release neither reads nor writes the column or
-- the key, and the drop below takes the column away. A database that ran 20261128145833 in its
-- first form, which added plan_steps.agent alone, holds no such column, so the drop names it
-- `if exists`, and that database ends with the columns every other one does.
--
-- Before the drop, the block carries each leave into those two records, which show none of it.
-- A start the release before queued names no agent, so it takes the session its claim holds
-- whatever agent the claim records. And the claim records, from 20261128190001's fill, the agent
-- the plan's rows give its name, which is the default step's own where that step's start was kept,
-- so a start this release writes for that agent, which names it, takes that session too. Either way
-- the default step's agent would resume the key's session, which the release before wrote it to
-- leave. The block's first update records, on each claim whose session a plan_steps row of its
-- issue holds as leave_session where that row holds the claim's name (the token's last part,
-- claim.Token.Cut), the agent of the key that held the name: `key:<key>` from plan_key_names, which
-- holds every name a key's agent held (20261128145833). Its second update names, on each queued
-- supervise start that carries a non-empty leaveSession and names no agent, the agent of its step
-- in the identity plan.Agent.ID gives it (`key:<key>` where the row names a key,
-- `step:<place>:<task>` where it names none): the row of its issue at its generation and role that
-- holds that session, the first by task and place. The start of that agent then finds the claim's
-- session another agent's, begins a session of its own, as the release before's leave did, and
-- records that agent as its session's. A claim whose session no row holds to leave, one that left
-- the key's session already, keeps what it records. The block runs only where the column stands,
-- which the second form of 20261128145833 added with plan_key_names, so it passes over a database
-- of the first form.
--
-- The update takes the key `leaveSession` off each queued supervise row that carries it and leaves
-- every other key. This release decodes an outbox payload strictly (record.DecodeOutboxPayload,
-- DisallowUnknownFields), so a start carrying the key would fail its decode at every attempt, and
-- so would every read of its role's runs (record.Store.RoleRuns decodes the queued supervise rows of
-- each run it reads). The update is owed to this release.
--
-- The release before this one names leave_session in each read and write of plan_steps (record's
-- PutPlan, Plan, PlanStepsOf and CarryPlan), so after the drop a daemon of that release fails each
-- of them; it also refuses the key `agent` the block writes on a queued start. So every project's
-- daemon on the database moves past this file together, and a rollback runs the way back below
-- before the earlier image starts.
--
-- What the drop costs is a leave whose row is gone. Where a later version of the plan replaced the
-- step's row before the upgrade, the block finds nothing to carry: a start of its agent that the
-- release before queued names no agent, the claim keeps the agent the fill gave it, and that start,
-- like the next start of the agent the claim records, takes the session the claim holds.
--
-- There is no down file. This directory keeps none, so the way back is the one transaction that
-- closes this header, its last paragraph (migrations.WayBack), run with every project's daemon on
-- the database stopped, before the earlier image is pinned and before the way back of
-- 20261128190001_claim_session_agent. It adds the column again, at the empty string on every row,
-- which the release before reads as no session to leave, and deletes this migration's version row.
-- The column is owed to the release before, whose plan reads and writes name it, and the deleted
-- row to the roll forward, which then runs this file again. A rollback past
-- 20261128145833_plan_step_agent, whose way back drops the column again, runs this way back first:
-- left recorded, this version would keep the roll forward from dropping the column that migration
-- adds again. The block and the update need no way back of their own: the release before reads a
-- start without leaveSession as one that leaves no session, and the way back of 20261128190001,
-- which runs next, drops claims.session_agent and takes `agent` off each queued supervise row. What
-- the way back costs is each leave the block carried: a start it named that is still queued at the
-- rollback reaches the release before with neither key, and resumes the session its claim holds.
--
-- begin;
-- alter table plan_steps add column leave_session text not null default '';
-- delete from schema_version where version = 20261129060709;
-- commit;
do $$
begin
  if exists (select 1 from pg_attribute where attrelid = 'plan_steps'::regclass and attname = 'leave_session' and not attisdropped) then
    update claims c set session_agent = 'key:' || k.agent_key
    from plan_key_names k
    where k.issue = c.issue and k.name = substring(c.token from '^legion-[^-]+-[^-]+-[^-]+-(.+)$')
      and exists (select 1 from plan_steps s
        where s.issue = c.issue and s.agent = k.name and s.leave_session <> '' and s.leave_session = c.session);
    update outbox o set payload = o.payload || jsonb_build_object('agent', a.agent)
    from (select distinct on (q.id) q.id,
        case when s.agent_key <> '' then 'key:' || s.agent_key else 'step:' || s.position || ':' || s.task end as agent
      from outbox q
      join plan_steps s on s.issue = q.issue and s.generation::text = q.payload->>'generation'
        and s.role = q.payload->>'role' and s.leave_session = q.payload->>'leaveSession'
      where q.kind = 'supervise' and q.payload->>'leaveSession' <> '' and coalesce(q.payload->>'agent', '') = ''
      order by q.id, s.task, s.position) a
    where a.id = o.id;
  end if;
end
$$;
update outbox set payload = payload - 'leaveSession' where kind = 'supervise' and payload ? 'leaveSession';
alter table plan_steps drop column if exists leave_session;
