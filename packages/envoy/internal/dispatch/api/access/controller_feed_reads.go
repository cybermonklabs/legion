package access

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const controllerFeedIDsText = " A request with ids also gives each controller.feed event it names whose project's Envoy controller " +
	"role the session that the caller's credential proves holds now, when the caller sees that project and a project-bound " +
	"credential names it. Every other caller gets no such event, as for an unknown id, and the answer to a request with ids " +
	"is never stored (Cache-Control: no-store)."

type controllerFeedRow struct {
	ID      int64  `db:"id"`
	Project string `db:"project_key"`
}

func (s *Server) controllerFeedsReadBy(ctx context.Context, caller model.Actor, selection string, arguments []any) ([]int64, error) {
	rows, err := s.Deps.Store.Pool.Query(ctx, `select e.id, e.project_key from events e`+selection+
		fmt.Sprintf(` and e.type = $%d and e.project_key is not null order by e.id limit %d`, len(arguments)+1, core.MaxEventIDs),
		append(slices.Clone(arguments), model.ControllerFeedEventType)...)
	if err != nil {
		return nil, fmt.Errorf("read the controller feeds that ids names: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByName[controllerFeedRow])
	if err != nil {
		return nil, fmt.Errorf("read the controller feeds that ids names: %w", err)
	}
	feeds := map[string][]int64{}
	for _, feed := range found {
		feeds[feed.Project] = append(feeds[feed.Project], feed.ID)
	}
	if len(feeds) == 0 || !core.ProvesControllerSession(caller) || s.Deps.ControllerFeedHolder == nil {
		return nil, nil
	}
	viewer, held := core.ViewerFrom(ctx)
	var readable []int64
	for _, project := range slices.Sorted(maps.Keys(feeds)) {
		if caller.Project != nil && *caller.Project != project || !held || !access.SeesEveryRow(viewer) && !viewer.Reads(project) {
			continue
		}
		holder, err := s.Deps.ControllerFeedHolder(ctx, project)
		if err != nil {
			s.Log().WarnContext(ctx, "dispatch: could not read the controller role claim for a controller feed read by ids",
				"project", project, "error", docs.LoggedFault(err))
			continue
		}
		if holder == caller.ID {
			readable = append(readable, feeds[project]...)
		}
	}
	return readable, nil
}
