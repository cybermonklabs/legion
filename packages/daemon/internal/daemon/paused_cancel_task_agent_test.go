package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// On a plan of two tasks whose implementer steps run under two agents that differ (impl-a and
// impl-b), while the implementer's phases row now names a's impl-a, outbox.pausedCancel's
// OpenWorkers rule returns each open step's own worker (workflow.StepWorker over OpenRuns) and
// never reads the role's phases row:
//   - when both tasks run, both impl-a and impl-b are answered;
//   - when task a is held so only task b is open, impl-b alone is answered and a's impl-a is not.
//
// The fault it catches is pausedCancel selecting one worker per role. Its control is replacing
// workflow.StepWorker(r.project, key, step, runs) with workflow.RoleWorker(r.project, key, step.Role, runs):
// subtest 1 returns impl-a alone after token deduplication and subtest 2 returns impl-a instead of impl-b.
func TestPausedCancelReadsEachTasksStepsAgent(t *testing.T) {
	t.Parallel()
	const key = pauseIssue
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

	for _, tc := range []struct {
		name   string
		aState record.TaskState
		want   []claim.Token
	}{
		{
			name:   "both tasks open at implementer under different agents",
			aState: record.TaskRunning,
			want:   []claim.Token{implA, implB},
		},
		{
			name:   "task a held and only task b open while the role's row names task a's agent",
			aState: record.TaskHeld,
			want:   []claim.Token{implB},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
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

			runner := &outbox{pool: pool, records: projectRecords{Store: records, project: "LEGION"}, project: "legion",
				backstop: time.Hour, now: func() time.Time { return givenAt }, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return givenAt }}
			openWorkers := runner.pausedCancel().OpenWorkers
			var got []claim.Token
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				got, err = openWorkers(ctx, tx, key)
				return err
			}); err != nil {
				t.Fatalf("pausedCancel.OpenWorkers: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("pausedCancel.OpenWorkers = %v, want %v", got, tc.want)
			}
		})
	}
}
