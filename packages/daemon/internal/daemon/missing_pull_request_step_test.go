package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedCoderHandoff records CAPTURE-1 standing at step 1 of its one task a, `coder implementer`,
// whose coder is a role of the plan of the type implementation: a stored run under the coder's step
// claim there, and the coder's own row completed at handoff-a, a pass with no pull request
// recorded for the task.
func seedCoderHandoff(t *testing.T, pool *store.Pool) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	v := record.PlanVersion{Issue: "CAPTURE-1", Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	rows := []record.PlanTask{{Issue: "CAPTURE-1", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting}}
	steps := []record.PlanStep{
		{Issue: "CAPTURE-1", Generation: 1, Task: "a", Position: 1, Role: "coder", Type: "implementation", Agent: "coder"},
		{Issue: "CAPTURE-1", Generation: 1, Task: "a", Position: 2, Role: "implementer", Type: "implementation", Agent: "implementer"},
	}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, rows, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, "CAPTURE-1", 1)
		if err != nil {
			return err
		}
		task, found := stored.TaskOf("a")
		if !found {
			t.Fatalf("read task a of CAPTURE-1 at generation 1: the plan holds no such task")
		}
		if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, "a")); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, task.ID, place, record.TaskRunning); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: "CAPTURE-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "CAPTURE-1",
			Project: "CAPTURE", Title: "root", Phase: phase.Step, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Step); err != nil {
			return err
		}
		run, found, err := records.LatestRun(ctx, tx, "CAPTURE-1", place.StepPlace("a"))
		if err != nil {
			return err
		}
		if !found {
			step, _ := record.StepAt(stored.Steps["a"], place)
			role := record.PlaceRole(record.PlaceStep, step)
			token, err := record.StepRunClaim("CAPTURE", "CAPTURE-1", role, step, true)
			if err != nil {
				return err
			}
			at := v.GivenAt
			if run, err = records.StartRun(ctx, tx, task.ID, place, record.RunStart{Claim: token, StartedAt: at,
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()),
						Task: "a", Kind: place.Kind, Step: 1, Role: string(role), Type: string(step.Type),
						Agent: string(token), Generation: 1, StartedAt: &at}
				}}); err != nil {
				return err
			}
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-1", Role: claim.Role("coder"), Claim: run.Claim,
			HandoffCommit: "handoff-a", Summary: "coded", Verdict: "pass", StepTask: "a", StepPlace: 1, CompletedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("seed CAPTURE-1 at its coder's step: %v", err)
	}
}

// Both reads must recognize the handoff from a custom implementation role, not only
// from the built-in implementer.
// A read keyed to the issue-wide branch or the built-in role misses the coder's report.
func TestAMissingPullRequestOfACustomImplementationStepIsTold(t *testing.T) {
	t.Parallel()
	const issue, branch = "CAPTURE-1", "legion/CAPTURE-1.a"
	const reason = "Task a of CAPTURE-1 stays at its coder step: the coder passed at handoff-a, and GitHub shows no open pull request on acme/widgets legion/CAPTURE-1.a. " +
		"Tell the coder (envoy_publish to `notifications.role.legion-capture-capture-1-coder`) to open the task's pull request from legion/CAPTURE-1.a; the daemon records it and moves the task to its next step once it is open at handoff-a. " +
		"When the work should not go on, decide CAPTURE-1's phase as for a pull request closed without merging."
	for _, tc := range []struct {
		name string
		read func(w *workflowRuntime) error
	}{
		{"the read a completion queues", func(w *workflowRuntime) error {
			_, err := w.readIssuePullRequest(context.Background(), issue, "a")
			return err
		}},
		{"the daemon's start read", func(w *workflowRuntime) error {
			w.readIssuesAtStart(context.Background())
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			seedCoderHandoff(t, pool)
			server, listed := listingStandIn(t)
			w := readRuntime(pool, server.URL, quietLogger())

			err := tc.read(w)
			if got := listed(); err != nil || len(got) != 1 || got[0] != "acme:"+branch {
				t.Fatalf("the read listed the open pull requests on %v, %v; want the task's branch %s once, no error", got, err, branch)
			}
			notices := noticesOfKind(t, pool, issue, "pull-request-missing")
			if len(notices) != 1 || notices[0].Role != claim.RoleArchitect || notices[0].Reason != reason {
				t.Fatalf("the read queued pull-request-missing %+v, want one notice to the architect with reason %q", notices, reason)
			}
		})
	}
}
