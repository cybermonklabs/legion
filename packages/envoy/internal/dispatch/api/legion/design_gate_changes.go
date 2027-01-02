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

type designGateChangesQuery struct {
	Day string `query:"day" required:"true"`
}

type designGateChangesV2 struct {
	Changes []designGateChangeV2 `json:"changes" nullable:"false"`
}

type designGateChangeV2 = wire.DesignGateChangeV2

var designGateChanges = visibleDay[designGateChangeV2]{
	selected: `select c.id, c.issue, c.changed_at`,
	from: `from design_gate_changes c
	join issues i on i.key = c.issue
	where c.changed_at >= $1 and c.changed_at < $2
	  and ` + access.ProjectClause("i.project_key", "$3"),
	order: `c.changed_at, c.id`,
	scan: func(row pgx.CollectableRow) (designGateChangeV2, error) {
		change, err := pgx.RowToStructByPos[designGateChangeV2](row)
		change.ChangedAt = change.ChangedAt.UTC()
		return change, err
	},
	place: func(change designGateChangeV2) keyset.Place {
		return keyset.Place{keyset.IntegerValue(change.ChangedAt.UnixMicro()), keyset.IntegerValue(change.ID)}
	},
}

func (s *Server) getDesignGateChanges(w http.ResponseWriter, r *http.Request) {
	changes, ok := readVisibleDay(s.Server, w, r, core.V2Query[designGateChangesQuery](r).Day, designGateChanges)
	if !ok {
		return
	}
	routing.WriteJSON(w, http.StatusOK, designGateChangesV2{Changes: changes})
}

func readVisibleDay[T any](s *core.Server, w http.ResponseWriter, r *http.Request, dayText string, changes visibleDay[T]) (rows []T, ok bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return nil, false
	}
	day, err := utcDay(dayText)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	read, err := s.Deps.Store.Pool.Query(r.Context(), changes.selected+" "+changes.from+" order by "+changes.order, visibleDayArguments(day, viewer)...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	if rows, err = pgx.CollectRows(read, changes.scan); err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	return rows, true
}
