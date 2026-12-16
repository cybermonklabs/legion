package intake

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// An issue event's ancestor_states decodes onto the fact, parent first, and is known only where the
// event carries it: an event of a Dispatch before the field, or one that carries null, says nothing
// of the chain, and a root's [] says it has no ancestor.
func TestDecodeAnIssueEventsAncestorStates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		field  string
		states []record.AncestorState
		known  bool
	}{
		{"a chain", `,"ancestor_states":[{"key":"CAPTURE-1","project":"CAPTURE","held":false,"labelled":true},{"key":"SAMI-1","project":"SAMI","held":true,"labelled":false}]`,
			[]record.AncestorState{{Key: "CAPTURE-1", Project: "CAPTURE", Labelled: true}, {Key: "SAMI-1", Project: "SAMI", Held: true}}, true},
		{"a root", `,"ancestor_states":[]`, []record.AncestorState{}, true},
		{"null", `,"ancestor_states":null`, nil, false},
		{"an older Dispatch", ``, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := fmt.Sprintf(`{"id":302,"issue_key":"CAPTURE-2","project":"CAPTURE","seq":3,"notify":false,"type":"issue.updated","payload":{"key":"CAPTURE-2","status":"in_progress","changed":["ancestor_states"]%s}}`, tc.field)
			data := envelopeJSON(t, "dispatch-302", "dispatch", payload)
			got, err := decodeMessage("notifications.dispatch.issue.CAPTURE.CAPTURE-2.issue.updated", "CAPTURE", nil, nil, data, nil)
			if err != nil {
				t.Fatalf("decodeMessage: %v", err)
			}
			fact, ok := got.Fact.(DispatchIssue)
			if !ok {
				t.Fatalf("decoded %T, want a DispatchIssue", got.Fact)
			}
			if fact.AncestorStatesKnown != tc.known || !reflect.DeepEqual(fact.AncestorStates, tc.states) {
				t.Fatalf("decoded ancestor states %+v (known %t), want %+v (known %t)", fact.AncestorStates, fact.AncestorStatesKnown, tc.states, tc.known)
			}
		})
	}
}
