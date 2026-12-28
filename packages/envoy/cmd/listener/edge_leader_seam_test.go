//go:build natslive

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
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

func TestAnEdgeLegionAgentLeaderReadFaultAnswersBusUnavailable(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const outside, agentSession, issue, roleToken = "ses_lr_outside", "ses_lr_agent", "PRIV-9", "legion-priv-priv-9-tester"
	token := rig.personToken(outside, "PRIV")
	requireStatus(t, rig.subscribe(t, token, outside), http.StatusOK, "the outside session's registration")
	rig.placeElsewhere(t, agentSession, "PRIV")
	putEdgeLegionAgent(t, rig, issue, roleToken, agentSession, "2026-11-20T00:00:00Z")

	sessionRoute := "/v1/legion/agents/sessions/" + agentSession
	for _, path := range []string{"/v1/legion/agents?issue=" + issue, "/v1/legion/agents/roles/" + roleToken, sessionRoute} {
		t.Run(path, func(t *testing.T) {
			ok := rig.call(t, http.MethodGet, token, path, "")
			requireStatus(t, ok, http.StatusOK, "the control, "+path)
			if path == sessionRoute {
				var answer listenerwire.LegionAgentAnswer
				if err := json.Unmarshal(ok.Body.Bytes(), &answer); err != nil {
					t.Fatalf("decode %s: %v", ok.Body.String(), err)
				}
				if answer.SessionID != agentSession {
					t.Fatalf("the control answered session %q, want %s (the control cannot fail if the agent is not shown)", answer.SessionID, agentSession)
				}
			} else if shown := legionSessionIDs(t, ok); !slices.Contains(shown, agentSession) {
				t.Fatalf("the control lists %v, want %s among them (the control cannot fail if the agent is not shown)", shown, agentSession)
			}

			restore := rig.deps.sessions.SetStoredByWriterSeamForTest(agentSession, session.SessionEntry{}, false, leaderReadUnanswered(agentSession))
			defer restore()
			requireLegionBusUnavailable(t, rig.call(t, http.MethodGet, token, path, ""), path)
		})
	}

	t.Run("the replacement", func(t *testing.T) {
		const older, newer, replIssue, replRole = "ses_lr_older", "ses_lr_newer", "PRIV-10", "legion-priv-priv-10-tester"
		rig.placeElsewhere(t, older, "PRIV")
		rig.placeElsewhere(t, newer, "PRIV")
		putEdgeLegionAgent(t, rig, replIssue, replRole, older, "2026-11-20T00:00:00Z")
		putEdgeLegionAgent(t, rig, replIssue, replRole, newer, "2026-11-20T01:00:00Z")
		olderRoute := "/v1/legion/agents/sessions/" + older

		ok := rig.call(t, http.MethodGet, token, olderRoute, "")
		requireStatus(t, ok, http.StatusOK, "the control, "+olderRoute)
		var answer listenerwire.LegionAgentAnswer
		if err := json.Unmarshal(ok.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode %s: %v", ok.Body.String(), err)
		}
		if answer.ReplacedBy == nil || *answer.ReplacedBy != newer {
			t.Fatalf("the control answers %s replaced_by %v, want %s (the control cannot fail if the replacement is not confirmed)", older, answer.ReplacedBy, newer)
		}

		restore := rig.deps.sessions.SetStoredByWriterSeamForTest(newer, session.SessionEntry{}, false, leaderReadUnanswered(newer))
		defer restore()
		requireLegionBusUnavailable(t, rig.call(t, http.MethodGet, token, olderRoute, ""), olderRoute)
	})
}

func TestAnEdgeFollowsTheLeaderRecordNotTheCachedEntry(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const outside, peer = "ses_leader_outside", "ses_leader_peer"
	token := rig.personToken(outside, "PRIV")
	requireStatus(t, rig.subscribe(t, token, outside), http.StatusOK, "the outside session's registration")
	requireStatus(t, rig.subscribe(t, rig.namedToken(peer, "PRIV"), peer), http.StatusOK, "the peer's registration")

	if listed := rig.listedSessions(t, token); !slices.Contains(listed, peer) {
		t.Fatalf("control: GET /v1/sessions lists %v, want %s among them", listed, peer)
	}
	if rec := rig.call(t, http.MethodGet, token, "/v1/registry/"+peer, ""); rec.Code != http.StatusOK {
		t.Fatalf("control: the full view of %s: status %d (%s), want 200", peer, rec.Code, rec.Body.String())
	}
	if rec := rig.call(t, http.MethodPost, token, "/v1/messages/send",
		fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"from the edge","source":"agent"}`, peer, outside)); rec.Code != http.StatusOK {
		t.Fatalf("control: the send to %s: status %d (%s), want 200", peer, rec.Code, rec.Body.String())
	}

	restore := rig.deps.sessions.SetStoredByWriterSeamForTest(peer,
		session.SessionEntry{SessionID: peer, MachineID: "shared-listener", Projects: []string{"PUB"}}, true, nil)
	defer restore()

	if listed := rig.listedSessions(t, token); slices.Contains(listed, peer) {
		t.Errorf("GET /v1/sessions lists %s: the list showed the cached PRIV entry, not the leader's PUB record", peer)
	}
	if rec := rig.call(t, http.MethodGet, token, "/v1/registry/"+peer, ""); rec.Code != http.StatusNotFound {
		t.Errorf("the full view of %s: status %d (%s), want 404: the view showed the cached PRIV entry, not the leader's PUB record", peer, rec.Code, rec.Body.String())
	}
	rig.requireMissingSend(t, token, outside, peer, "with the leader read returning a PUB record for the PRIV-cached peer")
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
