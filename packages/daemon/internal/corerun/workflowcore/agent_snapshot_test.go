package workflowcore_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
)

// The core must see both the plan's logical agent and the actual claim agent.
// A name reserved for another role cannot make two steps appear unrelated.
func TestLoadReadsBothRunningAgentIdentities(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_steps set agent = 'reviewer' where issue = $1 and generation = 7 and task = 'default' and position = 2`, issueKey)
		return err
	})
	s := r.load(workflow.Event{})
	step := s.Tasks[0].Line[1]
	if step.Agent != "reviewer" || step.ClaimAgent != "implementer" {
		t.Errorf("the implementation step names agents %q and %q, want reviewer and implementer", step.Agent, step.ClaimAgent)
	}
	if !s.RunningAgentsKnown {
		t.Fatal("the record's running-agent snapshot is not marked authoritative")
	}
	if len(s.RunningAgents) != 1 || s.RunningAgents[0].Task != "default" || s.RunningAgents[0].Agent != "reviewer" ||
		s.RunningAgents[0].ClaimAgent != "implementer" || s.RunningAgents[0].ChildrenHeld {
		t.Fatalf("running agents = %+v, want the unheld default task with reviewer/implementer identities", s.RunningAgents)
	}
}

// The older line has a counted retro before its merge. B started its retro before A
// returned to implementation. A owns the displayed phase and the newest implementer
// entry, but neither changes the claim named by B's open retro run.
func TestLoadKeepsTheStartedRetrosAgentBesideAnotherImplementer(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted, nil)
	records := record.NewStore()
	const role = claim.RoleImplementer
	const aAgent, bPlanned, bStarted = "implementer-3", "implementer-2", "implementer-4"
	impl, retro := contractStep(1), contractRetro
	v := record.PlanVersion{Issue: issueKey, Generation: 7, Version: 1, Source: record.PlanSourceDefault, GivenAt: epoch.Add(-time.Hour)}
	tasks := []record.PlanTask{
		{Issue: issueKey, Generation: 7, PlanVersion: 1, Task: "a", BlockText: "Do a.", Place: impl, State: record.TaskDone},
		{Issue: issueKey, Generation: 7, PlanVersion: 1, Task: "b", BlockText: "Do b.", Needs: []string{"a"}, State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: issueKey, Generation: 7, Task: "a", Position: 1, Role: string(role), Type: plan.TypeImplementation, Agent: aAgent},
		{Issue: issueKey, Generation: 7, Task: "b", Position: 1, Role: string(role), Type: plan.TypeImplementation, Agent: bStarted},
	}
	var aRun, bRun record.Run
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, issueKey, 7, issueKey, v.GivenAt, false); err != nil {
			return err
		}
		start := func(task string, at record.TaskPlace, agent claim.Agent, entry int64, started time.Time) record.Run {
			t.Helper()
			id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, task)
			if err != nil {
				t.Fatal(err)
			}
			if err := records.MoveTask(ctx, tx, id, at, record.TaskRunning); err != nil {
				t.Fatal(err)
			}
			token, err := claim.AgentToken("legion", issueKey, agent)
			if err != nil {
				t.Fatal(err)
			}
			run, err := records.StartRun(ctx, tx, id, at, record.RunStart{
				Claim: token, StartedAt: started, Entry: record.RunEntry{Entry: entry, Task: "Work on " + task + "."},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: engine.StepID(issueKey, 7, ref.Place(), ref.Starts()),
						Task: task, Step: at.Position, Kind: at.Kind, Role: string(role), Agent: string(token), Generation: 7, StartedAt: &started}
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			return run
		}
		bAt := epoch.Add(-2 * time.Minute)
		bRun = start("b", retro, bStarted, 3, bAt)
		if err := records.MarkRetroStarted(ctx, tx, issueKey, 7, bAt); err != nil {
			return err
		}
		aRun = start("a", impl, aAgent, 5, epoch.Add(-time.Minute))
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		if issue == nil {
			t.Fatal("the test issue is missing")
		}
		_, err = recordtest.SeedAt(ctx, tx, records, *issue, phase.Implementing)
		return err
	})

	wantA := workflow.AgentOccupant{Task: "a", Place: 1, Agent: aAgent, ClaimAgent: aAgent}
	checkLive := func(t *testing.T, s workflow.State, planned string) {
		t.Helper()
		if len(s.Tasks) != 2 || s.Tasks[1].ID != "b" || s.Tasks[1].State != workflow.TaskRunning ||
			s.Tasks[1].At != 2 || s.Tasks[1].Wait != "" || len(s.Tasks[1].Line) < 2 || s.Tasks[1].Line[1].Phase != workflow.Retro {
			t.Fatalf("premise: task b must stand at its retro with no step wait; got %+v", s.Tasks)
		}
		if got := s.Tasks[1].Line[1].ClaimAgent; got != planned {
			t.Fatalf("premise: a new retro start would use %q, want %q", got, planned)
		}
		if len(s.OpenRuns) != 2 ||
			!slices.Contains(s.OpenRuns, workflow.OpenRun{Generation: 7, Task: "a", Place: 1, Role: string(role), Claim: string(aRun.Claim), Entry: 5}) ||
			!slices.Contains(s.OpenRuns, workflow.OpenRun{Generation: 7, Task: "b", Place: 2, Role: string(role), Claim: string(bRun.Claim), Entry: 3}) {
			t.Fatalf("premise: want distinct open implementer runs, a's newer entry 5 and b's retro entry 3; got %+v", s.OpenRuns)
		}
		wantB := workflow.AgentOccupant{Task: "b", Place: 2, Agent: planned, ClaimAgent: bStarted}
		if !s.RunningAgentsKnown || !slices.Equal(s.RunningAgents, []workflow.AgentOccupant{wantA, wantB}) {
			t.Fatalf("running agents while b's retro is open = %+v (known %t), want %+v and %+v", s.RunningAgents, s.RunningAgentsKnown, wantA, wantB)
		}
	}
	original := r.load(workflow.Event{})
	t.Run("original plan", func(t *testing.T) { checkLive(t, original, bStarted) })

	// Keep B's task, role and place, but change the plan's choice for its next start.
	// PutPlan keeps the existing runtime columns and does not rewrite either StepRef.
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		v.Version, v.GivenAt = 2, epoch
		tasks[0].PlanVersion, tasks[1].PlanVersion, steps[1].Agent = 2, 2, bPlanned
		return records.PutPlan(ctx, tx, v, tasks, steps)
	})
	replacement := r.load(workflow.Event{})
	t.Run("replacement plan", func(t *testing.T) { checkLive(t, replacement, bPlanned) })

	// End B by the exact stored reference. Leave both places and the displayed phase
	// unchanged: B still stands at its retro, running, with no wait and nothing owed, so it
	// keeps its reservation (freeing it would let a second start take the same agent). With
	// no open run left, its claim is the one its next start takes, the plan's, because a
	// relaunch reads the plan in force (the daemon's planRoleReader).
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if ended, ok, err := records.EndRun(ctx, tx, bRun.Ref, ""); err != nil {
			return err
		} else if !ok || ended.Ref != bRun.Ref {
			t.Fatalf("end b's started retro %v: got %+v (ended %t)", bRun.Ref, ended, ok)
		}
		return nil
	})
	s := r.load(workflow.Event{})
	if len(s.OpenRuns) != 1 || s.OpenRuns[0].Task != "a" || s.OpenRuns[0].Claim != string(aRun.Claim) {
		t.Fatalf("premise: want a's run alone after b's exact end; got %+v", s.OpenRuns)
	}
	wantBNext := workflow.AgentOccupant{Task: "b", Place: 2, Agent: bPlanned, ClaimAgent: bPlanned}
	if !s.RunningAgentsKnown || !slices.Equal(s.RunningAgents, []workflow.AgentOccupant{wantA, wantBNext}) {
		t.Fatalf("running agents after b's retro ended = %+v (known %t), want %+v and b still occupying the plan's next start %+v",
			s.RunningAgents, s.RunningAgentsKnown, wantA, wantBNext)
	}
}
