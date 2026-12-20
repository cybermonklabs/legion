package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// B, the task that merges, implements nothing: its one step is a tester's, and it needs A, or A and
// C. A person merges A's pull request into main before B's join, so the join leaves B's branch
// holding nothing main lacks and the outbox's join opens no pull request of B (the daemon's
// openTaskPullRequest); the deleted row stands for that. Then a commit main lacks lands on B's
// branch, and the event that brings it asks the outbox to open B's pull request, a task_branch row
// that asks the open (record.TaskBranch.OpenPullRequest), whose run compares B's branch with main
// as the join's does:
//   - "a step's cleanup push": B's tester pushes a cleanup commit after its tests, as its role text
//     tells it (prompts/roles/pod.md, the neutral-cleanup procedure), and GitHub's push of B's
//     branch arrives (intake.Push);
//   - "a repaired join": GitHub refused the merge of C into B's branch as a conflict, so B's first
//     step repairs the join and pushes it onto B's branch, as its start's text tells it
//     (joinToRepair), and the same push arrives;
//   - "a child merged into its branch": the pull request of a Dispatch child, LEGION-209, stacked
//     on B's branch, is merged there (intake.PullRequestMerged), and no push is applied.
//
// The fault it catches is a commit on the branch of a task none of whose steps implements, after a
// join that found nothing ahead, that no pull request ever holds, so the task reaches its merge
// with work main lacks and no pull request of its own (its control: Engine.push and Engine.merged
// without their ask, under which every route queues no open). The controls queue none: B with a
// pull request of its own, open or closed without a merge, and A, a task whose step implements,
// pushed to with no pull request of its own recorded.
func TestACommitOnTheBranchOfATaskWithNoPullRequestAsksItsOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		conflict bool
		// child merges a child's pull request into B's branch where a push is applied otherwise.
		child bool
		// own is B's own pull request's state at the commit, "" for none.
		own  record.PullRequestState
		want bool
	}{
		{name: "a step's cleanup push", want: true},
		{name: "a repaired join", conflict: true, want: true},
		{name: "a child merged into its branch", child: true, want: true},
		{name: "control: its own pull request open", own: record.PullRequestOpen},
		{name: "control: its own pull request closed", own: record.PullRequestClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tasks := []planTask{{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)}}
			needs := []string{"a"}
			if tc.conflict {
				tasks = append(tasks, planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, state: record.TaskRunning, place: stepPlace(1)})
				needs = append(needs, "c")
			}
			tasks = append(tasks, planTask{id: "b", steps: []string{"tester"}, agents: []claim.Agent{"test-b"}, needs: needs, state: record.TaskWaiting})
			f := newAttestationFixture(t, tasks...)
			key, pullB := f.issue.Key, f.pulls["b"]
			if tc.own == "" {
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					return record.NewStore().DeletePullRequest(t.Context(), tx, pullB.Repo, pullB.Number)
				})
			}
			apply := applyFactsRaw(t, f.pool, f.engine)

			mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
			if tc.conflict {
				mustTake(t, "C's implementation", f.complete("c", claim.RoleImplementer, "impl-c", "", "c-report"))
			}
			pullA := f.pulls["a"]
			mustTake(t, "a person's merge of A's pull request into main", apply("merged-a", intake.PullRequestMerged{
				Repo: pullA.Repo, Number: pullA.Number, HeadSHA: "head-a", MergeSHA: "merge-a", Base: "main", MergedAt: stepClock.Add(time.Hour)}))
			if tc.conflict {
				var joined intake.TaskJoined
				onTask(t, f.pool, f.engine, key, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					row, _ := s.plan.TaskOf("b")
					sources, ready := s.plan.JoinInputs("b")
					if !ready {
						t.Fatalf("setup: B has no passed input heads for its join")
					}
					joined = intake.TaskJoined{Issue: key, Generation: s.issue.Generation, Task: "b", Branch: row.BranchOf(key), Needs: row.Needs,
						Attempt: row.JoinAttempt, Conflicts: []string{"c"}, Head: "head-b", SourceHeads: sources,
						Inputs: map[string]string{"a": sources["a"]}}
					return nil
				})
				joinFactSpent(t, "B's join, C's merge refused as a conflict", apply(fmt.Sprintf("joined:%s:%d", key, joined.Attempt), joined))
			} else {
				joinsEndAll(t, f.pool, f.engine)
			}
			deliverStart(t, f.pool, key, "b", claim.RoleTester)
			b := tasksOf(t, f.pool, f.engine, key)["b"]
			branch := b.BranchOf(key)
			if b.State != record.TaskRunning || b.StepWait == record.StepWaitJoin || branch != pullB.Branch {
				t.Fatalf("setup: after its join B is %s waiting %q on %s; want it running its tester's step on %s", b.State, b.StepWait, branch, pullB.Branch)
			}
			if tc.own == record.PullRequestClosed {
				closed := stepClock.Add(2 * time.Hour)
				mustTake(t, "the close of B's pull request without a merge", apply("closed-b", intake.PullRequestClosed{Repo: pullB.Repo,
					Number: pullB.Number, HeadSHA: pullB.HeadSHA, UpdatedAt: closed, ClosedAt: closed}))
			}
			if own := censusOwnPull(t, f, "b"); tc.own == "" && own != nil || tc.own != "" && (own == nil || own.State != tc.own) {
				t.Fatalf("setup: B's own pull request at the commit is %+v; want state %q (\"\" for none)", own, tc.own)
			}
			if opens := taskPullOpensOf(t, f.pool, key); len(opens) != 0 {
				t.Fatalf("setup: before the commit the outbox holds the opens %+v; want none", opens)
			}

			if tc.child {
				stepChild(t, f.pool, "LEGION-209", phase.Merging, nil)
				seedPR(t, f.pool, record.PullRequest{Issue: "LEGION-209", Repo: pullB.Repo, Number: 43, Branch: "legion/LEGION-209", Base: branch,
					HeadSHA: "head-43", State: record.PullRequestOpen, Failing: []string{}})
				mustTake(t, "the merge of LEGION-209's pull request into B's branch", apply("merged-43", intake.PullRequestMerged{
					Repo: pullB.Repo, Number: 43, HeadSHA: "head-43", MergeSHA: "merge-43", Base: branch}))
			} else {
				head := "cleanup-b"
				if tc.conflict {
					head = "repaired-b"
				}
				mustTake(t, "GitHub's push of "+head+" onto B's branch", apply("push-b", intake.Push{Repo: pullB.Repo, Branch: branch,
					Before: b.JoinedHead, After: head, Pusher: "legion-implement[bot]", Sender: "legion-implement[bot]"}))
			}

			opens := taskPullOpensOf(t, f.pool, key)
			switch {
			case !tc.want && len(opens) != 0:
				t.Fatalf("the outbox holds the opens %+v after the commit on B's branch; want none: B has its own pull request", opens)
			case tc.want && (len(opens) != 1 || opens[0].Generation != f.issue.Generation || opens[0].Task != "b" || opens[0].Attempt != 0):
				t.Fatalf("the outbox holds the opens %+v after the commit on B's branch; want one, of B at generation %d and no join's attempt",
					opens, f.issue.Generation)
			}
		})
	}
}

// A task whose step implements opens its own pull request, so a push onto its branch with none of
// its pull requests recorded asks no open of Legion. The fault it catches is an ask of every task's
// open (its control: the ask without its read of record.StoredPlan.Implements).
func TestAPushOntoTheBranchOfATaskThatImplementsAsksNoOpen(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t, planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)})
	key, pullA := f.issue.Key, f.pulls["a"]
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return record.NewStore().DeletePullRequest(t.Context(), tx, pullA.Repo, pullA.Number)
	})
	if own := censusOwnPull(t, f, "a"); own != nil {
		t.Fatalf("setup: A holds its own pull request %+v; want none", own)
	}
	mustTake(t, "GitHub's push onto A's branch", applyFactsRaw(t, f.pool, f.engine)("push-a", intake.Push{Repo: pullA.Repo, Branch: pullA.Branch,
		Before: "head-a", After: "work-a", Pusher: "legion-implement[bot]", Sender: "legion-implement[bot]"}))
	if opens := taskPullOpensOf(t, f.pool, key); len(opens) != 0 {
		t.Fatalf("the outbox holds the opens %+v after a push onto A's branch; want none: A's implementer opens its pull request", opens)
	}
}

// taskPullOpensOf is each task_branch row of key whose payload asks the open of its task's pull
// request, oldest first, as the outbox decodes it.
func taskPullOpensOf(t *testing.T, pool *pgxpool.Pool, key string) []record.TaskBranch {
	t.Helper()
	var opens []record.TaskBranch
	for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindTaskBranch)) {
		var fields map[string]any
		if err := json.Unmarshal(row.payload, &fields); err != nil {
			t.Fatalf("read the task_branch row %d of %s: %v", row.id, key, err)
		}
		if fields["openPullRequest"] != true {
			continue
		}
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindTaskBranch, Issue: key, Payload: row.payload})
		if err != nil {
			t.Fatalf("decode the task_branch row %d of %s as the outbox does: %v", row.id, key, err)
		}
		opens = append(opens, payload.(record.TaskBranch))
	}
	return opens
}

// censusOwnPull is task's own pull request as the record ranks it (record.Store.PullRequestRowOfTask),
// nil for none.
func censusOwnPull(t *testing.T, f *attestationFixture, task string) *record.PullRequest {
	t.Helper()
	var own *record.PullRequest
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		stored, err := f.engine.store.Plan(t.Context(), tx, f.issue.Key, f.issue.Generation)
		if err != nil {
			return err
		}
		row, _ := stored.TaskOf(task)
		own, err = f.engine.store.PullRequestRowOfTask(t.Context(), tx, row.ID)
		return err
	})
	return own
}
