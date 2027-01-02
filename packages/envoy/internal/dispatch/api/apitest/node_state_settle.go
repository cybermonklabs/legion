//go:build testhooks

package apitest

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
)

type Sender = func(method, path string, body any) *httptest.ResponseRecorder

func SendAs(t testing.TB, handler http.Handler, login string) Sender {
	return func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return DispatchRequest(t, handler, method, path, body, login)
	}
}

// SendAsSession sends as the agent session actor, which it names in the body. The body is a map.
func SendAsSession(t testing.TB, handler http.Handler, actor map[string]any) Sender {
	return func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		named := map[string]any{"actor": actor}
		maps.Copy(named, body.(map[string]any))
		return SessionRequest(t, handler, method, path, named)
	}
}

const (
	SettleFirstSession  = "ses_first_agent_0001"
	SettleSecondSession = "ses_second_agent_002"
	SettleFirstPerson   = "bob"
	SettleSecondPerson  = "carol"
)

type SettleRigIssue struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}
