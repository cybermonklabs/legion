//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func CreateSnoozeAsk(t *testing.T, handler http.Handler, target, question string) string {
	t.Helper()
	response := SessionRequest(t, handler, http.MethodPost, target, map[string]any{
		"question": question, "actor": SessionActor(),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create ask on %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return DecodeBody[model.Ask](t, response).ID
}
