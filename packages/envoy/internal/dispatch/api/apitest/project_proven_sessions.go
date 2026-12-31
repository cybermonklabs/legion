//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type ProvenSessionsRow struct {
	Key            string `json:"key"`
	ProvenSessions *bool  `json:"proven_sessions"`
}

func AnsweredProvenSessions(t *testing.T, what string, status int, response *httptest.ResponseRecorder) bool {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
	}
	row := DecodeBody[ProvenSessionsRow](t, response)
	if row.ProvenSessions == nil {
		t.Fatalf("%s answers no proven_sessions: %s", what, response.Body.String())
	}
	return *row.ProvenSessions
}

func ListedProvenSessions(t *testing.T, handler http.Handler, project string) bool {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list projects: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, row := range DecodeBody[[]ProvenSessionsRow](t, response) {
		if row.Key != project {
			continue
		}
		if row.ProvenSessions == nil {
			t.Fatalf("GET /api/v1/projects lists %s with no proven_sessions: %s", project, response.Body.String())
		}
		return *row.ProvenSessions
	}
	t.Fatalf("project %s is not in the list: %s", project, response.Body.String())
	return false
}

type projectUpdate struct {
	Actor          model.Actor
	GatedSteps     []string
	ProvenSessions *bool
	DefaultRepo    *string
}

func LatestProjectUpdate(t *testing.T, database *store.Store, project string) projectUpdate {
	t.Helper()
	var actor, payload []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select actor, payload from events where project_key = $1 and type = 'project.updated'
		order by id desc limit 1
	`, project).Scan(&actor, &payload); err != nil {
		t.Fatalf("read the last project.updated event of %s: %v", project, err)
	}
	var update projectUpdate
	if err := json.Unmarshal(actor, &update.Actor); err != nil {
		t.Fatalf("decode the actor %s of %s's project.updated event: %v", actor, project, err)
	}
	var row struct {
		GatedSteps     []string `json:"gated_steps"`
		ProvenSessions *bool    `json:"proven_sessions"`
		DefaultRepo    *string  `json:"default_repo"`
	}
	if err := json.Unmarshal(payload, &row); err != nil {
		t.Fatalf("decode the payload %s of %s's project.updated event: %v", payload, project, err)
	}
	update.GatedSteps, update.ProvenSessions, update.DefaultRepo = row.GatedSteps, row.ProvenSessions, row.DefaultRepo
	return update
}
