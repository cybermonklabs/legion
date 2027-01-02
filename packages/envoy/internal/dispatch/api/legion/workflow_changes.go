package legion

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type workflowChangesQuery struct {
	Day string `query:"day" required:"true"`
}

type workflowChangesV2 struct {
	Changes []workflowChangeV2 `json:"changes" nullable:"false"`
}

type workflowChangeV2 struct {
	Node      string    `json:"node"`
	Kind      string    `json:"kind" enum:"plan,acceptance"`
	Issue     string    `json:"issue"`
	ChangedAt time.Time `json:"changed_at"`
}

var workflowChangesStatement = `
	select n.id, case n.kind when 'plan' then 'plan' else 'acceptance' end, i.key, t.at
	from workflow_tuples t
	join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
	join issues i on i.key = n.attributes ->> 'issue'
	where t.at >= $1 and t.at < $2
	  and (n.kind = 'plan' or n.kind = 'step' and n.attributes ->> 'role' = 'acceptance' and ` + access.WorkflowWriterClause("n.made_by", "$3") + `)
	  and ` + access.ProjectClause("i.project_key", "$3") + `
	union
	select a.id::text, 'acceptance', i.key, run.changed_at
	from (
		select s.issue_key, s.id, s.started_at, false
		from workflow_task_attempts s
		where s.started_at >= $1 and s.started_at < $2
		union all
		select r.issue_key, r.run_id, e.created_at, true
		from events e
		join workflow_run_reports r on r.issue_key = e.issue_key and r.id::text = e.payload ->> 'receipt' and r.state in ('accepted', 'applied')
		where e.created_at >= $1 and e.created_at < $2 and e.type = '` + report.Event + `' and not exists (
			select from events earlier
			where earlier.issue_key = e.issue_key and earlier.type = '` + report.Event + `'
			  and earlier.payload ->> 'receipt' = e.payload ->> 'receipt' and earlier.seq < e.seq
		)
		union all
		select l.issue_key, l.run_id, ` + workflowstore.LaunchEndedAt("l") + `, true
		from workflow_run_launches l
		left join workflow_run_reports r on r.issue_key = l.issue_key and r.run_id = l.run_id and r.state in ('accepted', 'applied')
		where ` + workflowstore.LaunchEndedAt("l") + ` >= $1 and ` + workflowstore.LaunchEndedAt("l") + ` < $2 and l.launch = coalesce(r.launch, (
			select max(newest.launch) from workflow_run_launches newest
			where newest.issue_key = l.issue_key and newest.run_id = l.run_id
		)) and not exists (
			select from events e
			where e.issue_key = l.issue_key and e.type = '` + report.Event + `' and e.payload ->> 'receipt' = r.id::text
		)
	) run (issue_key, id, changed_at, ended)
	join workflow_task_attempts a on a.issue_key = run.issue_key and a.id = run.id
	join issues i on i.key = a.issue_key
	left join workflow_nodes n on n.kind = 'step' and n.id = a.id::text and n.attributes ->> 'issue' = a.issue_key
	where coalesce(n.attributes ->> 'role', a.task ->> 'role') = '` + workflowstore.RoleAcceptance + `'
	  and ` + workflowstore.AttemptStarted("a.issue_key", "a.id") + `
	  and (n.id is null or run.ended and n.attributes ->> 'ended_at' is null and ` + access.WorkflowWriterClause("n.made_by", "$3") + `)
	  and (a.team_project in ('', i.project_key) or ` + access.ProjectClause("a.team_project", "$3") + `)
	  and ` + access.ProjectClause("i.project_key", "$3") + `
	order by 4, 2, 1`

func (s *Server) getWorkflowChanges(w http.ResponseWriter, r *http.Request) {
	changes, ok := readVisibleDay[workflowChangeV2](s.Server, w, r, core.V2Query[workflowChangesQuery](r).Day, workflowChangesStatement)
	if !ok {
		return
	}
	for i := range changes {
		changes[i].ChangedAt = changes[i].ChangedAt.UTC()
	}
	routing.WriteJSON(w, http.StatusOK, workflowChangesV2{Changes: changes})
}
