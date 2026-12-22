package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// heldPlanIssue is the issue the test below seeds, in pullRequestsProject.
const heldPlanIssue = "LEGION-411"

// seedHeldPlanReview writes heldPlanIssue as a release before the hold of a plan's unrecorded needs
// left it: a plan of two tasks, a and b, each an implementer's step and a reviewer's, with every
// stored needs array empty (record.NeedsUnrecorded), which no writer of this release stores, so the
// rows are written directly; a running at its reviewer's step on its own branch with its own pull
// request acme/widgets#41 open there, on which the reviewer has decided nothing, and b waiting; and
// the issue's copy in reviewing with no hold, where those rows stood before the release that holds
// such a plan, so the hold is the load's to write (record.SinksHold).
func seedHeldPlanReview(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	token, err := claim.ProjectToken(pullRequestsProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", pullRequestsProject, err)
	}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: heldPlanIssue, Tree: heldPlanIssue, Project: pullRequestsProject, Title: heldPlanIssue, Generation: 1,
			Status: "needs_review", Rank: "A", HandedOver: true, LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets"}
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		roles := plan.BuiltinRoles()
		version := record.PlanVersion{Issue: heldPlanIssue, Generation: 1, Version: 1, Source: record.PlanSourceDefault,
			GivenAt: pullRequestsNow.Add(-2 * time.Hour)}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, task := range []string{"a", "b"} {
			tasks = append(tasks, record.PlanTask{Issue: heldPlanIssue, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
				State: record.TaskWaiting})
			for i, role := range []string{"implementer", "reviewer"} {
				steps = append(steps, record.PlanStep{Issue: heldPlanIssue, Generation: 1, Task: task, Position: i + 1, Role: role,
					Type: roles[role].Type})
			}
		}
		if err := records.PutPlan(ctx, tx, version, tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		a, err := recordtest.TaskOf(ctx, tx, records, heldPlanIssue, 1, "a")
		if err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, a, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		branch, err := records.AssignTaskBranch(ctx, tx, a)
		if err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: heldPlanIssue, Repo: "acme/widgets", Number: 41, Branch: branch,
			Base: "main", HeadSHA: "4141414141414141414141414141414141414141", State: record.PullRequestOpen,
			HeadUpdatedAt: pullRequestsNow.Add(-time.Hour), Generation: 1, Failing: []string{}}); err != nil {
			return err
		}
		written, err := records.Issue(ctx, tx, heldPlanIssue)
		if err != nil || written == nil {
			return fmt.Errorf("read %s back: %v", heldPlanIssue, err)
		}
		if err := records.PutStanding(ctx, tx, *written, record.PhaseCopy{Phase: phase.Reviewing}); err != nil {
			return err
		}
		if _, err := records.OpenTreeLifecycle(ctx, tx, token, heldPlanIssue, treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		// The person's approval of the root's spec, so its tree is not held by its gate.
		return records.PutGate(ctx, tx, record.DesignGate{Issue: heldPlanIssue, Step: record.DesignStepSpec, ArtifactID: "artifact-" + heldPlanIssue,
			LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	}); err != nil {
		t.Fatalf("seed %s: %v", heldPlanIssue, err)
	}
}

// heldPlanStands is where the record holds heldPlanIssue now: its phase and its hold.
func heldPlanStands(t *testing.T, st *store.Store) (phase.Phase, *record.Hold) {
	t.Helper()
	issue, err := store.ReadOnly(context.Background(), st.Pool(), "read "+heldPlanIssue, func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return record.NewStore().Issue(ctx, tx, heldPlanIssue)
	})
	if err != nil || issue == nil {
		t.Fatalf("read %s: %v", heldPlanIssue, err)
	}
	return issue.Phase, issue.Hold
}

// The state route reads the whole state in one read-only snapshot (readSnapshot), and its review
// rounds through the workflow core (projection.Inputs.Rounds, the core's RoundsWaitOnMergeState),
// whose load of an issue held for its plan's unrecorded needs (record.SinksHold) wrote the hold
// (Engine.HoldForSinks) before it refused the issue, so the route answered 500 for the whole state
// once a task of such a plan stood at its review step (quality review of #11469, Q3). A read of the
// core's state writes nothing (corerun.Reading): the route answers 200 and serves what main served
// there, the issue in reviewing as the record holds it and task a with no merge wait, since its
// reviewer decided nothing; and the record still holds the issue in reviewing with no hold. The
// control: the load of an apply (a settle of the issue) still writes the hold, from reviewing, and
// refuses the apply (corerun.ErrSubjectHeld).
func TestTheStateOfAnIssueHeldForItsPlansNeedsIsReadWithoutWritingTheHold(t *testing.T) {
	t.Parallel()
	t.Run("the state route's read-only snapshot", func(t *testing.T) {
		t.Parallel()
		st := testpg.CloneStore(t, "legion_api_test")
		seedHeldPlanReview(t, st)
		handler := api.NewServer("127.0.0.1", 8437, api.Options{State: pullRequestsState{}, StateTransactions: st.Pool(),
			OperatorToken: pullRequestsOperator}).Handler
		var body struct {
			Issues map[string]struct {
				Phase string `json:"phase"`
				Tasks []struct {
					ID        string          `json:"id"`
					Phase     string          `json:"phase"`
					MergeWait json.RawMessage `json:"mergeWait"`
				} `json:"tasks"`
			} `json:"issues"`
		}
		if err := json.Unmarshal(stateServedAt(t, handler, "/legion/v1/state", api.DaemonAPIVersion()), &body); err != nil {
			t.Fatalf("decode the state: %v", err)
		}
		served, found := body.Issues[heldPlanIssue]
		if !found || served.Phase != string(phase.Reviewing) || len(served.Tasks) != 2 || served.Tasks[0].ID != "a" ||
			served.Tasks[0].Phase != string(phase.Reviewing) || served.Tasks[0].MergeWait != nil {
			t.Fatalf("the state serves %s %+v (found %v), want it in reviewing with task a in reviewing and no merge wait", heldPlanIssue, served, found)
		}
		if at, hold := heldPlanStands(t, st); at != phase.Reviewing || hold != nil {
			t.Fatalf("after the state's read the record holds %s %s (hold %+v), want reviewing with no hold: the read wrote nothing", heldPlanIssue, at, hold)
		}
	})
	t.Run("control: the load of an apply writes the hold", func(t *testing.T) {
		t.Parallel()
		st := testpg.CloneStore(t, "legion_api_test")
		seedHeldPlanReview(t, st)
		records := record.NewStore()
		events := workflowtest.Core(records, workflow.New(records, workflow.Config{Project: pullRequestsProject}, nil, workflowtest.Core))
		var settled error
		if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if settled = events.Settle(ctx, tx, heldPlanIssue, "held-plan-settle"); errors.Is(settled, corerun.ErrSubjectHeld) {
				return nil
			}
			return settled
		}); err != nil || !errors.Is(settled, corerun.ErrSubjectHeld) {
			t.Fatalf("the settle of %s = %v (transaction %v), want it refused for the hold", heldPlanIssue, settled, err)
		}
		if at, hold := heldPlanStands(t, st); at != phase.Held || hold == nil || hold.Reason != record.HoldPlanSinks || hold.From != phase.Reviewing {
			t.Fatalf("after the settle the record holds %s %s (hold %+v), want held from reviewing for its plan's unrecorded needs", heldPlanIssue, at, hold)
		}
	})
}
