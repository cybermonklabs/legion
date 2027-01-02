package api

import (
	"encoding/json"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"testing"
	"time"
)

func TestTheStateAndTheRecordServeAnIssuesPlanGoalAndCloseWait(t *testing.T) {
	t.Parallel()
	const key, remote = "LEGION-208", "192.0.2.1:41000"
	moved := time.Date(2026, 11, 20, 11, 5, 0, 0, time.UTC)
	opened := time.Date(2026, 11, 28, 8, 0, 0, 0, time.UTC)
	handler := stateServer(t, State{Issues: map[string]Issue{key: {
		Key: key, Tree: key, Generation: 2, Phase: phase.Verifying, Status: "needs_review", NoPlanSelected: true,
		Goal:  &GoalView{OpenedAt: opened, NextCheckAt: opened.Add(time.Hour)},
		Plan:  &PlanView{Document: "plan-doc", Version: 7, Source: "owner"},
		Tasks: []TaskView{{ID: "a", Needs: []string{}, State: "running", LastMovedAt: &moved, WorkerState: string(ClaimRunning), WorkerInTurn: new(true)}},
	}}}, podClaims())
	for where, data := range map[string][]byte{"the state": issuesOf(t, stateAsked(t, handler, remote))[key], "the record": recordOf(t, handler, remote, key)} {
		var served map[string]json.RawMessage
		if err := json.Unmarshal(data, &served); err != nil {
			t.Fatal(err)
		}
		var tasks []map[string]json.RawMessage
		if err := json.Unmarshal(served["tasks"], &tasks); err != nil || len(tasks) != 1 {
			t.Fatalf("%s carries the tasks %s (%v), want one", where, served["tasks"], err)
		}
		for name, row := range map[string]struct {
			got  json.RawMessage
			want string
		}{
			"phase":          {served["phase"], `"verifying"`},
			"noPlanSelected": {served["noPlanSelected"], `true`},
			"goal":           {served["goal"], `{"openedAt":"2026-11-28T08:00:00Z","nextCheckAt":"2026-11-28T09:00:00Z"}`},
			"plan":           {served["plan"], `{"document":"plan-doc","version":7,"source":"owner"}`},
			"lastMovedAt":    {tasks[0]["lastMovedAt"], `"2026-11-20T11:05:00Z"`},
			"workerState":    {tasks[0]["workerState"], `"running"`},
			"workerInTurn":   {tasks[0]["workerInTurn"], `true`},
		} {
			if string(row.got) != row.want {
				t.Errorf("%s carries %s %s, want %s", where, name, row.got, row.want)
			}
		}
	}
}

func TestTheStateServesTheCommittedOrdersRevision(t *testing.T) {
	t.Parallel()
	state := State{Admission: AdmissionOf(record.AdmissionBlock{Rank: record.AdmissionRank{
		Setting: record.BoardRankAlone, Order: []string{"LEGION-2", "LEGION-1"}, Revision: 7,
	}})}
	var served struct {
		Admission struct {
			Rank json.RawMessage `json:"rank"`
		} `json:"admission"`
	}
	if err := json.Unmarshal(stateFrom(t, state, "192.0.2.1:41000", nil), &served); err != nil {
		t.Fatal(err)
	}
	if got, want := string(served.Admission.Rank), `{"setting":"board_rank_alone","revision":7,"order":["LEGION-2","LEGION-1"],"readAt":null,"unread":null}`; got != want {
		t.Errorf("the state serves admission.rank %s, want %s", got, want)
	}
}

func TestTheStateServesTheKeptVolumesWithALimitOfZero(t *testing.T) {
	t.Parallel()
	state := populatedState(t)
	state.KeptVolumes = &KeptVolumesView{Claims: 2, Limit: new(0), Refusals: 4}
	if got := string(keysOf(t, stateFrom(t, state, "192.0.2.1:41000", nil))["keptVolumes"]); got != `{"claims":2,"limit":0,"refusals":4}` {
		t.Errorf("the state serves keptVolumes %s", got)
	}
	state.KeptVolumes = nil
	if got, carried := keysOf(t, stateFrom(t, state, "192.0.2.1:41000", nil))["keptVolumes"]; carried {
		t.Errorf("a state with no reading of kept volumes serves keptVolumes %s", got)
	}
}
