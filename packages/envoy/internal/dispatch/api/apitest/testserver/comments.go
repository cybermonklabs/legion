//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func ReadThreadComment(t *testing.T, handler http.Handler, id string) model.Comment {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read comment: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Comment](t, response)
}
