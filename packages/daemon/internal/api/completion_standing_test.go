package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheClaimedRecordUsesTheCompletionsTaskStanding(t *testing.T) {
	const key = "LEGION-208"
	const token claim.Token = "legion-legion-legion-208-implementer"
	// A stored claim of another issue of the same project whose token ends in the same agent as
	// the claim of key: completingTask reads only that agent, so the route's identity fence alone
	// keeps it from selecting key's running task. A row marked foreign also stores this claim and
	// asks for key's record naming it.
	const foreignToken claim.Token = "legion-legion-legion-209-implementer"
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name    string
		change  func(*completionRecords)
		foreign bool
		want    string
	}{
		{name: "no plan keeps issue standing", change: func(f *completionRecords) { f.plan = nil }, want: "implementing"},
		{name: "one task keeps issue standing", change: func(f *completionRecords) { f.plan.Tasks = f.plan.Tasks[:1] }, want: "implementing"},
		{name: "one done task keeps issue standing", change: func(f *completionRecords) {
			f.plan.Tasks = f.plan.Tasks[:1]
			f.plan.Tasks[0].State = record.TaskDone
		}, want: "implementing"},
		{name: "running agent precedes late row, and another issue's claim of that agent selects nothing", change: func(f *completionRecords) {
			i := f.issues[key]
			i.Running = []record.RunningStep{{Task: "a", RunsAsAgent: "implementer", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}}
			f.issues[key] = i
			f.rows[0].StepTask = "b"
		}, foreign: true, want: "testing"},
		{name: "an earlier row with a higher entry is not the latest", change: func(f *completionRecords) {
			f.rows = append(f.rows, record.PhaseRow{Claim: token, StepTask: "b", Entry: 99, EntryRaisedAt: at.Add(-time.Second)})
		}, want: "testing"},
		{name: "entry breaks equal timestamp tie", change: func(f *completionRecords) {
			f.rows[0].Entry = 2
			f.rows = append(f.rows, record.PhaseRow{Claim: token, StepTask: "b", Entry: 1, EntryRaisedAt: at})
		}, want: "testing"},
		{name: "another token cannot choose task", change: func(f *completionRecords) {
			f.rows = append(f.rows, record.PhaseRow{Claim: "legion-legion-legion-208-reviewer", StepTask: "b", Entry: 99, EntryRaisedAt: at.Add(time.Second)})
		}, want: "testing"},
		{name: "row before task plans uses merging task", change: func(f *completionRecords) { f.rows[0].StepTask = "" }, want: "merging"},
		{name: "no row uses merging task", change: func(f *completionRecords) { f.rows = nil }, want: "merging"},
		{name: "latest row names no planned task", change: func(f *completionRecords) { f.rows[0].StepTask = "gone" }},
		{name: "no row and no merging task", change: func(f *completionRecords) {
			f.rows = nil
			f.plan.Tasks[1].Needs = nil
		}},
		{name: "stopped task keeps its hold", change: func(f *completionRecords) { f.plan.Tasks[0].State = record.TaskStopped }, want: "held"},
		{name: "done task remains descriptive", change: func(f *completionRecords) { f.plan.Tasks[0].State = record.TaskDone }, want: "done"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := &completionRecords{
				issues: map[string]record.Issue{key: {Key: key, Phase: phase.Implementing, Generation: 1}},
				rows:   []record.PhaseRow{{Claim: token, StepTask: "a", Entry: 1, EntryRaisedAt: at}},
				plan: &record.StoredPlan{
					Tasks: []record.PlanTask{
						{Task: "a", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
						{Task: "b", Needs: []string{"a"}, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceMerge}},
					},
					Steps: map[string][]record.PlanStep{
						"a": {{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "tester", Type: "testing"}},
						"b": {{Position: 1, Role: "implementer", Type: "implementation"}},
					},
				},
			}
			row.change(f)
			c := supervise.Claim{Token: token, Project: "legion", Issue: key, Role: claim.RoleArchitect, State: supervise.StateRetired}
			opts := completionRecordOptions(phase.Implementing, c, f)
			if row.foreign {
				// The same stored role and project as c, on another issue: without the fence on
				// the stored issue, the route would answer it task a's standing, "testing".
				src := opts.State.(fakeSource)
				src.claims = append(src.claims, supervise.Claim{Token: foreignToken, Project: "legion", Issue: "LEGION-209", Tree: "LEGION-209",
					Role: claim.RoleArchitect, State: supervise.StateRetired})
				opts.State = src
			}
			handler := NewServer("127.0.0.1", 0, opts).Handler
			if row.foreign {
				foreign := recordNaming(t, handler, "192.0.2.1:1", key, foreignToken, DaemonAPIVersion())
				wantCompletionPhase(t, foreign, "")
				wantCompletionRetroReport(t, foreign, "")
			}
			body := recordNaming(t, handler, "192.0.2.1:1", key, token, DaemonAPIVersion())
			wantCompletionPhase(t, body, row.want)
			wantCompletionRetroReport(t, body, "false")
			if string(body["phase"]) != `"implementing"` {
				t.Fatalf("record phase = %s, want unchanged issue standing", body["phase"])
			}
		})
	}
}

// An implementer whose task's fix runs (record.RunningFixOf) while the issue stands in merging
// completes implementing, the phase of the step the fix runs again, not the retro phase.Of gives
// an implementer in merging: the record route reads that selection (completionStanding,
// selectCompletion) as completionPhase.
func TestTheClaimedRecordSelectsImplementingForAnImplementerWhoseTaskFixRuns(t *testing.T) {
	const key = "LEGION-208"
	const token claim.Token = "legion-legion-legion-208-implementer"
	f := &completionRecords{
		issues: map[string]record.Issue{key: {Key: key, Tree: key, Phase: phase.Merging, Generation: 1, RunningFix: 1}},
		rows:   []record.PhaseRow{{Claim: token, StepTask: "a", Entry: 3}},
		plan: &record.StoredPlan{
			Tasks: []record.PlanTask{{Task: "a", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 3}}},
			Steps: map[string][]record.PlanStep{"a": {
				{Position: 1, Role: "implementer", Type: "implementation"},
				{Position: 2, Role: "tester", Type: "testing"},
				{Position: 3, Role: "reviewer", Type: "review"},
			}},
		},
		fix: &record.TaskFix{Issue: key, Generation: 1, Task: "a", Fix: 1, State: record.FixRunning, Entry: 3},
	}
	c := supervise.Claim{Token: token, Project: "legion", Issue: key, Role: claim.RoleImplementer}
	handler := NewServer("127.0.0.1", 0, completionRecordOptions(phase.Merging, c, f)).Handler
	wantCompletionPhase(t, recordNaming(t, handler, "192.0.2.1:1", key, token, DaemonAPIVersion()), "implementing")
}

func TestTheClaimedRecordRefusesIncompleteSnapshots(t *testing.T) {
	for _, failed := range []string{"source", "claim", "issue", "rows", "plan", "retro", "commit"} {
		t.Run(failed, func(t *testing.T) {
			c := supervise.Claim{Token: "legion-legion-legion-208-tester", Project: "legion", Issue: "LEGION-208", Role: claim.RoleTester}
			tx := &fakeTx{}
			if failed == "commit" {
				tx.commitErr = pgx.ErrTxCommitRollback
			}
			records := &completionRecords{issues: map[string]record.Issue{"LEGION-208": {Key: "LEGION-208", Phase: phase.Implementing}}, fail: failed}
			opts := completionRecordOptions(phase.Implementing, c, records)
			opts.StateTransactions = &fakeStateTransactions{tx: tx}
			src := opts.State.(fakeSource)
			switch failed {
			case "source":
				src.err = errors.New("source failed")
			case "claim":
				src.claimErr = errors.New("claim read failed")
			}
			opts.State = src
			handler := NewServer("127.0.0.1", 0, opts).Handler
			response := asked(t, handler, "192.0.2.1:1", "/legion/v1/issues/LEGION-208/record?claim="+string(c.Token), DaemonAPIVersion())
			if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "completionPhase") || strings.Contains(response.Body.String(), "completionRetroReport") {
				t.Fatalf("partial snapshot = %d %s, want 500 without metadata", response.Code, response.Body)
			}
			if failed != "commit" && (!tx.rolledBack || tx.committed) {
				t.Fatalf("failed read left transaction %+v", tx)
			}
		})
	}
}

func TestTheClaimedRecordCannotCreateAnIssueMissingFromTheState(t *testing.T) {
	c := supervise.Claim{Token: "legion-legion-legion-209-tester", Project: "legion", Issue: "LEGION-209", Role: claim.RoleTester}
	records := &completionRecords{issues: map[string]record.Issue{"LEGION-209": {Key: "LEGION-209", Phase: phase.Testing}}}
	opts := completionRecordOptions(phase.Testing, c, records)
	handler := NewServer("127.0.0.1", 0, opts).Handler
	response := asked(t, handler, "192.0.2.1:1", "/legion/v1/issues/LEGION-209/record?claim="+string(c.Token), DaemonAPIVersion())
	var failure Failure
	if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusNotFound || failure.Code != recordNotFound {
		t.Fatalf("missing issue = %d %s, want 404 %s", response.Code, response.Body, recordNotFound)
	}
}
