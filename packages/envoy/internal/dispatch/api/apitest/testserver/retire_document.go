//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func IssueDocumentIDs(t *testing.T, handler http.Handler, key string) []string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts?issue="+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list the documents of %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	var ids []string
	for _, listed := range apitest.DecodeBody[core.Page[struct {
		ID string `json:"id"`
	}]](t, response).Items {
		ids = append(ids, listed.ID)
	}
	return ids
}
