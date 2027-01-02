package legion

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	wire "github.com/sjawhar/envoy/dispatchwire/issuechanges"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type workflowChangesQuery struct {
	Day string `query:"day" required:"true"`
}

type workflowChangesV2 struct {
	Changes []workflowChangeV2 `json:"changes" nullable:"false"`
}

type workflowChangeV2 = wire.WorkflowChangeV2

var workflowChanges = visibleDay[workflowChangeV2]{
	selected: `select node, kind, issue, changed_at`,
	from: `from (select distinct n.id as node, case n.kind when 'plan' then 'plan' else 'acceptance' end as kind, i.key as issue, t.at as changed_at
	from workflow_tuples t
	join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
	join issues i on i.key = n.attributes ->> 'issue'
	where t.at >= $1 and t.at < $2
	  and (n.kind = 'plan' or n.kind = 'step' and n.attributes ->> 'role' = 'acceptance' and ` + access.WorkflowWriterClause("n.made_by", "$3") + `)
	  and ` + access.ProjectClause("i.project_key", "$3") + `) change where true`,
	order: `changed_at, kind, node`,
	scan: func(row pgx.CollectableRow) (workflowChangeV2, error) {
		change, err := pgx.RowToStructByPos[workflowChangeV2](row)
		change.ChangedAt = change.ChangedAt.UTC()
		return change, err
	},
	place: func(change workflowChangeV2) keyset.Place {
		return keyset.Place{keyset.IntegerValue(change.ChangedAt.UnixMicro()), keyset.TextValue(change.Kind), keyset.TextValue(change.Node)}
	},
}

func (s *Server) getWorkflowChanges(w http.ResponseWriter, r *http.Request) {
	changes, ok := readVisibleDay(s.Server, w, r, core.V2Query[workflowChangesQuery](r).Day, workflowChanges)
	if !ok {
		return
	}
	routing.WriteJSON(w, http.StatusOK, workflowChangesV2{Changes: changes})
}
