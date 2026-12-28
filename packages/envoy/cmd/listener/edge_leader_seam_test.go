//go:build natslive && testhooks

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/listenerwire"
)

func leaderReadUnanswered(sessionID string) error {
	return fmt.Errorf("read session %s from the bucket's stream leader: %w", sessionID, errors.New("nats: no responders available for request"))
}

func requireLegionBusUnavailable(t *testing.T, recorder *httptest.ResponseRecorder, path string) {
	t.Helper()
	if recorder.Code != http.StatusServiceUnavailable {
		t.Errorf("GET %s with the leader read failing: status %d (%s), want 503", path, recorder.Code, recorder.Body.String())
		return
	}
	if retry := recorder.Header().Get("Retry-After"); retry != "1" {
		t.Errorf("GET %s answered 503 with Retry-After %q, want 1", path, retry)
	}
}

func putEdgeLegionAgent(t *testing.T, rig *edgeRig, issue, roleToken, sessionID, startedAt string) {
	t.Helper()
	raw, err := rig.harness.client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.LegionAgentBucket, err)
	}
	entry := legionagents.Entry{SessionID: sessionID, LegionProject: "priv", Issue: issue, Role: "tester", RoleToken: roleToken,
		Title: "Legion tester " + sessionID, Harness: "omp", StartedAt: startedAt, RecordedAt: startedAt}
	value, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("encode %s's agent entry: %v", sessionID, err)
	}
	for _, key := range []string{"issue." + issue + "." + sessionID, "role." + roleToken + "." + sessionID, "session." + sessionID} {
		if _, err := raw.Put(key, value); err != nil {
			t.Fatalf("store %s: %v", key, err)
		}
	}
}

func legionSessionIDs(t *testing.T, recorder *httptest.ResponseRecorder) []string {
	t.Helper()
	var answer listenerwire.LegionAgentList
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body.String(), err)
	}
	ids := make([]string, len(answer.Entries))
	for i, entry := range answer.Entries {
		ids[i] = entry.SessionID
	}
	return ids
}
