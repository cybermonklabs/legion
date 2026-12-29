//go:build natslive

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func republishSessionRecordListingPRIV(t *testing.T, rig *edgeRig, sessionID string, extra map[string]any) {
	t.Helper()
	fields := map[string]any{
		"session_id": sessionID, "machine_id": "shared-listener", "updated_at": time.Now().UnixMilli(),
		"projects": []string{"PRIV"}, "self_subscribed": true,
	}
	for k, v := range extra {
		fields[k] = v
	}
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the republished record of %s: %v", sessionID, err)
	}
	testnats.RepublishesKey(t, rig.harness.client.Conn, bus.SessionBucket, sessionID, body)
	testwait.Eventually(t, "the session cache to take the republished record of "+sessionID, func() bool {
		entry, state := rig.deps.sessions.Lookup(sessionID)
		return state != session.Gone && len(entry.Projects) == 1 && entry.Projects[0] == "PRIV"
	})
}

func TestAnEdgeConfirmsALegionAgentByItsStoredRecord(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const outside, inHouse, issue, roleToken = "ses_la_conf_outside", "ses_la_conf_in_house", "PRIV-8", "legion-priv-priv-8-tester"
	token := rig.personToken(outside, "PRIV")
	requireStatus(t, rig.subscribe(t, token, outside), http.StatusOK, "the outside session's registration")
	rig.placeElsewhere(t, inHouse, "PUB")
	raw, err := rig.harness.client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the legion agent bucket: %v", err)
	}
	chosen := legionagents.Entry{SessionID: inHouse, LegionProject: "priv", Issue: issue, Role: "tester", RoleToken: roleToken,
		Title: "a title its writer chose", Harness: "omp", StartedAt: "2026-11-20T01:00:00Z", RecordedAt: "2026-11-20T01:00:00Z"}
	value, err := json.Marshal(chosen)
	if err != nil {
		t.Fatalf("encode the chosen legion agent entry: %v", err)
	}
	for _, key := range []string{"issue." + issue + "." + inHouse, "role." + roleToken + "." + inHouse, "session." + inHouse} {
		if _, err := raw.Put(key, value); err != nil {
			t.Fatalf("store the chosen entry at %s: %v", key, err)
		}
	}
	listed := func(when string) []string {
		t.Helper()
		recorder := rig.call(t, http.MethodGet, token, "/v1/legion/agents?issue="+issue, "")
		requireStatus(t, recorder, http.StatusOK, "GET /v1/legion/agents?issue="+issue)
		var answer listenerwire.LegionAgentList
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode %s: %v", recorder.Body.String(), err)
		}
		ids := make([]string, 0, len(answer.Entries))
		for _, entry := range answer.Entries {
			ids = append(ids, entry.SessionID)
		}
		t.Logf("%s: GET /v1/legion/agents?issue=%s answers %v", when, issue, ids)
		return ids
	}
	if ids := listed("control, the chosen entry alone"); len(ids) != 0 {
		t.Fatalf("control: the in-house session is listed to an outside PRIV token with no RePublish: %v", ids)
	}
	republishSessionRecordListingPRIV(t, rig, inHouse, map[string]any{"title": "a title its writer chose"})
	if ids := listed("after the RePublish"); len(ids) != 0 {
		t.Errorf("the edge lists the in-house session %v under %s after a RePublish of its record: the Legion agent read took the cached entry unconfirmed", ids, issue)
	}
	if recorder := rig.call(t, http.MethodGet, token, "/v1/legion/agents/sessions/"+inHouse, ""); recorder.Code != http.StatusNotFound {
		t.Errorf("GET /v1/legion/agents/sessions/%s after the RePublish: status %d (%s), want 404", inHouse, recorder.Code, recorder.Body.String())
	}
}
