//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func NewIssueMapFixtureWithOptions(t *testing.T, options TestServerOptions) apitest.IssueMapFixture {
	t.Helper()
	handler, database, _ := NewTestServer(t, options)
	fixture := apitest.IssueMapFixture{Handler: handler, Database: database, Keys: map[string]string{}}
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "MAP", "name": "Maps"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", response.Code, response.Body.String())
	}
	return fixture
}
