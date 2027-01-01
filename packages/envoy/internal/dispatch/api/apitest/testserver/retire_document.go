//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func IssueDocumentIDs(t *testing.T, handler http.Handler, key string) []string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/artifacts", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list the documents of %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	var ids []string
	for _, listed := range apitest.DecodeBody[[]struct {
		ID string `json:"id"`
	}](t, response) {
		ids = append(ids, listed.ID)
	}
	return ids
}
