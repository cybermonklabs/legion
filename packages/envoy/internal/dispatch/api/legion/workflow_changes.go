package legion

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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

// The issue's key is computed before it is compared: under a row policy PostgreSQL searches the index of issues only with a
// value that it already has.
var workflowChangesStatement = `
	select distinct n.id, case n.kind when 'plan' then 'plan' else 'acceptance' end, i.key, t.at
	from workflow_tuples t
	join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
	cross join lateral (select n.attributes ->> 'issue' as key offset 0) planned
	join issues i on i.key = planned.key
	where t.at >= $1 and t.at < $2
	  and (n.kind = 'plan' or n.kind = 'step' and n.attributes ->> 'role' = 'acceptance' and ` + access.WorkflowWriterClause("n.made_by", "$3") + `)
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
