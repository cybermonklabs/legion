package api

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: engineRunStateContract,
		states: func(*testing.T) []State {
			return []State{withEngineRunStateFixture(stateWithEngineAttempt(legacyRunStateFixture(State{})))}
		},
		carry: withEngineRunStateFixture,
	})
}

func legacyRunStateFixture(state State) State {
	const key = recordGoldenIssue
	if state.Issues == nil {
		state.Issues = map[string]Issue{key: {Key: key, Phase: Unrecorded}}
	}
	issue := state.Issues[key]
	issue.Generation = 3
	pulls := pullRequestsState().Issues["PULLS-1"]
	checks := productionChecksState().Issues[key]
	issue.Ancestry = []string{"LEGION-1"}
	issue.PullRequest, issue.PullRequests = pulls.PullRequest, pulls.PullRequests
	issue.Check, issue.ProductionChecks = checks.Check, checks.ProductionChecks
	at := pullRequestsAt
	issue.MergeWait = &MergeWaitView{WaitsOn: pulls.PullRequest.Head, MergeState: "behind",
		StateReadAt: &at, HeadUpdatedAt: new(at.Add(-time.Minute)), CheckRuns: 2,
		ToldHead: pulls.PullRequest.Head, ToldState: "behind"}
	if len(issue.Tasks) == 0 {
		issue.Tasks = []TaskView{{ID: "a", State: "waiting", Needs: []string{}}}
	}
	task := &issue.Tasks[0]
	task.PullRequest, task.MergeWait = issue.PullRequest, issue.MergeWait
	state.Issues[key] = issue
	return state
}

func withEngineRunStateFixture(state State) State {
	const key = recordGoldenIssue
	if state.Issues == nil {
		state.Issues = map[string]Issue{key: {Key: key, Phase: Unrecorded}}
	}
	issue := state.Issues[key]
	issue.RunEpoch = new(int64(3))
	state.Issues[key] = issue
	if len(state.EngineAttempts) != 0 {
		state.EngineAttempts[0].RunEpoch = new(int64(3))
		state.EngineAttempts[0].Cause = "process_lost"
	}
	return state
}

func TestStateSeparatesDaemonRunFromDispatchFacts(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	state := withEngineRunStateFixture(stateWithEngineAttempt(State{Issues: map[string]Issue{key: {
		Key: key, Generation: 8, Ancestry: []string{"LEGION-1"},
		PullRequest: &PullRequestView{}, Check: &CheckView{},
		CloseWait: &CloseWaitView{OpenChildren: []CloseWaitIssueView{{Key: "LEGION-210"}}, NextChanges: 1},
		Tasks:     []TaskView{{ID: "ship", PullRequest: &PullRequestView{}, MergeWait: &MergeWaitView{}}},
	}}}))
	handler := stateServer(t, state, nil)
	const operator = "192.0.2.1:41000"
	first := entryNumber(engineRunStateContract)
	for _, n := range []int{first - 1, first, DaemonAPIVersion() + 1} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			wire := stateStating(t, handler, operator, n)
			record := recordOf(t, handler, operator, key, n)
			issue := issuesOf(t, wire)[key]
			atEntry := n >= first
			if string(issue) != string(record) {
				t.Fatalf("the issue in state differs from the issue record at contract %d", n)
			}
			var got struct {
				Issues map[string]struct {
					RunEpoch    *int64
					Generation  *uint64
					Ancestry    json.RawMessage
					PullRequest json.RawMessage
					Check       json.RawMessage
					CloseWait   struct {
						OpenChildren json.RawMessage
						NextChanges  int
					}
					Tasks []struct{ PullRequest, MergeWait json.RawMessage }
				}
				EngineAttempts []EngineAttemptView
			}
			if err := json.Unmarshal(wire, &got); err != nil {
				t.Fatal(err)
			}
			fields := got.Issues[key]
			if fields.CloseWait.NextChanges != 1 || len(fields.Tasks) != 1 || len(got.EngineAttempts) != 1 {
				t.Fatalf("the close wait, task and attempt do not survive at contract %d: %s", n, wire)
			}
			attempt := got.EngineAttempts[0]
			if atEntry {
				if fields.RunEpoch == nil || *fields.RunEpoch != 3 ||
					attempt.RunEpoch == nil || *attempt.RunEpoch != 3 || attempt.Cause != "process_lost" {
					t.Errorf("run-epoch fields are missing from current state: %s", wire)
				}
			} else if fields.RunEpoch != nil || attempt.RunEpoch != nil || attempt.Cause != "" {
				t.Errorf("legacy state carries run-epoch fields: %s", wire)
			}
			if generation := fields.Generation; (generation != nil) == atEntry || (generation != nil && *generation != 8) {
				t.Errorf("generation at contract %d = %s, want 8 only below %d", n, issue, first)
			}
			for name, field := range map[string]json.RawMessage{
				"ancestry": fields.Ancestry, "pullRequest": fields.PullRequest, "check": fields.Check,
				"closeWait.openChildren": fields.CloseWait.OpenChildren, "tasks.*.pullRequest": fields.Tasks[0].PullRequest,
				"tasks.*.mergeWait": fields.Tasks[0].MergeWait,
			} {
				if (field != nil) == atEntry {
					t.Errorf("%s at contract %d = %s, want it present only below %d", name, n, field, first)
				}
			}
		})
	}
}

func TestRunStateNarrowingReportsOnlyActualRemovals(t *testing.T) {
	t.Parallel()
	first := entryNumber(engineRunStateContract)
	attempt := stateWithEngineAttempt(State{})
	failed := stateWithEngineAttempt(State{})
	failed.EngineAttempts[0].RunEpoch = new(int64(3))
	failed.EngineAttempts[0].Cause = "process_lost"
	for _, tc := range []struct {
		name     string
		state    State
		contract int
		want     int
	}{
		{name: "attempt without new facts", state: attempt, contract: first - 1},
		{name: "attempt facts removed", state: failed, contract: first - 1, want: 1},
		{name: "attempt removed by earlier entry", state: failed, contract: entryNumber(engineAttemptStateContract) - 1},
		{name: "issue epoch removed", state: withEngineRunStateFixture(State{}), contract: first - 1, want: 1},
		{name: "current caller keeps attempt facts", state: failed, contract: first},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, lines := stateNarrowedStating(t, tc.state, "192.0.2.1:41000", nil, tc.contract)
			count := 0
			for _, line := range lines {
				if line.Dropped == droppedAt(t, first) {
					count++
				}
			}
			if count != tc.want {
				t.Errorf("logged %d run-state narrowings, want %d: %+v", count, tc.want, lines)
			}
		})
	}
}

func TestCurrentStateShapingDoesNotAllocateAnIssueMap(t *testing.T) {
	state := State{Issues: make(map[string]Issue, 24)}
	for n := range 24 {
		key := "LEGION-" + strconv.Itoa(n+1)
		state.Issues[key] = Issue{Key: key, Generation: 8, RunEpoch: new(int64(3))}
	}
	version := DaemonAPIVersion()
	allocations := func(input State) float64 {
		var shaped State
		got := testing.AllocsPerRun(20, func() {
			var took tookOff
			shaped = stateFor(input, version, version, &took)
		})
		if len(shaped.Issues) != len(input.Issues) {
			t.Fatalf("current shaping returned %d issues, want %d", len(shaped.Issues), len(input.Issues))
		}
		return got
	}
	withoutIssues, withIssues := allocations(State{}), allocations(state)
	if withIssues != withoutIssues {
		t.Fatalf("current shaping allocated %.0f times for %d issues, want %.0f as for no issues",
			withIssues, len(state.Issues), withoutIssues)
	}
}
