// Package runfence builds the SQL that reads whether a particular workflow run still stands.
package runfence

type SQLScope struct {
	Issue        string
	Generation   string
	Claim        string
	Phase        string
	PlanTask     string
	Role         string
	Entry        string
	ReportedJoin string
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
