package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

func registerThroughListener(t *testing.T, listener *listenerProcess, body listenerwire.SubscribeRequest) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal %s's registration: %v", body.SessionID, err)
	}
	status, answer := callListener(t, listener.port, http.MethodPost, "/v1/interests/subscribe", string(encoded))
	if status != http.StatusOK {
		t.Fatalf("register %s: status %d %s", body.SessionID, status, answer)
	}
}
