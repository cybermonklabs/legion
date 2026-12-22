package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Counting every link keeps the merge gate held and prevents the close after both tasks merge.
// The control links a pull request named by a task's run: close readiness must count that link.
func TestOnlyRunNamedLinksHoldTheCloseOfSeveralMerges(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{false, true} {
		name := "no run names the link"
		if named {
			name = "a run names the link"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), noCheckEngine()
			root := stepRoot(t, pool, phase.Merging)
			seedTasks(t, pool, root.Key, root.Generation, atMerge("a", record.TaskRunning), atMerge("b", record.TaskRunning))
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return engine.store.DeletePullRequest(t.Context(), tx, root.Repo, 42)
			})
			seedTaskPRs(t, pool, root.Key, "a", "b")
			for i, task := range []string{"a", "b"} {
				merger := seedReleasedAgent(t, pool, root.Key, claim.RoleMerger,
					claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber+i))
				run := seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: task, Kind: record.PlaceMerge}, merger,
					record.RunEntry{Entry: int64(i + 1), Task: "Merge the pull request."}, stepClock, true)
				if !run.PullRequest.Names(root.Repo, 44+i) {
					t.Fatalf("premise: task %s's run names %v, want %s#%d", task, run.PullRequest, root.Repo, 44+i)
				}
			}

			apply := applyFacts(t, pool, engine)
			if named {
				mustSpend(t, "the link to task b's pull request", apply("link-b", linkEvent(t, pool, root.Key, "", 2,
					intake.PullRequestLink{Repo: root.Repo, Number: 45})))
			} else {
				linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
			}
			root = storedIssue(t, pool, root.Key)
			if root.Phase != phase.Merging {
				t.Fatalf("premise: issue stands in %s, want merging", root.Phase)
			}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				held, err := engine.CloseHeld(ctx, tx, root)
				if err != nil {
					return err
				}
				if held != named {
					t.Errorf("merge gate held = %t, want %t", held, named)
				}
				entering, err := enteredAt(root, stepClock)
				if err != nil {
					return err
				}
				view, err := engine.closeWaitFrom(ctx, tx, root, entering)
				if err != nil {
					return err
				}
				links := view.wait.PullRequests
				if named && (len(links) != 1 || links[0].Number != 45 || links[0].Hold != record.PullRequestHoldOpen) || !named && len(links) != 0 {
					t.Errorf("pull request holds = %+v, want only the open task b link if named (%t)", links, named)
				}
				return nil
			})
			if named {
				return
			}

			mustSpend(t, "task a's merge", apply("merge-a", intake.PullRequestMerged{Repo: root.Repo, Number: 44,
				HeadSHA: "head-a", MergeSHA: waitRootMerge, Base: "main", MergedAt: stepClock}))
			mustSpend(t, "task b's merge", apply("merge-b", intake.PullRequestMerged{Repo: root.Repo, Number: 45,
				HeadSHA: "head-b", MergeSHA: waitLaterMerge, Base: "main", MergedAt: stepClock.Add(time.Second)}))
			closedDone(t, pool, root.Key, "both task merges with the unrelated link still open")
			tasks := tasksOf(t, pool, engine, root.Key)
			for i, task := range []string{"a", "b"} {
				pr := storedPullRequest(t, pool, root.Repo, 44+i)
				if tasks[task].State != record.TaskDone || pr == nil || pr.State != record.PullRequestMerged {
					t.Fatalf("after both merges task %s is %q and its pull request is %+v, want done and merged", task, tasks[task].State, pr)
				}
			}
			root = storedIssue(t, pool, root.Key)
			wait, err := storedWaitOf(root)
			if err != nil || wait.Entered.IsZero() {
				t.Fatalf("the stored close wait = %+v, %v; want an entry into verifying", wait, err)
			}
			answer := answerOf(root.Key, nil, passing("check-after-both-merges", waitLaterMerge))
			mustSpend(t, "the passing check after both merges", apply("close-read", intake.CloseChecksRead{Issue: root.Key,
				Generation: root.Generation, ReadAt: wait.Entered.Add(time.Second), Answer: &answer}))
			if got := storedIssue(t, pool, root.Key); got.Phase != phase.Done || got.Status != "done" {
				t.Fatalf("after both merges and a passing check the issue stands in %s at %s, want done", got.Phase, got.Status)
			}
			if pr := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); pr == nil || !pr.Linked || pr.State != record.PullRequestOpen {
				t.Fatalf("after the close the unrelated pull request is %+v, want it still open and linked", pr)
			}
		})
	}
}
