package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A change that another issue's pull request merges into a task's join branch after the
// task_branch row folded that join into the task's branch stays on the join. The row makes the join
// and folds it in one run (joinBranchAt), and the row is queued only where a step of the task waits
// for its join (workflow's waitForJoin): neither the push onto the join nor the merge of the pull
// request queues another, so the task's branch, the task's own work built on it, and the branch of
// task e, the task that merges, which starts from it, lack the change. The control is a start again
// of the task, which joins again: the row folds the join once more (ghbranch.CreateAt leaves the
// join as it stands) and carries the change.
//
// The fault it catches is a reading of a merge into a join branch as one that the task's branch
// carries to the default branch, which opens a production check on a merge without the change.
func TestAMergeIntoAJoinBranchAfterItsFoldStaysOnTheJoin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newTaskBranchRig(t, joinBranchPlan...)
	rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	rig.begin(t, "d")
	rig.run(t, "d")
	branch := rig.branch(t, "d")
	folded := rig.github.Head(t, joinBranchOfD)
	if head := rig.github.Head(t, branch); folded == "" || head != folded {
		t.Fatalf("premise: task d's branch %s stands at %q after its join, want the join's head %q", branch, head, folded)
	}
	if n := joinRowsOf(t, rig, "d"); n != 0 {
		t.Fatalf("premise: after d's join the outbox holds %d task_branch rows of task d, want none", n)
	}

	// LEGION-300's pull request #70, based on d's join branch, merges there: its merge commit lands
	// on the join, and GitHub sends the push onto the join and the merge.
	other := record.Issue{Key: "LEGION-300", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-300", Title: "other", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B"}
	putOutboxIssue(t, rig.pool, rig.records, other)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: other.Key, Repo: "acme/widgets", Number: 70,
			Branch: "legion/LEGION-300", Base: joinBranchOfD, HeadSHA: "head-70", Failing: []string{}, State: record.PullRequestOpen})
	}); err != nil {
		t.Fatalf("record %s's pull request #70: %v", other.Key, err)
	}
	stacked := rig.github.Commit(t, joinBranchOfD, map[string]string{"other.txt": "other\n"}, "LEGION-300: merge #70")
	apply := func(id string, fact intake.Fact) {
		t.Helper()
		result, err := intake.ApplyFact(ctx, rig.pool, "github", id, fact, rig.runner.handlers...)
		if err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		if result.Refusal != nil || result.Duplicate || result.Unspent {
			t.Fatalf("apply %s = %+v (refusal %+v), want it taken", id, result, result.Refusal)
		}
	}
	apply("pushed-join", intake.Push{Repo: "acme/widgets", Branch: joinBranchOfD, Before: folded, After: stacked, Pusher: "a-person"})
	apply("merged-70", intake.PullRequestMerged{Repo: "acme/widgets", Number: 70, HeadSHA: "head-70", MergeSHA: stacked,
		Base: joinBranchOfD, MergedAt: time.Now().UTC()})
	logStackedMergeOf(t, rig, other.Key, 70)
	var merged *record.PullRequest
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		merged, err = rig.records.PullRequestByNumber(ctx, tx, "acme/widgets", 70)
		return err
	}); err != nil {
		t.Fatalf("read #70 after its merge: %v", err)
	}
	if merged == nil || merged.State != record.PullRequestMerged || merged.Base != joinBranchOfD || merged.MergeSHA != stacked ||
		!merged.MergedIntoIssueBase {
		t.Fatalf("premise: #70 after its merge = %+v, want it merged into %s at %s, recorded as a merge into another issue's branch",
			merged, joinBranchOfD, stacked)
	}

	if n := joinRowsOf(t, rig, "d"); n != 0 {
		t.Errorf("after #70 merged into %s the outbox holds %d task_branch rows of task d, want none: nothing joins task d again", joinBranchOfD, n)
	}
	if head := rig.github.Head(t, branch); holdsCommit(t, rig, head, stacked) {
		t.Errorf("task d's branch %s at %s holds #70's merge commit %s, want it on the join alone", branch, head, stacked)
	}
	own := rig.github.Commit(t, branch, map[string]string{"d.txt": "d\n"}, "d")
	if holdsCommit(t, rig, own, stacked) {
		t.Errorf("task d's own work %s holds #70's merge commit %s, want it on the join alone", own, stacked)
	}
	rig.begin(t, "e")
	rig.run(t, "e")
	merging := rig.branch(t, "e")
	if head := rig.github.Head(t, merging); !holdsCommit(t, rig, head, own) || holdsCommit(t, rig, head, stacked) {
		t.Errorf("task e's branch %s at %s, want it to hold task d's work %s and not #70's merge commit %s", merging, head, own, stacked)
	}

	// The control: return d to its first step after e was allowed to start, and fold again.
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.MoveTask(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, 1, "d"), record.TaskPlace{}, record.TaskWaiting)
	}); err != nil {
		t.Fatalf("return task d to waiting: %v", err)
	}
	rig.start(t, "d")
	rig.run(t, "d")
	if head := rig.github.Head(t, branch); !holdsCommit(t, rig, head, stacked) {
		t.Errorf("after a start again of task d its branch %s at %s lacks #70's merge commit %s, want the join folded once more", branch, head, stacked)
	}
}

// joinRowsOf is the number of task_branch rows the outbox holds for task of the rig's issue.
func joinRowsOf(t *testing.T, rig *taskBranchRig, task string) int {
	t.Helper()
	var n int
	if err := rig.pool.QueryRow(context.Background(), `select count(*) from outbox where kind = $1 and issue = $2 and payload->>'task' = $3`,
		string(record.OutboxKindTaskBranch), taskBranchIssue.Key, task).Scan(&n); err != nil {
		t.Fatalf("count the task_branch rows of task %s: %v", task, err)
	}
	return n
}

// holdsCommit says whether commit is head or one of its ancestors in the fake's repository.
func holdsCommit(t *testing.T, rig *taskBranchRig, head, commit string) bool {
	t.Helper()
	listed := fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "rev-list", head)
	return strings.Contains(listed, commit)
}

// logStackedMergeOf logs what the record holds of issue's pull request number after its merge: the
// stored decision, the issue's phase, its stacked check wait and the kinds and reasons of its
// notices, so a run at each commit says what that commit's engine made of the merge.
func logStackedMergeOf(t *testing.T, rig *taskBranchRig, issue string, number int) {
	t.Helper()
	ctx := context.Background()
	var pr *record.PullRequest
	var stored *record.Issue
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if pr, err = rig.records.PullRequestByNumber(ctx, tx, "acme/widgets", number); err != nil {
			return err
		}
		stored, err = rig.records.Issue(ctx, tx, issue)
		return err
	}); err != nil {
		t.Fatalf("read %s's #%d: %v", issue, number, err)
	}
	if pr != nil {
		t.Logf("%s's #%d: state %s, base %s, MergedIntoIssueBase %t, MergedAsOwn %t", issue, number, pr.State, pr.Base, pr.MergedIntoIssueBase, pr.MergedAsOwn)
	}
	if stored != nil {
		t.Logf("%s: phase %s, merge snapshot %+v", issue, stored.Phase, stored.Merge)
	}
	var wait string
	if err := rig.pool.QueryRow(ctx, `select coalesce(string_agg(stacked_check_base, ','), '') from pull_requests where issue = $1 and stacked_check_base <> ''`,
		issue).Scan(&wait); err != nil {
		t.Fatalf("read %s's stacked check waits: %v", issue, err)
	}
	t.Logf("%s: stacked check waits %q", issue, wait)
	rows, err := rig.pool.Query(ctx, `select coalesce(payload->>'kind', ''), coalesce(payload->>'reason', '') from outbox where kind = 'notice' and issue = $1 order by id`, issue)
	if err != nil {
		t.Fatalf("read %s's notices: %v", issue, err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, reason string
		if err := rows.Scan(&kind, &reason); err != nil {
			t.Fatalf("read %s's notices: %v", issue, err)
		}
		t.Logf("%s: notice %s: %s", issue, kind, reason)
	}
}
