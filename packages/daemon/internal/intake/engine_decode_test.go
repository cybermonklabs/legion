package intake

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func engineEvent(t *testing.T, eventType string, payload map[string]any) dispatchEvent {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return dispatchEvent{IssueKey: "CAPTURE-3", Seq: 12, Type: eventType, Payload: body}
}

func TestAWorkSessionRequestedEventDecodesToItsSessionRequestWithItsEpochs(t *testing.T) {
	t.Parallel()
	payload := map[string]any{"run_epoch": 1, "mode": "a2", "mode_epoch": 2, "record_revision": 3,
		"decision_id": "d1d1d1d1-0000-4000-8000-000000000001", "request_id": "0b9c6a1e-7c8f-4b2a-9d3e-1f2a3b4c5d6e",
		"runtime_handle": "rh-1", "role": "implementer", "model": nil, "task_id": "t1", "work_label": "the change", "agent_key": nil}
	fact, err := decodeDispatchEvent(engineEvent(t, engineevent.EventWorkSessionRequested, payload), nil)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	requested, ok := fact.(SessionRequested)
	if !ok {
		t.Fatalf("decoded %T, want SessionRequested", fact)
	}
	if requested.Issue != "CAPTURE-3" || requested.Seq != 12 || requested.Request.RequestID != "0b9c6a1e-7c8f-4b2a-9d3e-1f2a3b4c5d6e" ||
		requested.Request.RuntimeHandle != "rh-1" || requested.Request.Role != "implementer" {
		t.Fatalf("decoded %+v", requested)
	}
	if got, want := requested.Engine(), (dispatch.EngineState{RunEpoch: 1, Mode: "a2", ModeEpoch: 2}); got != want {
		t.Fatalf("the request's epochs are %+v, want %+v", got, want)
	}
	for _, missing := range []string{"request_id", "runtime_handle", "role", "run_epoch", "mode_epoch"} {
		short := map[string]any{}
		for key, value := range payload {
			if key != missing {
				short[key] = value
			}
		}
		if fact, err := decodeDispatchEvent(engineEvent(t, engineevent.EventWorkSessionRequested, short), nil); err == nil {
			t.Fatalf("a request without %s decoded as %#v, want an error", missing, fact)
		}
	}
}

func TestAnObligationOrAFinalizedPullRequestDecodesToEngineNewsNamingItsEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		eventType string
		payload   map[string]any
		want      EngineNews
	}{
		{engineevent.EventWorkObligationOpened, map[string]any{"run_epoch": 1, "mode": "a2", "mode_epoch": 2, "record_revision": 4,
			"obligation_id": "0b0b0b0b-0000-4000-8000-000000000001", "kind": "report", "source_kind": "handoff", "source_id": "h1",
			"owed_since": "2026-11-20T00:00:00Z"},
			EngineNews{Issue: "CAPTURE-3", Seq: 12, Type: engineevent.EventWorkObligationOpened, ID: "0b0b0b0b-0000-4000-8000-000000000001",
				Engine: dispatch.EngineState{RunEpoch: 1, Mode: "a2", ModeEpoch: 2}}},
		{engineevent.EventPullRequestFinalized, map[string]any{"run_epoch": 1, "mode": "a2", "mode_epoch": 2, "repo": "acme/widgets",
			"number": 12, "outcome": "merged", "merged_commit": strings.Repeat("a", 40), "base_ref": "main", "protected_base": true,
			"in_delivery_set": true, "obligation_id": nil},
			EngineNews{Issue: "CAPTURE-3", Seq: 12, Type: engineevent.EventPullRequestFinalized, ID: "acme/widgets#12",
				Engine: dispatch.EngineState{RunEpoch: 1, Mode: "a2", ModeEpoch: 2}}},
	} {
		fact, err := decodeDispatchEvent(engineEvent(t, tc.eventType, tc.payload), nil)
		if err != nil || !reflect.DeepEqual(fact, tc.want) {
			t.Fatalf("%s decoded %#v (%v), want %#v", tc.eventType, fact, err, tc.want)
		}
	}
}

func TestAnIssueEventCarriesItsRunEpochModeAndModeEpochAndAnOlderOneNone(t *testing.T) {
	t.Parallel()
	base := map[string]any{"key": "CAPTURE-3", "status": "todo", "title": "widgets", "rank": "A", "labels": []string{},
		"resolved_repo": "sjawhar/legion", "blocked_by": []string{}, "claim": nil}
	withEpochs := map[string]any{"run_epoch": 3, "mode": "a2", "mode_epoch": 4}
	for key, value := range base {
		withEpochs[key] = value
	}
	for _, tc := range []struct {
		payload map[string]any
		want    dispatch.EngineState
	}{
		{withEpochs, dispatch.EngineState{RunEpoch: 3, Mode: "a2", ModeEpoch: 4}},
		{base, dispatch.EngineState{}},
	} {
		fact, err := decodeDispatchEvent(engineEvent(t, "issue.updated", tc.payload), nil)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		issue, ok := fact.(DispatchIssue)
		if !ok || issue.Engine != tc.want {
			t.Fatalf("decoded %#v, want an issue at %+v", fact, tc.want)
		}
	}
}
