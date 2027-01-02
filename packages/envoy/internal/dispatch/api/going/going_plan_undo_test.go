package going

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

func TestAnUndoOfNeedsIsHiddenWithAnIssueThatItNames(t *testing.T) {
	t.Parallel()
	landing := goingplan.Landing{Plan: 1, Row: 1, Effect: &goingplan.Effect{Kind: "field", Item: "OPEN-1", Fields: []string{"needs"},
		Before: map[string]json.RawMessage{"needs": json.RawMessage(`["OPEN-2"]`)},
		After:  map[string]json.RawMessage{"needs": json.RawMessage(`["OPEN-2","VAULT-1"]`)}}}
	keys, ok := appendGoingReversalTargets(nil, landing, &goingplan.UndoLine{Plan: 1, Row: 1, Fields: []goingplan.UndoField{{Field: "needs"}}})
	if !ok {
		t.Fatal("the undo of a change of needs names no issue")
	}
	visible := map[string]bool{"OPEN-1": true, "OPEN-2": true}
	if goingReversalTargetsVisible(visible, keys) {
		t.Errorf("an undo that names %v shows to a person who does not see VAULT-1", keys)
	}
	visible["VAULT-1"] = true
	if !goingReversalTargetsVisible(visible, keys) {
		t.Errorf("an undo that names %v is hidden from a person who sees each of them", keys)
	}
}
