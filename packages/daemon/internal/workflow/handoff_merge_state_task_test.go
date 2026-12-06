package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A reviewer's completion asks for the merge state of its task's pull request, not the issue's
// branch. Tasks a and b each stand at their review, b having taken legion/LEGION-209 first and a
// legion/LEGION-209.a. The reviewer completed a's technical review of its confirmed conflicting
// head, while b's pull request is clean and owes no read. The completion of a asks for a read of
// legion/LEGION-209.a alone. The fault it catches is askMergeState reading PullRequestRow for the
// issue, b's clean pull request, so a's completed technical review asks for no read.
func TestAReviewersCompletionAsksAMergeStateReadOfItsTasksPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	openTree(t, pool)
	parent := "LEGION-208"
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parent,
		Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "V", LastDispatchSeq: 1})
	seedTasks(t, pool, "LEGION-209", 1,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"", ""}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		for _, task := range []string{"b", "a"} {
			if _, err := records.AssignTaskBranch(t.Context(), tx, "LEGION-209", 1, task); err != nil {
				return err
			}
			if err := records.MoveTask(t.Context(), tx, "LEGION-209", 1, task, stepPlace(2), record.TaskRunning); err != nil {
				return err
			}
		}
		return nil
	})
	seedPR(t, pool, record.PullRequest{Issue: "LEGION-209", Repo: "acme/widgets", Number: 41, Branch: "legion/LEGION-209.a", Base: "main",
		HeadSHA: "head-a", ConflictingHead: "head-a", Mergeability: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		Failing: []string{}, State: record.PullRequestOpen})
	seedPR(t, pool, record.PullRequest{Issue: "LEGION-209", Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-209", Base: "main",
		HeadSHA: "head-b", Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean, Failing: []string{}, State: record.PullRequestOpen})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2,
		HandoffRecord: "review-a", HandoffVersion: 1, HandoffCommit: "head-a"})
	engine := testEngine(config.DesignGateRootIssues, nil)
	var asked [][]string
	// Capture the callback's string arguments without giving the test its signature: the handler
	// must supply both the issue and the branch, not merely an issue a reader must choose on.
	callback := reflect.ValueOf(&engine.cfg.ReadMergeState).Elem()
	callback.Set(reflect.MakeFunc(callback.Type(), func(args []reflect.Value) []reflect.Value {
		var call []string
		for _, arg := range args {
			call = append(call, arg.String())
		}
		asked = append(asked, call)
		return nil
	}))
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.askMergeState(ctx, tx, intake.HandoffComplete{Issue: "LEGION-209", Generation: 1,
			Role: claim.RoleReviewer, Task: "a", Commit: "head-a", HandoffRecord: "review-a", HandoffVersion: 1})
	})
	if want := [][]string{{"LEGION-209", "legion/LEGION-209.a"}}; !reflect.DeepEqual(asked, want) {
		t.Fatalf("a's reviewer completion asked for merge-state reads %v, want %v: a's branch alone, not b's on the issue's branch", asked, want)
	}
}
