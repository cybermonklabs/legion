//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

type ProjectDefaultRepositoryRow struct {
	Project string  `json:"key"`
	Repo    *string `json:"default_repository"`
}

func SetDefaultRepository(t *testing.T, handler http.Handler, project string, repo any) ProjectDefaultRepositoryRow {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/"+project,
		map[string]any{"default_repository": repo}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("set %s's default repository to %v: status=%d body=%s", project, repo, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[ProjectDefaultRepositoryRow](t, response)
}
