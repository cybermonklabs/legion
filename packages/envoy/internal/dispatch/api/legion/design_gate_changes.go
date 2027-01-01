package legion

import (
	"fmt"
	"net/http"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type designGateChangesQuery struct {
	Day string `query:"day" required:"true"`
}

type designGateChangesV2 struct {
	Changes []designGateChangeV2 `json:"changes" nullable:"false"`
}

type designGateChangeV2 struct {
	ID        int64     `json:"id"`
	Issue     string    `json:"issue"`
	ChangedAt time.Time `json:"changed_at"`
}

var designGateChangesStatement = `
	select c.id, c.issue, c.changed_at
	from design_gate_changes c
	join issues i on i.key = c.issue
	where c.changed_at >= $1 and c.changed_at < $2
	  and ` + access.ProjectClause("i.project_key", "$3") + `
	order by c.changed_at, c.id`

func (s *Server) getDesignGateChanges(w http.ResponseWriter, r *http.Request) {
	changes, ok := readVisibleDay[designGateChangeV2](s.Server, w, r, core.V2Query[designGateChangesQuery](r).Day, designGateChangesStatement)
	if !ok {
		return
	}
	for i := range changes {
		changes[i].ChangedAt = changes[i].ChangedAt.UTC()
	}
	routing.WriteJSON(w, http.StatusOK, designGateChangesV2{Changes: changes})
}

func readVisibleDay[T any](s *core.Server, w http.ResponseWriter, r *http.Request, dayText, statement string) (rows []T, ok bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return nil, false
	}
	day, err := time.Parse(time.DateOnly, dayText)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidQuery, fmt.Sprintf("day must be a UTC date, YYYY-MM-DD (got %q)", dayText))
		return nil, false
	}
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	read, err := s.Deps.Store.Pool.Query(r.Context(), statement, day, day.AddDate(0, 0, 1), access.VisibilityArgument(viewer))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	if rows, err = pgx.CollectRows(read, pgx.RowToStructByPos[T]); err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	return rows, true
}
