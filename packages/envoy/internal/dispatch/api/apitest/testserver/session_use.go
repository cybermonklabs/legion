//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type SessionUse struct {
	Project, PlacedBy, Person *string
	Projects                  []string
}

func ReadSessionUse(t *testing.T, database *store.Store, session string) SessionUse {
	t.Helper()
	var row SessionUse
	if err := database.Pool.QueryRow(context.Background(), `select project_key, case when placed_by_broker then 'broker' when not placed_by_broker then 'personal' end, person, target_project_keys from agent_sessions where id = $1`, session).
		Scan(&row.Project, &row.PlacedBy, &row.Person, &row.Projects); err != nil {
		t.Fatalf("read the row of the session %s: %v", session, err)
	}
	return row
}

func WantSessionUse(t *testing.T, database *store.Store, session, project, placedBy, person string, projects ...string) {
	t.Helper()
	row := ReadSessionUse(t, database, session)
	if core.Deref(row.Project) != project || core.Deref(row.PlacedBy) != placedBy || core.Deref(row.Person) != person || !slices.Equal(row.Projects, projects) {
		t.Errorf("the session %s has the project %q, placed by %q, the only user %q and the projects %v; want %q, %q, %q and %v",
			session, core.Deref(row.Project), core.Deref(row.PlacedBy), core.Deref(row.Person), row.Projects, project, placedBy, person, projects)
	}
}

func SeedSessionProjects(t *testing.T, database *store.Store, keys ...string) {
	t.Helper()
	for _, key := range keys {
		apitest.SeedExec(t, database, "project "+key, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict (key) do nothing`, key)
	}
}

func PresentWhoami(t *testing.T, rig *BrokerTokenRig, caller *BrokerCaller, token string) {
	t.Helper()
	if response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)); response.Code != http.StatusOK {
		t.Fatalf("whoami under %s: status=%d body=%s", token, response.Code, response.Body.String())
	}
}
