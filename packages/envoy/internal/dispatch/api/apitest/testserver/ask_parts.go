//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func ReadPartAsk(t *testing.T, handler http.Handler, askID string) model.Ask {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read ask %s: status=%d body=%s", askID, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, response).Ask
}
