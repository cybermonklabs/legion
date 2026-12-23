package api

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// whyAndLineFieldsState is waitingLineState carrying both halves of whyAndLineFieldsContract:
// every member of the line carries the sentence the projection renders for it
// (WaitingLineView.Reason) beside the part, kind, ranks and slot it already had, and its issue
// carries that same answer under `why`; LEGION-60, an issue whose claim has stopped, carries a
// `why` and stands in no line at all, so the strip is read on an issue of each kind — one that
// keeps a `waitingLine` the earlier contract describes, and one that keeps no key of either.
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
			// The member is rebuilt rather than written through: waitingLineState's own views
			// are what TestWaitingLinePartAndKeyAreServedOnTheWire holds to the wire.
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

// jsonFields is one JSON object as the keys it writes, each left as the JSON text that stands
// for it, which is the shape both readers of a member of the line work in (lineFieldsOf and
// waiting_line_parts_test.go's waitingLineFieldsServed). what names the object in a failure,
// since the two reach it from different places: one off the wire by issue key, the other from
// the view the fixture holds.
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

// lineFieldsOf is one member view as the keys it writes on the wire, in the shape
// waitingLineFieldsServed reads a served member in: the fields the view holds facts for, each
// left as its JSON text, which is what a caller at the contract is to be served.
func lineFieldsOf(t *testing.T, view WaitingLineView) map[string]string {
	t.Helper()
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal the member %+v: %v", view, err)
	}
	return jsonFields(t, "the member read back", encoded)
}

// fieldNames is the keys of one served member, sorted, for a failure that names what reached the
// wire rather than printing two objects to be compared by eye.
func fieldNames(fields map[string]string) []string {
	return slices.Sorted(maps.Keys(fields))
}
