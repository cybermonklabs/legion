-- claim.retired.stop_marked: each retired claim that carries the write mark of its stop
-- (retired_at_write_mark > 0), read on the store before the upgrade's migrations, with the reason
-- the target build could or could not start it again with no new start written.
--
-- 20261225235303 drops the mark and 20261225235304 turns every retired claim into a queued one,
-- so a stop is lost only where a target path starts that queued claim with no new start.
-- First match, in this order:
--   S1  the claim's issue is out of the workflow (triage, icebox, backlog, done): reported.
--   R1  boot and project resume (workflow queuedPhaseOwnersOf): the issue has an open step, not
--       held and not the architect's, of its current generation, whose worker is this claim.
--   R2  admission's owed entry (admit owedOf): an open run of the issue's current generation with
--       an entry, issue and root in the workflow, root handed over, whose worker is this claim.
--   R3  a message to a root architect (workflow sessionWake): an architect claim with a session,
--       on the root of its tree, the root in the workflow, the root's architect claim.
--   S2  in the workflow and none of R1, R2, R3: reported.
-- R1, R2 and R3 refuse. stopped_at is read through to_jsonb because 20261225235259 drops the
-- column before the boot reads this again in the transaction of 20261225235303: null there.
with marked as (
	select c.token, c.issue, c.role, c.project, c.session, c.tree as claim_tree,
		(to_jsonb(c)->>'stopped_at')::timestamptz as stopped_at,
		'legion-' || c.project || '-' || lower(c.issue) || '-' || c.role as own_token
	from claims c
	where c.state = 'retired' and c.retired_at_write_mark > 0
), placed as (
	select m.*, i.key is not null as known, i.generation, i.tree, i.linger_until is not null as lingers,
		coalesce(case when i.phase = 'held' then i.held_from end, i.phase) as stands_at,
		exists (select 1 from issue_plans l where l.issue = i.key and l.generation = i.generation) as planned,
		coalesce(i.status in ('triage', 'icebox', 'backlog', 'done'), false) as out_of_workflow,
		coalesce(r.status not in ('triage', 'icebox', 'backlog', 'done'), false) as root_in_workflow,
		coalesce(r.handed_over, false) as root_handed_over
	from marked m
	left join issues i on i.key = m.issue
	left join issues r on r.key = i.tree
), judged as (
	select p.*,
		p.known and p.role <> 'architect' and (exists (
			select 1 from plan_tasks t
			where t.issue = p.issue and t.generation = p.generation
				and t.state in ('running', 'held') and t.step_wait = ''
				and (p.token = p.own_token or exists (select 1 from step_starts s
					where s.issue = p.issue and s.run = 'open' and s.claim = p.token)))
			or not p.planned and p.token = p.own_token
				and p.stands_at in ('step', 'planning', 'implementing', 'testing', 'reviewing', 'accepting', 'retro', 'merging'))
		as r1,
		p.known and p.root_in_workflow and p.root_handed_over and (exists (
			select 1 from step_starts s
			where s.issue = p.issue and s.run = 'open' and s.generation = p.generation and s.entry > 0
				and (s.claim = p.token or p.token = p.own_token))
			or p.role = 'architect' and p.token = p.own_token)
		as r2,
		p.known and p.role = 'architect' and p.session <> '' and p.claim_tree = p.issue
			and not p.lingers and p.token = p.own_token
		as r3
	from placed p
)
select j.token, j.issue, j.role,
	case
		when j.out_of_workflow then 'S1'
		when j.r1 then 'R1'
		when j.r2 then 'R2'
		when j.r3 then 'R3'
		else 'S2'
	end as reason,
	j.stopped_at
from judged j
order by j.issue, j.token
