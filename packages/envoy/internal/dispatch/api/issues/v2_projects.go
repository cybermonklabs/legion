package issues

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

var (
	priorityMissingRefusal = apicode.Refusal{Condition: apicode.PriorityMissing, Code: apicode.PriorityNotFound}

	priorityInputRefusal   = apicode.Refusal{Condition: apicode.PriorityInputInvalid, Code: apicode.PriorityInput}
	priorityIDHeldRefusal  = apicode.Refusal{Condition: apicode.PriorityIDHeld, Code: apicode.PriorityExists}
	priorityWrittenRefusal = apicode.Refusal{Condition: apicode.PriorityWrittenSinceRead, Code: apicode.PriorityChanged}
)

type nearCopyChecksV2Query struct {
	core.PageQuery `dispatch:"private"`
	From           *time.Time `query:"from"`
	To             *time.Time `query:"to"`
}

const (
	nearCopyChecksV2PageQuery = `
select ` + graphkit.NearCopyCheckColumns + `, null::text
  from near_copy_checks
 where project_key = $1
   and ($2::timestamptz is null or created_at >= $2)
   and ($3::timestamptz is null or created_at < $3)
 order by created_at, id
 limit $4 offset $5`
	nearCopyChecksV2CountQuery = `
select count(*)
  from near_copy_checks
 where project_key = $1
   and ($2::timestamptz is null or created_at >= $2)
   and ($3::timestamptz is null or created_at < $3)`
)

func (s *Server) listNearCopyChecksV2(w http.ResponseWriter, r *http.Request) {
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if !s.RequireProjectV2(w, r, key) {
		return
	}
	query := core.V2Query[nearCopyChecksV2Query](r)
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		core.WriteError(w, r, apicode.InvalidQuery, "from must be before to")
		return
	}
	var total int
	if err := pool.QueryRow(r.Context(), nearCopyChecksV2CountQuery, key, query.From, query.To).Scan(&total); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := pool.Query(r.Context(), nearCopyChecksV2PageQuery, key, query.From, query.To, query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	checks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.NearCopyCheck, error) {
		var check model.NearCopyCheck
		err := graphkit.ScanNearCopyCheck(row, &check)
		return check, err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := graphkit.ProjectNearCopyParents(r.Context(), pool, checks); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(checks, total, query.PageQuery))
}

type prioritiesV2Query struct {
	core.PageQuery `dispatch:"private"`
	Project        []string `query:"project"`
	Include        []string `query:"include,comma" enum:"fault_issues"`
}

type prioritiesV2 struct {
	core.Page[displaymodel.PriorityRow] `dispatch:"private"`
	WorkUnderNoPriority                 workUnderNoPriorityV2 `json:"work_under_no_priority"`
	PriorityWorkParked                  priorityWorkParkedV2  `json:"priority_work_parked"`
	Empty                               string                `json:"empty,omitempty"`
}

type workUnderNoPriorityV2 struct {
	Count     int                    `json:"count"`
	ByProject *map[string]int        `json:"by_project,omitempty"`
	Issues    *[]model.PriorityIssue `json:"issues,omitempty"`
}

type priorityWorkParkedV2 struct {
	Count      int                    `json:"count"`
	ByPriority *map[string]int        `json:"by_priority,omitempty"`
	Issues     *[]model.PriorityIssue `json:"issues,omitempty"`
}

func (s *Server) listPrioritiesV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[prioritiesV2Query](r)
	projects := make([]string, 0, len(query.Project))
	for _, project := range query.Project {
		if named := strings.TrimSpace(project); named != "" {
			projects = append(projects, named)
		}
	}
	withIssues := slices.Contains(query.Include, "fault_issues")
	summary := query.Limit == 0 && !withIssues
	accesslog.NotePrioritiesForm(r.Context(), accesslog.PrioritiesV2, accesslog.PrioritiesForm(summary))
	if !summary {
		httpanswer.DeclareReadBound(w, priorityReadBound)
	}
	body, live, err := s.ReadPriorities(r.Context(), w, projects, summary)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := prioritiesV2{
		Page:                core.NewPage[displaymodel.PriorityRow](nil, live, query.PageQuery),
		WorkUnderNoPriority: workUnderNoPriorityV2{Count: body.WorkUnderNoPriority.Count},
		PriorityWorkParked:  priorityWorkParkedV2{Count: body.PriorityWorkParked.Count},
		Empty:               body.Empty,
	}
	if query.Limit > 0 {
		answer.Page = core.PageOf(body.Priorities, query.PageQuery)
		s.readPriorityTrees(r, answer.Items)
		s.readPriorityReferences(r, answer.Items)
	}
	if !summary {
		answer.WorkUnderNoPriority.ByProject = &body.WorkUnderNoPriority.ByProject
		answer.PriorityWorkParked.ByPriority = &body.PriorityWorkParked.ByPriority
	}
	if withIssues {
		answer.WorkUnderNoPriority.Issues = &body.WorkUnderNoPriority.Issues
		answer.PriorityWorkParked.Issues = &body.PriorityWorkParked.Issues
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

// refused with the same code by the store itself (refusePriorityWrite).
func (s *Server) requirePriorityV2(w http.ResponseWriter, r *http.Request, id string) bool {
	_, held, err := prioritystore.Read(r.Context(), s.Deps.Store.Pool, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if !held {
		core.WriteError(w, r, apicode.PriorityNotFound, fmt.Sprintf("no priority of the id %q", id))
	}
	return held
}

func (s *Server) deletePriorityV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requirePriorityV2(w, r, id) {
		return
	}
	actor, ok := s.RequireActor(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err := prioritystore.SetState(r.Context(), tx, id, prioritystore.StateGone, actor, s.Clock().Now().UTC()); err != nil {
		s.RefusePriorityWrite(w, r, id, err)
		return
	}
	event, err := s.AppendEvent(r.Context(), tx, priorityEvent(actor, id, model.PriorityDeleted))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), event)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) patchPriorityV2(w http.ResponseWriter, r *http.Request) {
	if !s.requirePriorityV2(w, r, r.PathValue("id")) {
		return
	}
	s.patchPriorityFrom(w, r, core.V2Body[patchPriorityInput](r))
}

type priorityActsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Sort           routing.QuerySort `query:"sort" enum:"at" default:"-at"`
}

func (s *Server) listPriorityActsV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requirePriorityV2(w, r, id) {
		return
	}
	query := core.V2Query[priorityActsV2Query](r)
	acts, err := priorityActsOf(r.Context(), s.Deps.Store.Pool, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !query.Sort.Descending {
		slices.Reverse(acts)
	}
	page := core.PageOf(acts, query.PageQuery)
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	shapePriorityActs(reader, page.Items)
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, page)
}
