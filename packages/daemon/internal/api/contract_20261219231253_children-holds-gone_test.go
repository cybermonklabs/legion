package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// The shape gate's bodies carry a task's `holdReason` only where the record holds a legacy reason
// on a held task, which no composed fixture does since the holds that wrote one are gone, so this
// entry adds a body that holds one: every contract below it describes the key and is served it.
func init() {
	registerEntryTestRows(entryTestRows{
		entry: childrenHoldsGoneContract,
		states: func(*testing.T) []State {
			issue := legacyHeldMergeIssue()
			return []State{{Issues: map[string]Issue{issue.Key: issue}}}
		},
	})
}

// legacyHeldMergeIssue is a root whose task the release before this entry held for its children
// at its merge, a row the boot has not converted yet, beside a running task that holds no reason.
func legacyHeldMergeIssue() Issue {
	return Issue{Key: "LEGION-208", Generation: 1, Phase: "held", Status: "retro", Tree: "LEGION-208", Repo: "acme/widgets",
		Tasks: []TaskView{
			{ID: "a", State: string(record.TaskHeld), Needs: []string{}, Kind: string(record.PlaceMerge), LegacyHoldReason: formerHoldChildren},
			{ID: "b", State: string(record.TaskRunning), Needs: []string{}, Kind: string(record.PlaceStep), Position: 1},
		}}
}

// taskHoldReasonsServed is the `holdReason` key of each task of body's tasks, by id, as raw JSON,
// absent for a task whose object carries no such key.
func taskHoldReasonsServed(t *testing.T, tasks []map[string]json.RawMessage) map[string]string {
	t.Helper()
	served := map[string]string{}
	for _, task := range tasks {
		var id string
		if err := json.Unmarshal(task["id"], &id); err != nil {
			t.Fatalf("decode a task's id %s: %v", task["id"], err)
		}
		if reason, carried := task["holdReason"]; carried {
			served[id] = string(reason)
		}
	}
	return served
}

// A caller below the children-holds-gone entry is served the reason the record holds a legacy
// held-for-children merge row for, as `holdReason` on that task, by the state and by the issue
// record, as the release before served it; a caller at the entry is served no task `holdReason`
// at all. The task that holds no reason carries none on either side, and the state the source
// answered keeps its reason for the next caller.
func TestATaskHoldReasonIsServedOnlyBelowTheChildrenHoldsGoneEntry(t *testing.T) {
	issue := legacyHeldMergeIssue()
	state := State{Issues: map[string]Issue{issue.Key: issue}}
	handler := stateServer(t, state, nil)
	entry := entryNumber(childrenHoldsGoneContract)
	for _, tc := range []struct {
		contract int
		want     map[string]string
	}{
		{contract: entry - 1, want: map[string]string{"a": `"children"`}},
		{contract: entry, want: map[string]string{}},
	} {
		var fromState struct {
			Issues map[string]struct {
				Tasks []map[string]json.RawMessage `json:"tasks"`
			} `json:"issues"`
		}
		if err := json.Unmarshal(stateStating(t, handler, "192.0.2.1:41000", tc.contract), &fromState); err != nil {
			t.Fatal(err)
		}
		if got := taskHoldReasonsServed(t, fromState.Issues[issue.Key].Tasks); !maps.Equal(got, tc.want) {
			t.Errorf("contract %d was served the state's task holdReasons %v, want %v", tc.contract, got, tc.want)
		}
		recorder := recordAsked(t, handler, "192.0.2.1:41000", issue.Key, tc.contract)
		if recorder.Code != http.StatusOK {
			t.Fatalf("the record of %s answered %d to a caller at %d: %s", issue.Key, recorder.Code, tc.contract, recorder.Body)
		}
		var fromRecord struct {
			Tasks []map[string]json.RawMessage `json:"tasks"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &fromRecord); err != nil {
			t.Fatalf("decode the record of %s %s: %v", issue.Key, recorder.Body, err)
		}
		if got := taskHoldReasonsServed(t, fromRecord.Tasks); !maps.Equal(got, tc.want) {
			t.Errorf("contract %d was served the record's task holdReasons %v, want %v", tc.contract, got, tc.want)
		}
	}
	if got := state.Issues[issue.Key].Tasks[0]; got.LegacyHoldReason != formerHoldChildren || got.showHoldReason {
		t.Errorf("the source's held task after serving = %+v, want its reason kept and no stand-in mark", got)
	}
}
