//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func PutCommentState(t testing.TB, handler http.Handler, id, state, login string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/v2/comments/" + id + "/state"
	if login == "" {
		return SessionRequest(t, handler, http.MethodPut, target, map[string]any{"state": state, "actor": SessionActor()})
	}
	return DispatchRequest(t, handler, http.MethodPut, target, map[string]any{"state": state}, login)
}
