package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestAKeyedAgentsLookTaskEndsOnItsClaimWhenItsIssueRunsAgain(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	r := newLookEndsRig(t, base)
	r.seedChildCheckOf(base.Add(-time.Hour), 0)
	child := *readIssue(t, r.pool, lookEndsChild)
	child.Phase = phase.Testing
	putOutboxIssue(t, r.pool, r.records, child)
	child = *readIssue(t, r.pool, lookEndsChild)
	child.Phase = phase.Done
	putOutboxIssue(t, r.pool, r.records, child)
	worker := mustClaimToken(t, lookEndsChild, claim.RoleImplementer)
	seedStepWorker(t, r.pool, lookEndsChild, claim.RoleTester, worker)
	confirmOutboxNeverMerged(t, r.pool, lookEndsChild)

	r.apply("child-runs-again", asTheIssueWorkerReads(t, r.pool, intake.DispatchIssue{Key: lookEndsChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: "child", Parent: lookEndsRoot, Rank: "V"}))
	rows := outboxClaimRequests(t, r.pool, lookEndsChild, "retire_look")
	if len(rows) != 1 {
		t.Fatalf("re-entry queued %d retire_look rows, want one", len(rows))
	}
	assertClaimTarget(t, lookEndsChild, rows[0], worker, worker)
}

func TestAStepStopSuspendsTheAgentThatRanTheStoppedStep(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const key, role = "LEGION-208", claim.RoleImplementer
	runner, sup, pool := runnerIn(t, phase.Implementing, "in_progress", &outboxPublisher{}, quietLogger())
	records := record.NewStore()
	architect := mustClaimToken(t, key, claim.RoleArchitect)
	worker := mustClaimToken(t, key, claim.RoleReviewer)
	other := mustClaimToken(t, key, role)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: time.Now()}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build it.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
		step := record.PlanStep{Issue: key, Generation: 1, Task: "a", Position: 1, Role: string(role), Type: "implementation",
			AgentKey: "a", Agent: "reviewer"}
		return seedRunningPlan(ctx, tx, records, v, []record.PlanTask{task}, []record.PlanStep{step}, nil,
			map[string]claim.Token{"a": worker})
	}); err != nil {
		t.Fatal(err)
	}
	seedStepWorker(t, pool, key, role, worker)
	for _, token := range []claim.Token{worker, other} {
		m, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key, Role: role,
			State: supervise.StateQueued})
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Handle(ctx, supervise.RequestSpawn{Claim: token, Exempt: true}); err != nil {
			t.Fatal(err)
		}
		readyClaimAs(t, sup, token, role, "ses-"+string(token))
	}
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	result, err := intake.ApplyFact(ctx, pool, "test", "stop", intake.TaskStopped{Issue: key, Task: "a", By: architect}, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("stop task = %+v, %v; want applied", result.Refusal, err)
	}
	var row record.OutboxRow
	if err := pool.QueryRow(ctx, `select id, kind, issue, payload from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'step_stop'`, key).Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update phases set claim = $1 where issue = $2 and role = $3`, other, key, role); err != nil {
		t.Fatal(err)
	}
	if err := runner.execute(ctx, row); err != nil {
		t.Fatal(err)
	}
	stopped, _ := sup.Machine(worker)
	untouched, _ := sup.Machine(other)
	if got := stopped.Claim().State; got != supervise.StateQueued {
		t.Fatalf("the agent that ran the stopped step = %s, want queued, its session ended", got)
	}
	if got := untouched.Claim().State; got != supervise.StateReady {
		t.Fatalf("the agent in the later phase row = %s, want ready", got)
	}
	decoded, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatal(err)
	}
	assertClaimTarget(t, key, decoded.(record.SuperviseRequest), worker, worker)
}
