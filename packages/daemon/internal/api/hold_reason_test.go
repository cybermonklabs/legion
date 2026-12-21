package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The held issues are a parent waiting before its retro for the issues beneath it and an
// escalated hold, the only reason a caller below OwnerPlanContract knows. beneath is an issue
// below childrenIssue. waitingParent is a started parent waiting on openChildOfParent.
const (
	childrenIssue     = "LEGION-231"
	escalatedIssue    = "LEGION-232"
	beneath           = "LEGION-235"
	waitingParent     = "LEGION-236"
	openChildOfParent = "LEGION-237"
)

// heldFor is key held from from, for reason.
func heldFor(key string, from phase.Phase, reason record.HoldReason) Issue {
	return Issue{Key: key, Generation: 1, Phase: phase.Held, Status: "in_progress", Tree: key, Repo: "acme/widgets",
		HoldReason: string(reason), HeldFrom: string(from)}
}

// heldIssues adds both held issues to the state golden.
func heldIssues(t *testing.T) State {
	t.Helper()
	state := populatedState(t)
	issues := make(map[string]Issue, len(state.Issues)+2)
	maps.Copy(issues, state.Issues)
	issues[childrenIssue] = heldFor(childrenIssue, phase.Retro, record.HoldForChildren)
	issues[escalatedIssue] = heldFor(escalatedIssue, phase.Implementing, record.HoldEscalated)
	state.Issues = issues
	return state
}

// heldWordIssues adds childrenIssue's held row to the state golden.
func heldWordIssues(t *testing.T) State {
	t.Helper()
	state := heldIssues(t)
	state.Admission.Held = append(slices.Clone(state.Admission.Held),
		HeldIssue{Issue: childrenIssue, Reason: record.HeldChildrenBeforeRetro, HeldBy: []string{beneath}})
	return state
}

// heldWordAndWaitIssues is heldWordIssues with a row of the word gateBasisContract added after
// those: waitingParent under awaiting_children, held by its open child. It is the body the one
// strip of `admission.held[].reason` is read on (shaping.go's withoutUnadmittedHeldWords), which
// serves a word an older word stands in for as that word and every other word it takes as
// unclassified, so the body carries one of each.
func heldWordAndWaitIssues(t *testing.T) State {
	t.Helper()
	state := heldWordIssues(t)
	state.Admission.Held = append(slices.Clone(state.Admission.Held),
		HeldIssue{Issue: waitingParent, Reason: record.HeldAwaitingChildren, HeldBy: []string{openChildOfParent}})
	return state
}

// holdsServed is each issue's holdReason and heldFrom as the body carries them, "" for a key the
// body leaves out.
func holdsServed(t *testing.T, body []byte) map[string][2]string {
	t.Helper()
	var served struct {
		Issues map[string]struct {
			HoldReason string `json:"holdReason"`
			HeldFrom   string `json:"heldFrom"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	holds := make(map[string][2]string, len(served.Issues))
	for key, issue := range served.Issues {
		holds[key] = [2]string{issue.HoldReason, issue.HeldFrom}
	}
	return holds
}

// recordHoldServed is the holdReason and heldFrom of one issue as the record route serves it to a
// caller stating contract, "" for a key the body leaves out.
func recordHoldServed(t *testing.T, handler http.Handler, key string, contract int) [2]string {
	t.Helper()
	recorder := recordAsked(t, handler, "192.0.2.1:41000", key, contract)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the record of %s answered %d to a caller at %d: %s", key, recorder.Code, contract, recorder.Body)
	}
	var served struct {
		HoldReason string `json:"holdReason"`
		HeldFrom   string `json:"heldFrom"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &served); err != nil {
		t.Fatalf("decode the record of %s %s: %v", key, recorder.Body, err)
	}
	return [2]string{served.HoldReason, served.HeldFrom}
}

// A caller below OwnerPlanContract can parse only `escalated` as a hold reason. It is served the
// parent's `heldFrom` but not `holdReason`; at the contract it gets both fields. Escalation
// stays unchanged. Both state and issue record follow the caller's contract, or the pod's
// lowest when the caller states none. Serving down must not change the source state.
func TestAnOlderCallerIsServedNoNewHoldReason(t *testing.T) {
	const remote = "192.0.2.1:41000"
	state := heldIssues(t)
	handler := stateServer(t, state, podClaims(DaemonAPIVersion()))
	newer := map[string][2]string{
		childrenIssue:  {"children", "retro"},
		escalatedIssue: {"escalated", "implementing"},
	}
	older := map[string][2]string{
		childrenIssue:  {"", "retro"},
		escalatedIssue: {"escalated", "implementing"},
	}
	for _, tc := range []struct {
		name   string
		served map[string][2]string
		want   map[string][2]string
	}{
		{"a caller stating the contract", holdsServed(t, stateStating(t, handler, remote, OwnerPlanContract)), newer},
		{"a caller stating the contract before it", holdsServed(t, stateStating(t, handler, remote, OwnerPlanContract-1)), older},
		{"a pod stating nothing at the contract before shapedAnswersContract",
			holdsServed(t, stateFrom(t, state, statePodAddr+":41000", podClaims(shapedAnswersContract-1))), older},
	} {
		for key, hold := range tc.want {
			if tc.served[key] != hold {
				t.Errorf("%s: %s is served held %q, want %q", tc.name, key, tc.served[key], hold)
			}
		}
	}
	for key, hold := range newer {
		if got := recordHoldServed(t, handler, key, OwnerPlanContract); got != hold {
			t.Errorf("the record of %s is served to a caller at the contract held %q, want %q", key, got, hold)
		}
		if got := recordHoldServed(t, handler, key, OwnerPlanContract-1); got != older[key] {
			t.Errorf("the record of %s is served to a caller one contract behind held %q, want %q", key, got, older[key])
		}
	}
	if got := state.Issues[childrenIssue].HoldReason; got != string(record.HoldForChildren) {
		t.Errorf("the source state holds %s's reason as %q after narrowing, want children", childrenIssue, got)
	}
}

// heldRowsServed is each row of the body's `admission.held` by issue key, as the wire carries it,
// so a key the row leaves off is absent from its map and not an empty value.
func heldRowsServed(t *testing.T, body []byte) map[string]map[string]any {
	t.Helper()
	var served struct {
		Admission struct {
			Held []map[string]any `json:"held"`
		} `json:"admission"`
	}
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	rows := make(map[string]map[string]any, len(served.Admission.Held))
	for _, row := range served.Admission.Held {
		rows[row["issue"].(string)] = row
	}
	return rows
}

// A caller below OwnerPlanContract reads children_before_retro as unclassified, without heldBy.
// Other rows stay as they stand. A caller at the contract reads children_before_retro with
// heldBy. The value strip follows the caller's stated contract or the pod's lowest; the field's
// band follows the pod's highest, so a mixed pod can see the list but not the newer word.
func TestAnOlderCallerReadsTheNewHeldWordsAsUnclassified(t *testing.T) {
	const remote = "192.0.2.1:41000"
	golden := len(heldIssues(t).Admission.Held)
	state := heldWordIssues(t)
	if golden == 0 {
		t.Fatal("the state golden holds no held row, so nothing here shows a row of another word served as it stands")
	}
	handler := stateServer(t, state, podClaims(DaemonAPIVersion()))

	at := heldRowsServed(t, stateStating(t, handler, remote, OwnerPlanContract))
	if row := at[childrenIssue]; row["reason"] != string(record.HeldChildrenBeforeRetro) || !reflect.DeepEqual(row["heldBy"], []any{beneath}) {
		t.Errorf("%s is served to a caller at the contract as %v, want children_before_retro held by %s", childrenIssue, row, beneath)
	}

	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"a caller stating the contract before it", stateStating(t, handler, remote, OwnerPlanContract-1)},
		{"a pod stating nothing at the contract before shapedAnswersContract",
			stateFrom(t, state, statePodAddr+":41000", podClaims(shapedAnswersContract-1))},
		{"a pod recording the floor and the contract before shapedAnswersContract",
			stateFrom(t, state, statePodAddr+":41000", mixedPodClaims(ServingFloor, shapedAnswersContract-1))},
	} {
		below := heldRowsServed(t, tc.body)
		if row := below[childrenIssue]; !reflect.DeepEqual(row, map[string]any{"issue": childrenIssue, "reason": string(record.HeldUnclassified)}) {
			t.Errorf("%s: %s is served as %v, want unclassified with no heldBy", tc.name, childrenIssue, row)
		}
		for _, row := range state.Admission.Held[:golden] {
			if served := below[row.Issue]; served["reason"] != string(row.Reason) {
				t.Errorf("%s: %s is served as %v, want its word %s as it stands", tc.name, row.Issue, served, row.Reason)
			}
		}
	}
	if got := state.Admission.Held[golden].Reason; got != record.HeldChildrenBeforeRetro {
		t.Errorf("the state the source answered holds %s's word as %q after the narrowing, want it kept", childrenIssue, got)
	}
}
