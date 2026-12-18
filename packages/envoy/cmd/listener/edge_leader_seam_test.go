//go:build natslive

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

// leaderReadUnanswered is the error StoredByWriter returns for a leader read that did not answer,
// in the shape the registry wraps nats.go's "no responders" in (session.SessionRegistry's
// StoredByWriter). A test installs it through the registry's leader-read seam
// (SetStoredByWriterSeamForTest) so one leader read fails while the cache and every other read
// still answer, which a cancelled request context cannot do: the Legion listing's own bucket read
// takes the same context, so a cancel fails that read first and the confirmation is never reached.
func leaderReadUnanswered(sessionID string) error {
	return fmt.Errorf("read session %s from the bucket's stream leader: %w", sessionID, errors.New("nats: no responders available for request"))
}

// requireLegionBusUnavailable fails the test unless recorder is the bus-unavailable 503 the Legion
// agent routes give a registry read that did not answer (writeLegionAgentError): 503 with
// Retry-After: 1.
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

// putEdgeLegionAgent stores one Legion agent registry entry for sessionID under its issue, role
// token and session keys, as the daemon's write lands them, so a listing and a session read both
// find it.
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

// legionSessionIDs is the session ids a Legion agent listing answers.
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
