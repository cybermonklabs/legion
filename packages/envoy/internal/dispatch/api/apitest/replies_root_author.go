//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func SessionMessage(t *testing.T, handler http.Handler, issueKey string, input map[string]any) model.Message {
	t.Helper()
	response := SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", input)
	if response.Code != http.StatusCreated {
		t.Fatalf("session message on %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	return DecodeBody[model.Message](t, response)
}
