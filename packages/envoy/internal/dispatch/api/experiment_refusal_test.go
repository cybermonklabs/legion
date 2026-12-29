package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/experimenttest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

func experimentDecoded(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var answer map[string]any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	return answer
}

// experimentAt is the member of answer at the dotted path, or nil.
func experimentAt(answer map[string]any, path string) any {
	var at any = answer
	for _, key := range strings.Split(path, ".") {
		object, ok := at.(map[string]any)
		if !ok {
			return nil
		}
		at = object[key]
	}
	return at
}

// experimentNumbersUnder lists each number in the answer's members, by its path, under each of
// tops; an empty list means every member there is null, text or a list of none.
func experimentNumbersUnder(answer map[string]any, tops ...string) []string {
	var numbers []string
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case float64:
			numbers = append(numbers, path)
		case map[string]any:
			for key, member := range value {
				walk(path+"."+key, member)
			}
		case []any:
			for _, member := range value {
				walk(path+"[]", member)
			}
		}
	}
	for _, top := range tops {
		walk(top, answer[top])
	}
	return numbers
}

// TestAStoreThatRefusesTheSessionsReadGivesNullNeverZero checks the item after the hours grant is
// revoked and the collection after the ties grant is revoked. ClickHouse error 497 leaves the
// affected figures null beside a reason. The collection can still count its ties without the hours
// grant, and reaches only rank discovery and the tie read.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestAStoreThatRefusesTheSessionsReadGivesNullNeverZero(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	label, _ := storeSplitFixture(t, rig)
	fed := []string{"total", "roles", "cost", "others"}
	counted := []string{"total.sessions", "total.hours", "total.unmeasured", "cost.model_calls", "cost.unpriced", "cost.uncosted", "others.sessions"}
	_, body := experimentRead(t, rig.handler, "alice", "SBX", label, experimentDayWindow())
	before := experimentDecoded(t, body)
	for _, path := range counted {
		if _, number := experimentAt(before, path).(float64); !number {
			t.Fatalf("UNKNOWN: the control read gives %s as %v, not a number, so the refused read's nulls prove nothing",
				path, experimentAt(before, path))
		}
	}
	checkCollection := func() {
		t.Helper()
		listed := experimentList(t, rig.handler, "alice", "SBX", experimentDayWindow())
		requireConfigured(t, "collection", listed.Telemetry)
		if len(listed.Items) != 1 || listed.Items[0].Label != "experiment:exp-xb" || listed.Items[0].Issues != 3 ||
			experimentN(listed.Items[0].Sessions) != 3 || listed.Items[0].SessionsUnknown != nil {
			t.Fatalf("collection = %s, want experiment:exp-xb with three issues and three authorized sessions", experimentJSON(t, listed))
		}
	}
	checkCollection()

	revoke := func(view string) {
		t.Helper()
		statement := "REVOKE ON CLUSTER events SELECT ON " + view + " FROM " + telemetry.RoleDispatchReader
		if err := rig.events.Client(telemetrytest.Schema).Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	revoke(experimenttest.HoursView)
	refused, body := experimentRead(t, rig.handler, "alice", "SBX", label, experimentDayWindow())
	note := refused.Telemetry.Note
	if refused.Telemetry.State != telemetryFailed || note == nil || !strings.Contains(*note, "497") {
		t.Fatalf("telemetry = %s, want %s beside the store's code 497", experimentJSON(t, refused.Telemetry), telemetryFailed)
	}
	answer := experimentDecoded(t, body)
	if numbers := experimentNumbersUnder(answer, fed...); len(numbers) > 0 {
		t.Errorf("the refused read sends numbers at %v, want each null beside its reason", numbers)
	}
	for _, reason := range []string{
		"total.sessions_unknown", "total.hours_unknown", "total.open_ms_unknown", "total.tools_unknown",
		"cost.usd_unknown", "cost.calls_unknown", "others.sessions_unknown", "others.usd_unknown",
	} {
		if got := experimentAt(answer, reason); got != *note {
			t.Errorf("%s = %v, want the store's note %q", reason, got, *note)
		}
	}
	if roles, _ := answer["roles"].([]any); len(roles) != 0 || len(refused.Total.PartsUnknown) == 0 {
		t.Errorf("roles %v and total.parts_unknown %s, want no role and each part named beside its reason",
			answer["roles"], experimentJSON(t, refused.Total.PartsUnknown))
	}

	start := len(rig.proxy.statements())
	checkCollection()
	sent := rig.proxy.statements()[start:]
	checkExperimentPageStatements(t, sent, "", "", "rank", "ties")
	checkExperimentActivityStatementCount(t, sent, 2)

	revoke(experimenttest.TiesView)
	listed := experimentList(t, rig.handler, "alice", "SBX", experimentDayWindow())
	if listed.Telemetry.State != telemetryFailed || listed.Telemetry.Note == nil ||
		!strings.Contains(*listed.Telemetry.Note, "497") || len(listed.Items) != 1 || listed.Items[0].Label != "experiment:exp-xb" {
		t.Fatalf("collection = %s, want experiment:exp-xb beside the store's code 497", experimentJSON(t, listed))
	}
	for _, item := range listed.Items {
		if item.Sessions != nil || item.SessionsUnknown == nil || *item.SessionsUnknown != *listed.Telemetry.Note {
			t.Errorf("the item %s = %s, want sessions null beside the store's note", item.Label, experimentJSON(t, item))
		}
	}
}
