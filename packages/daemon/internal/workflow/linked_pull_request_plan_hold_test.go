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

func TestALinkOnlyMergeUsesTheSameLinkForItsQueueRemovalAndCloseHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		withOwn bool
	}{
		{name: "no own pull request"},
		{name: "own pull request still open", withOwn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const task = "review"
			pool, engine := migratedPool(t), noCheckEngine()
			root := stepRoot(t, pool, phase.Merging)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "work", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: task, steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"work"},
					state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				for _, name := range []string{"work", task} {
					id := storedTaskID(t, tx, engine.store, root.Key, root.Generation, name)
					if _, err := engine.store.AssignTaskBranch(t.Context(), tx, id); err != nil {
						return err
					}
				}
				if !tc.withOwn {
					return engine.store.DeletePullRequest(t.Context(), tx, root.Repo, 42)
				}
				return nil
			})
			merger := seedReleasedAgent(t, pool, root.Key, claim.RoleMerger, claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber))
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: task, Kind: record.PlaceMerge}, merger, record.RunEntry{}, stepClock, true)
			apply := applyFacts(t, pool, engine)
			linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
			pr := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number)
			root = storedIssue(t, pool, root.Key)
			want := 1
			if tc.withOwn {
				want = 0
			}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				named, planned, err := engine.store.PlanRunPullRequests(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				if !planned || runNamesPullRequest(named, engine.RepositoryRenames().Same, pr.Repo, pr.Number) {
					t.Fatalf("premise: planned=%t, named links=%+v; want an owner plan whose runs do not name the link", planned, named)
				}
				holds, err := setHolds(ctx, engine.store, engine.RepositoryRenames(), tx, root.Key)
				if err != nil {
					return err
				}
				if len(holds) != want || want == 1 && (holds[0].row == nil || holds[0].row.Number != pr.Number || holds[0].row.Repo != pr.Repo) {
					t.Errorf("close holds = %+v; want %d for the open linked pull request", holds, want)
				}
				at, err := MergingAt(ctx, engine.store, tx, root.Key, func(string) string { return pr.Repo },
					engine.RepositoryRenames().Same, pr.Number, pr.HeadSHA)
				if err != nil {
					return err
				}
				if want == 1 && (at.Left != "" || at.Task != task || at.Merger != merger) ||
					want == 0 && (at.Left == "" || at.Merger != "") {
					t.Errorf("queue removal reads task %q, merger %q, left %q; want a route to %s's merger only without an own pull request", at.Task, at.Merger, at.Left, task)
				}
				return nil
			})
			mustSpend(t, "the linked pull request leaving the queue", apply("dequeue", intake.PullRequestDequeued{
				Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Reason: "CI_FAILURE",
			}))
			if got := len(issueOutboxOf(t, pool, root.Key, "merge_queue_read")); got != want {
				t.Errorf("queued %d merge-queue reads; want %d", got, want)
			}
			mustSpend(t, "the queue read finding the linked pull request open", apply("dequeue-read", intake.MergeQueueReadDone{
				Issue: root.Key, Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA,
			}))
			if got := len(issueOutboxOf(t, pool, root.Key, "merge_queue_removal")); got != want {
				t.Errorf("queued %d merger notices; want %d", got, want)
			}
			mustSpend(t, "the later merge of the link", apply("linked-merge", deployMerged))
			if tc.withOwn {
				stillOpen(t, pool, root.Key, phase.Merging, "the linked merge with an own pull request still open")
			} else {
				closedDone(t, pool, root.Key, "the linked merge with no own pull request")
				if got := storedIssue(t, pool, root.Key).Merge; got.Number != pr.Number || got.Repo != pr.Repo {
					t.Fatalf("the merge snapshot = %+v; want the same link the hold and the merger read", got)
				}
			}
		})
	}
}
