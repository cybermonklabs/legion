package issues

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var priorityMissingRefusal = apicode.Refusal{Condition: apicode.PriorityMissing, Code: apicode.PriorityNotFound}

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
   and kind = 'issue'
   and ($2::timestamptz is null or created_at >= $2)
   and ($3::timestamptz is null or created_at < $3)
 order by created_at, id
 limit $4 offset $5`
	nearCopyChecksV2CountQuery = `
select count(*)
  from near_copy_checks
 where project_key = $1
   and kind = 'issue'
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
