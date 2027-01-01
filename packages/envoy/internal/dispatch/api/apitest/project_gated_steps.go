//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type gatedStepsAnswer struct {
	Project string   `json:"project"`
	Steps   []string `json:"steps"`
}

func PublishGatedSteps(t *testing.T, handler http.Handler, project string, steps []string) gatedStepsAnswer {
	t.Helper()
	response := AgentRequest(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/gated-steps",
		map[string]any{"steps": steps, "actor": SessionActor()}, "agent-token")
	if response.Code != http.StatusOK {
		t.Fatalf("publish %v on %s: status=%d body=%s", steps, project, response.Code, response.Body.String())
	}
	return DecodeBody[gatedStepsAnswer](t, response)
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
