//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func FollowUpMessage(t *testing.T, handler http.Handler, messageID string, input map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+messageID+"/reply?follow_up=true", input)
}

func ReplyTo(t *testing.T, handler http.Handler, rootID, body string) *httptest.ResponseRecorder {
	t.Helper()
	return FollowUpMessage(t, handler, rootID, map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": body,
	})
}

func PutAgentState(t *testing.T, handler http.Handler, login, sessionID string, state map[string]any) {
	t.Helper()
	written := DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/"+sessionID+"/state", state, login)
	if written.Code != http.StatusOK {
		t.Fatalf("PUT %s's %s state %v: status=%d body=%s", login, sessionID, state, written.Code, written.Body.String())
	}
}
