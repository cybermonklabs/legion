package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The completion is of the stored run, not a later phases row or a task's new standing.
// Only an architect with no run uses the selected task's standing. The run fixture comes from
// the real store; no test constructs a StepRef or derives a claim from a row's role.
func TestTheClaimedRecordUsesTheCompletionsTaskStanding(t *testing.T) {
	const key = "LEGION-208"
	const token claim.Token = "legion-legion-legion-208-tester"
	const foreignToken claim.Token = "legion-legion-legion-209-tester"
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	h := newHarness(t)
	seedIssueAt(t, h, key, phase.Implementing)
	seedTwoTasks(t, h, key)
	var worked record.Run
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		worked, found, err = record.NewStore().RunOfClaim(ctx, tx, key, 1, token)
		if err == nil && !found {
			t.Fatal("the tester's task a has no stored run")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if of, known := worked.Phase(); !known || of != phase.Testing || worked.Ref.Task().String() != "a" {
		t.Fatalf("the stored run = %+v, phase %s, want task a's testing run", worked, of)
	}
	for _, row := range []struct {
		name      string
		change    func(*completionRecords)
		architect bool
		foreign   bool
		want      string
	}{
		{name: "no plan keeps issue standing for an architect with no run", architect: true, change: func(f *completionRecords) {
			f.plan, f.run = nil, record.Run{}
		}, want: "implementing"},
		{name: "one task keeps its implementing standing for an architect with no run", architect: true, change: func(f *completionRecords) {
			f.plan.Tasks = f.plan.Tasks[:1]
			f.plan.Tasks[0].Place.Position = 1
			f.run = record.Run{}
		}, want: "implementing"},
		{name: "one done task keeps its worked phase", change: func(f *completionRecords) {
			f.plan.Tasks = f.plan.Tasks[:1]
			f.plan.Tasks[0].State = record.TaskDone
		}, want: "testing"},
		{name: "stored run precedes late row and another issue's same-suffix claim selects nothing", foreign: true, change: func(f *completionRecords) {
			f.rows[0].StepTask = "b"
		}, want: "testing"},
		{name: "an earlier row with a higher entry does not replace the run", change: func(f *completionRecords) {
			f.rows = append(f.rows, record.PhaseRow{Claim: token, StepTask: "b", Entry: 99, EntryRaisedAt: at.Add(-time.Second)})
		}, want: "testing"},
		{name: "row entry ties do not replace the run", change: func(f *completionRecords) {
			f.rows[0].Entry = 2
			f.rows = append(f.rows, record.PhaseRow{Claim: token, StepTask: "b", Entry: 1, EntryRaisedAt: at})
		}, want: "testing"},
		{name: "another token cannot choose task", change: func(f *completionRecords) {
			f.rows = append(f.rows, record.PhaseRow{Claim: "legion-legion-legion-208-reviewer", StepTask: "b", Entry: 99, EntryRaisedAt: at.Add(time.Second)})
		}, want: "testing"},
		{name: "row before task plans uses merging task for an architect with no run", architect: true, change: func(f *completionRecords) {
			f.rows[0].StepTask, f.run = "", record.Run{}
		}, want: "merging"},
		{name: "no row uses merging task for an architect with no run", architect: true, change: func(f *completionRecords) {
			f.rows, f.run = nil, record.Run{}
		}, want: "merging"},
		{name: "stored run names no planned task", change: func(f *completionRecords) {
			f.plan.Tasks = f.plan.Tasks[1:]
		}},
		{name: "no row and no merging task", architect: true, change: func(f *completionRecords) {
			f.rows, f.run = nil, record.Run{}
			f.plan.Tasks[1].Needs = nil
		}},
		{name: "stopped task keeps its worked phase", change: func(f *completionRecords) { f.plan.Tasks[0].State = record.TaskStopped }, want: "testing"},
		{name: "done task remains descriptive of its worked phase", change: func(f *completionRecords) { f.plan.Tasks[0].State = record.TaskDone }, want: "testing"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := &completionRecords{
				issues: map[string]record.Issue{key: {Key: key, Phase: phase.Implementing, Generation: 1}},
				rows:   []record.PhaseRow{{Claim: token, StepTask: "a", Entry: 1, EntryRaisedAt: at}},
				run:    worked,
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
			role := claim.RoleTester
			if row.architect {
				role = claim.RoleArchitect
			}
			c := supervise.Claim{Token: token, Project: "legion", Issue: key, Role: role, State: supervise.StateRetired}
			opts := completionRecordOptions(phase.Implementing, c, f)
			if row.foreign {
				src := opts.State.(fakeSource)
				src.claims = append(src.claims, supervise.Claim{Token: foreignToken, Project: "legion", Issue: "LEGION-209", Tree: "LEGION-209",
					Role: role, State: supervise.StateRetired})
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
// completes implementing, the phase of the step the fix runs again, not the phase its task stands
// in: the record route reads that selection (completionStanding, selectCompletion) as
// completionPhase.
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
