// Package runfence builds the SQL that reads whether a particular workflow run still stands.
package runfence

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// SQLScope contains SQL expressions, not values. The caller binds parameters and checks the
// issue's generation. An omitted task, role or entry expression adds no restriction. An expression
// evaluating to an empty task or role or to entry zero also adds none. A nonzero entry is held to
// the entry the run serves (runEntrySQL).
type SQLScope struct {
	Issue        string
	Generation   string
	Claim        string
	Phase        string
	PlanTask     string
	Role         string
	Entry        string
	ReportedJoin string // Optional boolean expression; only work-free starts may set it.
}

// StepRoleCasesSQL is the tail of a SQL CASE over a stored or planned step role. Like
// pods.RunPhase, it adds the owner-acceptance role to the built-in plan roles, gives an empty
// role no phase, and maps a custom role to step.
func StepRoleCasesSQL() string { return stepRoleCasesSQL }

var stepRoleCasesSQL = func() string {
	cases := " when '' then null when '" + string(claim.RoleArchitect) + "' then '" + string(phase.Accepting) + "'"
	for _, role := range plan.BuiltinRolesInOrder() {
		cases += " when '" + role.Name + "' then '" + string(role.Phase) + "'"
	}
	return cases + " else '" + string(phase.Step) + "' end"
}()

// StandsSQL answers whether the selected run still stands, as a correlated boolean expression.
func StandsSQL(scope SQLScope) string {
	return `exists (` + standingRunSQL(scope, eligibilityColumns) + `)`
}

// BoundTaskSQL is the plan task the scope's start is of, as a correlated SQL expression: the scope's
// plan task where it names one; else, where the start keeps an entry, the task of the run of its
// claim whose start raised that entry for its role at the generation (record.Store.RunOfEntry's
// predicate and order); else the one task whose steps its claim ran at the generation
// (record.Store.TasksOfClaim). It is NULL where none binds the start: neither the claim's one open
// run nor the entry such a run carries on from another claim (runEntrySQL) proves whose work it is,
// since a keyed agent's claim runs another task once the start's own has ended. The daemon's
// boundUnnamedTask is the Go statement of the same rule. A caller binds it once (a lateral select)
// and refuses NULL before it fences at it, since an empty plan task adds no restriction.
func BoundTaskSQL(s SQLScope) string {
	entry := entrySelectorSQL(s.Entry)
	return `coalesce(nullif(` + textSelectorSQL(s.PlanTask) + `, ''),
		(select raised.task from step_starts raised where ` + entry + ` > 0 and raised.issue = ` + s.Issue + `
			and raised.generation = ` + s.Generation + ` and raised.claim = ` + s.Claim + `
			and raised.role = ` + textSelectorSQL(s.Role) + ` and raised.entry = ` + entry + `
			order by raised.started_at desc nulls last, raised.starts desc, raised.task, raised.kind, raised.place limit 1),
		(select min(ran.task) from step_starts ran where ran.issue = ` + s.Issue + ` and ran.generation = ` + s.Generation + `
			and ran.claim = ` + s.Claim + ` having count(distinct ran.task) = 1))`
}

// RunSQL selects the sole matching open run and its join metadata, provided the run still stands.
func RunSQL(scope SQLScope) string { return standingRunSQL(scope, `r.*`) }

// Count matches before testing the hold or report, so an ineligible run cannot make an
// ambiguous request stand for another. Only RunSQL needs the whole stored row.
func standingRunSQL(scope SQLScope, columns string) string {
	return `with matching_run as (` + matchingRunsSQL(scope, columns) + ` limit 2)
		select candidate.* from matching_run candidate
		where (select count(*) from matching_run) = 1 and ` + eligibleSQL(scope.ReportedJoin)
}

// RetainedRetroSQL decides phase work kept when a running retro passed into the close or
// merge. NULL means no open retro record, so the caller may check the ordinary phase run.
// False is a refusal by the retro record, including an entry-zero retro that got its own
// task after the close. Phase and ReportedJoin are not used.
func RetainedRetroSQL(s SQLScope) string {
	task, role, entry := textSelectorSQL(s.PlanTask), textSelectorSQL(s.Role), entrySelectorSQL(s.Entry)
	return `(select retro.entry > 0 and retro.agent = ` + s.Claim + `
		and (` + entry + ` = 0 or retro.entry = ` + entry + `)
		and case
			when ` + task + ` <> '' then coalesce((select
				r.generation = retro.generation and r.claim = retro.agent and r.entry = retro.entry
				and (` + role + ` = '' or r.role = ` + role + `)
				from step_starts r where r.issue = retro.issue and r.task = ` + task + ` and r.kind = 'retro' and r.place = 0
				order by r.starts desc limit 1), false)
			when ` + role + ` <> '' then coalesce((select r.kind = 'retro'
				from step_starts r where r.issue = retro.issue and r.generation = retro.generation
					and r.claim = retro.agent and r.role = ` + role + ` and r.entry = retro.entry
				order by r.started_at desc nulls last, r.starts desc, r.task, r.kind, r.place limit 1), false)
			else true
		end from run_retros retro where retro.issue = ` + s.Issue + ` and retro.generation = ` + s.Generation + `
			and retro.opened_at is not null and retro.ended_at is null)`
}

func textSelectorSQL(expr string) string {
	if expr == "" {
		return `''`
	}
	return `coalesce((` + expr + `)::text, '')`
}

func entrySelectorSQL(expr string) string {
	if expr == "" {
		return `0`
	}
	return `coalesce((` + expr + `)::bigint, 0)`
}

const eligibilityColumns = `r.issue, r.generation, r.task, r.place, r.role`

// runEntrySQL is the entry the open run r serves, by the rule a reader of a phase worker's entry
// reads it by (record.EntryRunAt), which every start of the role there names (workflow's
// entryRunOn), the boot's resume of a queued owner among them. It is the entry r's own start
// raised. A run whose start raised none — admission's start of a member's step whose worker it does
// not launch (workflow's startNamedStep), and the boot's run of a step no start of this release
// counted (workflow's OpenUncountedRuns) — carries on an entry raised before it: where its role
// raised an entry in its generation, the latest entry a run of its role raised at its place of its
// task in that generation, 0 where none there did; and where its role raised none in its
// generation, as before a new generation's first raise of the role, the highest entry the role
// raised on the issue, the number that raise rises above (record.RoleEntryRun).
const runEntrySQL = `case when r.entry > 0 then r.entry
		when exists (select 1 from step_starts raised where raised.issue = r.issue and raised.generation = r.generation
			and raised.role = r.role and raised.entry > 0)
		then coalesce((select max(raised.entry) from step_starts raised where raised.issue = r.issue
			and raised.generation = r.generation and raised.task = r.task and raised.kind = r.kind
			and raised.place = r.place and raised.role = r.role), 0)
		else coalesce((select max(raised.entry) from step_starts raised where raised.issue = r.issue
			and raised.role = r.role), 0) end`

func matchingRunsSQL(s SQLScope, columns string) string {
	runPhase := `case r.kind when 'retro' then 'retro' when 'merge' then 'merging'
		when 'step' then case r.role` + stepRoleCasesSQL + ` else null end`
	leadPhase := `case joined.lead_role` + stepRoleCasesSQL
	selectors := ""
	if s.PlanTask != "" {
		task := textSelectorSQL(s.PlanTask)
		selectors += ` and (` + task + ` = '' or r.task = ` + task + `)`
	}
	if s.Role != "" {
		role := textSelectorSQL(s.Role)
		selectors += ` and (` + role + ` = '' or r.role = ` + role + `)`
	}
	if s.Entry != "" {
		entry := entrySelectorSQL(s.Entry)
		selectors += ` and (` + entry + ` = 0 or ` + runEntrySQL + ` = ` + entry + `)`
	}
	return `select ` + columns + `, joined.lead_role, joined.join_reported, joined.state as join_state from step_starts r
		left join lateral (select coalesce(nullif((select lr.role from step_starts lr
				where lr.issue = t.issue and lr.generation = t.generation and lr.task = t.task
					and lr.kind = 'step' and lr.place = t.position
					and (lr.run = 'open' or t.position = any(t.join_reported))
				order by (lr.run = 'open') desc, lr.starts desc limit 1), ''), lead.role) as lead_role, t.join_reported, t.state
			from plan_tasks t
			join plan_steps lead on lead.issue = t.issue and lead.generation = t.generation
				and lead.task = t.task and lead.position = t.position
			where t.issue = r.issue and t.generation = r.generation and t.task = r.task
				and t.running_kind = 'step' and r.kind = 'step' and r.place >= t.position
				and exists (select 1 from plan_steps following where following.issue = t.issue
					and following.generation = t.generation and following.task = t.task
					and following.position = t.position + 1 and following.together)
				and exists (select 1 from plan_steps own where own.issue = t.issue
					and own.generation = t.generation and own.task = t.task and own.position = r.place)
				and not exists (select 1 from plan_steps gap where gap.issue = t.issue
					and gap.generation = t.generation and gap.task = t.task
					and gap.position > t.position and gap.position <= r.place and not gap.together)
		) joined on true
		where r.issue = ` + s.Issue + ` and r.generation = ` + s.Generation + `
		and r.claim = ` + s.Claim + ` and r.run = 'open'
		and (case when joined.lead_role is not null then (` + leadPhase + `)
			else (` + runPhase + `) end) = ` + s.Phase + selectors
}

func eligibleSQL(reportedJoin string) string {
	reported := ""
	if reportedJoin != "" {
		reported = ` or ((` + reportedJoin + `) and candidate.join_state = 'running'
			and candidate.role in ('tester', 'reviewer') and candidate.place = any(candidate.join_reported))`
	}
	return `(candidate.lead_role is null or not candidate.place = any(candidate.join_reported)` + reported + `)
		and not exists (select 1 from plan_tasks t where t.issue = candidate.issue and t.generation = candidate.generation
			and t.task = candidate.task and t.state in ('held', 'stopped'))`
}
