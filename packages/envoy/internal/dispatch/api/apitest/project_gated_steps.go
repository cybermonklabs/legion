//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SetGatedSteps leaves project as its Legion daemon's publish of steps leaves it: the list on the row, and the
// project's event where the list is another than the row held.
func SetGatedSteps(t *testing.T, database *store.Store, project string, steps []string) {
	t.Helper()
	AccessWrite(t, database, "set the gated steps of "+project, func(tx pgx.Tx) error {
		ctx := context.Background()
		if err := store.LockOwner(ctx, tx, store.ProjectOwner(project)); err != nil {
			return err
		}
		if _, err := (&core.Server{}).LoadProject(ctx, tx, project); err != nil {
			return err
		}
		written, err := tx.Exec(ctx, `update projects set gated_steps = $2 where key = $1 and gated_steps is distinct from $2`, project, steps)
		if err != nil || written.RowsAffected() == 0 {
			return err
		}
		row, err := (&core.Server{}).LoadProject(ctx, tx, project)
		if err != nil {
			return err
		}
		_, err = events.NewBroker().Append(ctx, tx, model.ProjectUpdated.New(model.Event{ProjectKey: &project},
			model.Actor{Kind: "session", ID: core.LegionDaemonSessionPrefix + project}, model.ProjectUpdatedEventPayload{Project: row}))
		return err
	})
}

func ListedGatedSteps(t *testing.T, handler http.Handler, project string) []string {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list projects: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, row := range DecodeBody[[]model.Project](t, response) {
		if row.Key == project {
			return row.GatedSteps
		}
	}
	t.Fatalf("project %s is not in the list: %s", project, response.Body.String())
	return nil
}

func ProjectUpdates(t *testing.T, database *store.Store, project string) int {
	t.Helper()
	var total int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from events where project_key = $1 and type = 'project.updated'`,
		project).Scan(&total); err != nil {
		t.Fatalf("count project events of %s: %v", project, err)
	}
	return total
}
