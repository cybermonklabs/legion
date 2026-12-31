//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func SearchComment(t testing.TB, handler http.Handler, issueKey, login, body string) string {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments",
		map[string]any{"body": body}, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("create %s's comment: status=%d body=%s", login, response.Code, response.Body.String())
	}
	return DecodeBody[model.Comment](t, response).ID
}
