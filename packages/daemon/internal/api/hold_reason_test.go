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

const (
	taskStoppedIssue  = "LEGION-230"
	childrenIssue     = "LEGION-231"
	escalatedIssue    = "LEGION-232"
	stoppedInMerge    = "LEGION-233"
	beneath           = "LEGION-235"
	waitingParent     = "LEGION-236"
	openChildOfParent = "LEGION-237"
)

func heldFor(key string, from phase.Phase, reason record.HoldReason) Issue {
	return Issue{Key: key, Generation: 1, Phase: phase.Held, Status: "in_progress", Tree: key, Repo: "acme/widgets",
		HoldReason: string(reason), HeldFrom: string(from)}
}

func heldIssues(t *testing.T) State {
	t.Helper()
	state := populatedState(t)
	issues := make(map[string]Issue, len(state.Issues)+3)
	maps.Copy(issues, state.Issues)
	issues[taskStoppedIssue] = heldFor(taskStoppedIssue, phase.Testing, record.HoldTaskStopped)
	issues[childrenIssue] = heldFor(childrenIssue, phase.Retro, record.HoldForChildren)
	issues[escalatedIssue] = heldFor(escalatedIssue, phase.Implementing, record.HoldEscalated)
	state.Issues = issues
	return state
}

func heldWordIssues(t *testing.T) State {
	t.Helper()
	state := heldIssues(t)
	state.Admission.Held = append(slices.Clone(state.Admission.Held),
		HeldIssue{Issue: childrenIssue, Reason: heldChildrenBeforeRetro, HeldBy: []string{beneath}},
		HeldIssue{Issue: stoppedInMerge, Reason: record.HeldTaskStopped})
	return state
}

func heldWordAndWaitIssues(t *testing.T) State {
	t.Helper()
	state := heldWordIssues(t)
	state.Admission.Held = append(slices.Clone(state.Admission.Held),
		HeldIssue{Issue: waitingParent, Reason: record.HeldAwaitingChildren, HeldBy: []string{openChildOfParent}})
	return state
}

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

func recordHoldServed(t *testing.T, handler http.Handler, key string) [2]string {
	t.Helper()
	recorder := recordAsked(t, handler, "192.0.2.1:41000", key)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the record of %s answered %d: %s", key, recorder.Code, recorder.Body)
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

func TestTheStateAndTheRecordServeEachHoldReason(t *testing.T) {
	t.Parallel()
	const remote = "192.0.2.1:41000"
	state := heldIssues(t)
	handler := stateServer(t, state, podClaims())
	want := map[string][2]string{
		taskStoppedIssue: {"task-stopped", "testing"},
		childrenIssue:    {"children", "retro"},
		escalatedIssue:   {"escalated", "implementing"},
	}
	served := holdsServed(t, stateAsked(t, handler, remote))
	for key, hold := range want {
		if served[key] != hold {
			t.Errorf("%s is served held %q, want %q", key, served[key], hold)
		}
		if got := recordHoldServed(t, handler, key); got != hold {
			t.Errorf("the record of %s is served held %q, want %q", key, got, hold)
		}
	}
}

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

func TestTheStateServesEachHeldWord(t *testing.T) {
	t.Parallel()
	const remote = "192.0.2.1:41000"
	state := heldWordIssues(t)
	handler := stateServer(t, state, podClaims())

	at := heldRowsServed(t, stateAsked(t, handler, remote))
	if row := at[childrenIssue]; row["reason"] != string(heldChildrenBeforeRetro) || !reflect.DeepEqual(row["heldBy"], []any{beneath}) {
		t.Errorf("%s is served as %v, want children_before_retro held by %s", childrenIssue, row, beneath)
	}
	if row := at[stoppedInMerge]; row["reason"] != string(record.HeldTaskStopped) {
		t.Errorf("%s is served as %v, want task_stopped", stoppedInMerge, row)
	}

}
