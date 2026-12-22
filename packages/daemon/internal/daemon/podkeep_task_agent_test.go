package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// On a plan of two tasks whose implementer steps run under two agents that differ (impl-a and
// impl-b), while the implementer's phases row now names a's impl-a, supervision.openPhaseWorker
// picks the live claim of an open step's own agent (workflow.StepWorker over OpenRuns) and never
// reads the role's phases row:
//   - when task a is held so only task b is open and both impl-a and impl-b run in the round's
//     pod, openPhaseWorker picks impl-b;
//   - when both tasks are open and impl-a's session has ended, so its claim is queued with no
//     process, while impl-b runs in the round's pod, openPhaseWorker picks impl-b rather than
//     answering none.
//
// The fault it catches is openPhaseWorker selecting a role's first run instead of each step's.
// The control is replacing workflow.StepWorker(s.plan.project, issue, step, runs) with
// workflow.RoleWorker(s.plan.project, issue, step.Role, runs): subtest 1 picks impl-a and subtest 2 answers none.
func TestOpenPhaseWorkerReadsEachTasksStepsAgent(t *testing.T) {
	t.Parallel()
	const (
		key    = pauseIssue
		podUID = "pod-uid-208"
	)
	implA, err := claim.AgentToken("legion", key, "impl-a")
	if err != nil {
		t.Fatal(err)
	}
	implB, err := claim.AgentToken("legion", key, "impl-b")
	if err != nil {
		t.Fatal(err)
	}
	architect := mustClaimToken(t, key, claim.RoleArchitect)
	givenAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	round := supervise.PodRound(podUID)
	loc := &runtime.Locator{Sandbox: &runtime.SandboxLocator{PodUID: podUID}}

	for _, tc := range []struct {
		name   string
		aState record.TaskState
		aClaim supervise.ClaimState
		// aLoc is the process impl-a's claim records, nil for none.
		aLoc *runtime.Locator
	}{
		{
			name:   "task a is held and both agents are live in the round's pod",
			aState: record.TaskHeld,
			aClaim: supervise.StateIdle,
			aLoc:   loc,
		},
		{
			name:   "both tasks are open and only task b's agent is live in the round's pod",
			aState: record.TaskRunning,
			aClaim: supervise.StateQueued,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			st := outboxTreeStore(t, pool)
			records := record.NewStore()
			putOutboxIssue(t, pool, records, podIssueRecord())
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: givenAt}
				tasks := []record.PlanTask{
					{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: tc.aState,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
					{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Do b.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
				}
				steps := []record.PlanStep{
					{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-a"},
					{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-b"},
				}
				if err := seedRunningPlan(ctx, tx, records, v, tasks, steps,
					map[string]record.RunEntry{"a": {Entry: 2}, "b": {Entry: 1}}, map[string]claim.Token{"a": implA, "b": implB}); err != nil {
					return err
				}
				if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer,
					Claim: implB, StepTask: "b", StepPlace: 1, Entry: 1}); err != nil {
					return err
				}
				return records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer,
					Claim: implA, StepTask: "a", StepPlace: 1, Entry: 2})
			}); err != nil {
				t.Fatalf("seed two-task plan and phases: %v", err)
			}

			keep, err := st.PodKeepOf(ctx, "legion", key)
			if err != nil {
				t.Fatalf("PodKeepOf: %v", err)
			}
			sup := &supervision{
				plan:       plan{project: "legion"},
				supervisor: &supervisor{store: st},
			}
			group := []supervise.Claim{
				{Token: implA, Issue: key, Role: claim.RoleImplementer, State: tc.aClaim, Locator: tc.aLoc},
				{Token: implB, Issue: key, Role: claim.RoleImplementer, State: supervise.StateIdle, Locator: loc},
			}
			got, ok, err := sup.openPhaseWorker(ctx, key, group, round, keep)
			if err != nil {
				t.Fatalf("openPhaseWorker: %v", err)
			}
			if !ok || got.Token != implB {
				t.Fatalf("openPhaseWorker = (%s, %t), want (%s, true)", got.Token, ok, implB)
			}
		})
	}
}
