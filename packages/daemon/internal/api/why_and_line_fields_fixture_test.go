package api

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func whyAndLineFieldsState() State {
	state := waitingLineState()
	reasons := map[string]string{
		"LEGION-40": "A person answered it, and its work came back at 2026-11-08T08:00:00Z. It is first of one issue whose work came back, and it already holds a slot.",
		"LEGION-20": "Its tree has not been opened. It is first of two issues that have not started, behind one issue whose work came back.",
		"LEGION-30": "Its tree has not been opened. It is second of two issues that have not started, behind one issue whose work came back.",
	}
	issues := make(map[string]Issue, len(state.Issues)+1)
	for key, issue := range state.Issues {
		if issue.WaitingLine != nil {
			member := *issue.WaitingLine
			member.Reason = reasons[key]
			issue.WaitingLine = &member
			issue.Why = &WhyView{State: WhyWaiting, Reason: member.Reason}
		}
		issues[key] = issue
	}
	issues["LEGION-60"] = Issue{Key: "LEGION-60", Phase: phase.Implementing, Status: "in_progress",
		Why: &WhyView{State: WhyClaimStopped,
			Reason: "Its phase is implementing and the implementer's claim is stranded at failed, so nothing will wake it."}}
	state.Issues = issues
	return state
}

func jsonFields(t *testing.T, what string, object []byte) map[string]string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(object, &fields); err != nil {
		t.Fatalf("decode %s, %s: %v", what, object, err)
	}
	written := make(map[string]string, len(fields))
	for name, value := range fields {
		written[name] = string(value)
	}
	return written
}

func lineFieldsOf(t *testing.T, view WaitingLineView) map[string]string {
	t.Helper()
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal the member %+v: %v", view, err)
	}
	return jsonFields(t, "the member read back", encoded)
}

func fieldNames(fields map[string]string) []string {
	return slices.Sorted(maps.Keys(fields))
}
