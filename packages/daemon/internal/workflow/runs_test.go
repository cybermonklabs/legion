package workflow

// The run fencing: a tree's generation is what says which run a worker's task and its completion
// belong to, and these are the transitions that turn a run over or refuse work from one that is
// past.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A human moving an in-flight child back to todo starts the child's next run: the child re-enters
// the workflow at generation 2. The worker of the prior run stays live, but a handoff it reports is
// fenced to that previous generation. Re-entry queues no suspension: roles stay live while the
// child remains in the workflow.
func TestAnInFlightChildSetBackToTodoKeepsThePreviousRunsWorkerLive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		phase phase.Phase
		role  claim.Role
	}{
		{name: "implementing", phase: phase.Implementing, role: claim.RoleImplementer},
		{name: "planning under an open gate", phase: phase.Planning, role: claim.RolePlanner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			approved := 1
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 3}, phase.Implementing)
			seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 1, ApprovedVersion: &approved})
			parentKey := "LEGION-208"
			seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parentKey,
				Phase: tc.phase, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 4}, tc.phase)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: tc.role, Claim: "child-worker", Pass: 1})
			engine := testEngine(config.DesignGateRootIssues, nil)

			if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "dispatch", "child-back-to-todo", intake.DispatchIssue{
				Key: "LEGION-209", ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated", Status: "todo", Title: "child", Parent: "LEGION-208", Rank: "V",
			}, engine, admissionStub{}); err != nil {
				t.Fatalf("ApplyFact child todo: %v", err)
			}

			rows, err := pool.Query(ctx, "select payload->>'op', payload->>'role', (payload->>'generation')::bigint from outbox where kind = 'supervise' and issue = $1 order by id", "LEGION-209")
			if err != nil {
				t.Fatalf("list the child's supervise rows: %v", err)
			}
			defer rows.Close()
			var suspends int
			for rows.Next() {
				var op, role string
				var generation int64
				if err := rows.Scan(&op, &role, &generation); err != nil {
					t.Fatalf("scan a supervise row: %v", err)
				}
				if op == "suspend" {
					suspends++
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("iterate the child's supervise rows: %v", err)
			}
			if suspends != 0 {
				t.Fatalf("suspends of the interrupted run = %d, want none while the child remains in the workflow", suspends)
			}
			if child := storedIssue(t, pool, "LEGION-209"); child.Generation != 2 || child.Phase == phase.Done || child.Phase == phase.Held {
				t.Fatalf("the child after its todo stands in %s at generation %d, want it re-entered in the workflow at generation 2",
					child.Phase, child.Generation)
			}
		})
	}
}

// A child taken back to todo re-enters at a new generation while its interrupted worker remains
// live. The claim token is stable across runs, so the daemon names the completion's run from the
// task the worker took; a completion of a generation the issue has left changes nothing.
func TestACompletionFromAnInterruptedRunIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	approved := 1
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 3}, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 1, ApprovedVersion: &approved})
	parentKey := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parentKey,
		Phase: phase.Planning, Generation: 2, Status: "in_progress", Rank: "V", LastDispatchSeq: 6}, phase.Planning)
	planner := wakeTokenOf(t, "LEGION-209", claim.RolePlanner)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RolePlanner, Claim: planner})
	engine := testEngine(config.DesignGateRootIssues, nil)

	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "stale-handoff", intake.HandoffComplete{
		Issue: "LEGION-209", Role: claim.RolePlanner, Claim: planner, Summary: "the plan of the run that was interrupted",
		HandoffRecord: "plan-of-generation-1", HandoffVersion: 1, Generation: 1,
	}, completion(pool, engine, "stale-handoff"), engine, admissionStub{})
	if err != nil {
		t.Fatalf("apply the stale completion: %v", err)
	}

	if result.Refusal == nil || result.Refusal.Code != "HANDOFF_STALE_GENERATION" {
		t.Fatalf("the stale completion = %+v, want a HANDOFF_STALE_GENERATION refusal", result.Refusal)
	}
	var got record.Issue
	records := record.NewStore()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, "LEGION-209")
		if err != nil || issue == nil {
			return err
		}
		got = *issue
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got.Phase != phase.Planning {
		t.Fatalf("the child is in %s, want planning: the interrupted run's plan advanced the new one", got.Phase)
	}

	// The run the child is actually on reports the same phase, and it moves.
	live, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "live-handoff", intake.HandoffComplete{
		Issue: "LEGION-209", Role: claim.RolePlanner, Claim: planner, Summary: "the new run's plan",
		HandoffRecord: "plan-of-generation-2", HandoffVersion: 2, Generation: 2,
	}, completion(pool, engine, "live-handoff"), engine, admissionStub{})
	if err != nil || live.Refusal != nil {
		t.Fatalf("apply the live completion = %+v, %v; want it taken", live.Refusal, err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, "LEGION-209")
		if err != nil || issue == nil {
			return err
		}
		got = *issue
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got.Phase != phase.Implementing {
		t.Fatalf("after the live completion the child is in %s, want implementing", got.Phase)
	}
}
