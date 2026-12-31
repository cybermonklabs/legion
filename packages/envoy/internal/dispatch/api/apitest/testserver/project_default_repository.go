//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func SetDefaultRepository(t *testing.T, handler http.Handler, project string, repo any) access.ProjectDefaultRepositoryForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/default-repository",
		map[string]any{"repo": repo}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("set %s's default repository to %v: status=%d body=%s", project, repo, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[access.ProjectDefaultRepositoryForTest](t, response)
}
