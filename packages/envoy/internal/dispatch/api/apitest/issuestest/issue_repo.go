//go:build testhooks

package issuestest

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func CreateChain(t *testing.T, handler http.Handler, project, parent string, length int) []string {
	t.Helper()
	keys := make([]string, 0, length)
	for index := range length {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": fmt.Sprintf("%s link %d", parent, index+1), "parent": parent, "force": true}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create link %d under %s: status=%d body=%s", index+1, parent, response.Code, response.Body.String())
		}
		parent = apitest.DecodeBody[model.Issue](t, response).Key
		keys = append(keys, parent)
	}
	return keys
}
