//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func ThreadRowsOf(t *testing.T, handler http.Handler, route, state string) []displaymodel.MyReplyRow {
	t.Helper()
	target := route + "?kind=reply,agent&state=" + state
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	if route == "/api/v2/me/threads" {
		return DecodeBody[struct {
			Items []displaymodel.MyReplyRow `json:"items"`
		}](t, response).Items
	}
	return DecodeBody[displaymodel.MyRepliesResponse](t, response).Rows
}
