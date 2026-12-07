package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// seedChainOffTheIssuesBranch records CAPTURE-1 in implementing with a plan of tasks a and b, b
// needing a, so b alone merges (record.StoredPlan.Merging), each running at its implementer's step
// on its own slug's branch, legion/CAPTURE-1.a and legion/CAPTURE-1.b. Task x of the plan started
// first and took the issue's own branch legion/CAPTURE-1 (record.Store.AssignTaskBranch), and was
// then stopped and deleted, as a later version that removes it does, so no task holds the issue's
// branch (record.StoredPlan.TaskOfBranch). x's #86 on that branch is recorded open at head-x on
// main.
func seedChainOffTheIssuesBranch(t *testing.T, pool *store.Pool) {
	t.Helper()
	records := record.NewStore()
	v := record.PlanVersion{Issue: "CAPTURE-1", Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, id := range []string{"x", "a", "b"} {
		task := record.PlanTask{Issue: "CAPTURE-1", Generation: 1, Task: id, PlanVersion: 1, BlockText: "Task " + id + ".", State: record.TaskWaiting}
		if id == "b" {
			task.Needs = []string{"a"}
		}
		tasks = append(tasks, task)
		steps = append(steps, record.PlanStep{Issue: "CAPTURE-1", Generation: 1, Task: id, Position: 1, Role: "implementer", Type: "implementation"})
	}
	open := openOn(86, "legion/CAPTURE-1", "head-x")
	open.Base = "main"
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, record.Issue{Key: "CAPTURE-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "CAPTURE-1",
			Project: "CAPTURE", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, v, tasks, record.NameAgents(nil, steps, nil)); err != nil {
			return err
		}
		for _, give := range []struct{ task, branch string }{{"x", "legion/CAPTURE-1"}, {"a", "legion/CAPTURE-1.a"}, {"b", "legion/CAPTURE-1.b"}} {
			branch, err := records.AssignTaskBranch(ctx, tx, "CAPTURE-1", 1, give.task)
			if err != nil {
				return err
			}
			if branch != give.branch {
				return fmt.Errorf("task %s took %s, want %s", give.task, branch, give.branch)
			}
			if err := records.MoveTask(ctx, tx, "CAPTURE-1", 1, give.task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
				return err
			}
		}
		if err := records.StopTask(ctx, tx, "CAPTURE-1", 1, "x", "task x was removed by a later version"); err != nil {
			return err
		}
		if err := records.DeleteTasks(ctx, tx, "CAPTURE-1", 1, []string{"x"}); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, open)
	}); err != nil {
		t.Fatalf("seed CAPTURE-1, its tasks a and b off the issue's branch and x's #86 open there: %v", err)
	}
}

// Each read of an issue's records holds the pull request its caller asks for, on an issue of two
// tasks beside two pull requests of no task. CAPTURE-1's tasks a and b hold a's #86 on
// legion/CAPTURE-1 and b's #87 on legion/CAPTURE-1.b, and b's step is the one the implementer's
// latest row runs (seedTwoTasksOnMain); #88 stands open on legion/CAPTURE-1.spike and #89 on
// legion/CAPTURE-1.x, branches no task of the plan holds, so neither names a task.
//
//   - The per-issue read of task a holds a's #86 (issuePullRequest, issueRecord).
//   - The per-issue read that names no task holds none: of a plan of two tasks, neither of which
//     needs the other, no one task merges (issuePullRequestSelectedTask, judgedTaskSelectedByRecord).
//   - A read of one branch holds that branch's pull request (issueRecordOnBranch), the one a
//     merge-state read's target and a listed start read name: a's #86 on a's branch, #88 on
//     legion/CAPTURE-1.spike and #89 on legion/CAPTURE-1.x.
//   - A failed start read of task a hands a's #86 to the reads of its base under a's own target,
//     and nothing under b's; one of the pull request the start listed on legion/CAPTURE-1.spike
//     hands #88 under its own target, and nothing under b's (startReadFailed).
//   - With a's #86 open on GitHub and none recorded, as a lost opened leaves it, the read of task a
//     applies its opened and reads it back as a's (issuePullRequestFromRecord).
//   - On a plan of tasks a and b, b needing a, each on its own slug's branch since task x, which
//     took the issue's branch, was removed (seedChainOffTheIssuesBranch), no task holds the issue's
//     branch, where x's #86 is recorded open. In the start read's order: the start lists #86 by
//     that branch (issuesInWorkflow); a close of #86 is then recorded, older than the reopen
//     GitHub shows; and the read of the branch the start listed (issuePullRequestOnBranch, which
//     readIssuePullRequestOnBranch calls) applies the reopen, which the workflow records there since
//     b alone merges (workflow's pullRequestOpened), and reads #86 back open from the branch's row.
//
// The fault it catches is a read that holds the pull request of a task its caller did not ask for,
// or another pull request of no task than the one on the branch it was asked for. Its controls:
// issuePullRequest, the read back after the opened, or startReadFailed for a named task or for a
// listed branch reading issueRecordSelectedTask, under which the first and the second hold
// nothing and the third hands nothing under its own target; judgedTaskSelectedByRecord judging the
// plan's first task in place of the one that merges, under which the read that names no task holds
// a's #86; issueRecord judging the zero task in place of the named one, under which the reads of
// task a hold nothing; issueRecordOnBranch reading, for a branch no task holds, the issue's first
// pull request that names no task (PullRequestNamingNoTask), under which the read of
// legion/CAPTURE-1.x does not hold #89; and issuePullRequestFromRecord reading back, after the
// opened it applied, the record of the task its read judged (issueRecord of the task the branch
// holds, or issueRecordSelectedTask for a run with no plan rows) in place of the branch's row,
// under which the read of the issue's own branch on the chain, listed open and closed before its
// read, holds nothing, though the reopen recorded #86 open there.
func TestEachReadOfAnIssuesRecordHoldsThePullRequestItIsAskedFor(t *testing.T) {
	t.Parallel()
	a, _ := record.TaskOf("a")
	number := func(pr *record.PullRequest) int {
		if pr == nil {
			return 0
		}
		return pr.Number
	}

	t.Run("each read holds its own pull request among two tasks' and two of no task", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		seedTwoTasksOnMain(t, pool)
		for _, pr := range []record.PullRequest{openOn(88, "legion/CAPTURE-1.spike", "head-x"), openOn(89, "legion/CAPTURE-1.x", "head-y")} {
			pr.Base = "main"
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPullRequest(ctx, tx, pr)
			}); err != nil {
				t.Fatalf("seed #%d on a branch no task holds: %v", pr.Number, err)
			}
		}
		w := readRuntime(pool, "", quietLogger())
		ctx := context.Background()

		if pr, err := w.issuePullRequest(ctx, "CAPTURE-1", a); err != nil || number(pr) != 86 {
			t.Fatalf("the per-issue read of task a holds #%d, %v; want a's #86", number(pr), err)
		}
		if pr, err := w.issuePullRequestSelectedTask(ctx, "CAPTURE-1"); err != nil || pr != nil {
			t.Fatalf("the per-issue read that names no task holds #%d, %v; want none: no one task of the two merges", number(pr), err)
		}
		for _, want := range []struct {
			branch string
			number int
		}{{"legion/CAPTURE-1", 86}, {"legion/CAPTURE-1.spike", 88}, {"legion/CAPTURE-1.x", 89}} {
			recorded, err := issueRecordOnBranch(ctx, w.pool, w.records, "CAPTURE-1", want.branch)
			if got := number(recorded.pullRequest()); err != nil || got != want.number {
				t.Fatalf("the read of %s holds #%d, %v; want #%d", want.branch, got, err, want.number)
			}
		}

		for _, tc := range []struct {
			name string
			read taskRead
			want string
		}{
			{"task a", taskRead{issue: "CAPTURE-1", task: a}, "legion/CAPTURE-1"},
			{"the pull request listed on legion/CAPTURE-1.spike", taskRead{issue: "CAPTURE-1", branch: "legion/CAPTURE-1.spike"}, "legion/CAPTURE-1.spike"},
		} {
			w.startReadFailed(ctx, tc.read)
			w.mergeStateMu.Lock()
			_, handed := w.baseReadOf[mergeTarget{issue: "CAPTURE-1", branch: tc.want}]
			_, handedB := w.baseReadOf[mergeTarget{issue: "CAPTURE-1", branch: "legion/CAPTURE-1.b"}]
			w.mergeStateMu.Unlock()
			if !handed || handedB {
				t.Fatalf("the failed start read of %s handed its target on %s to its base's reads %t and b's %t, want its own alone", tc.name, tc.want, handed, handedB)
			}
		}
	})

	t.Run("the read of a task whose pull request GitHub shows open reads it back as that task's", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		seedTwoTasksOnMain(t, pool)
		if _, err := pool.Exec(context.Background(), "delete from pull_requests where issue = 'CAPTURE-1' and number = 86"); err != nil {
			t.Fatalf("leave a's #86 unrecorded, as a lost opened leaves it: %v", err)
		}
		var mu sync.Mutex
		var listed []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.EqualFold(r.URL.Path, "/repos/acme/widgets/pulls") || r.URL.Query().Get("state") != "open" {
				http.Error(w, "unexpected "+r.URL.Path, http.StatusNotFound)
				return
			}
			head := r.URL.Query().Get("head")
			mu.Lock()
			listed = append(listed, head)
			mu.Unlock()
			if head != "acme:legion/CAPTURE-1" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`[{"number":86,"state":"open","html_url":"https://github.com/acme/widgets/pull/86","body":"Dispatch: CAPTURE-1",` +
				`"base":{"ref":"main","repo":{"full_name":"acme/widgets"}},"head":{"ref":"legion/CAPTURE-1","sha":"head-a","repo":{"full_name":"acme/widgets"}},` +
				`"updated_at":"2026-11-23T01:00:00Z"}]`))
		}))
		t.Cleanup(server.Close)
		w := readRuntime(pool, server.URL, quietLogger())

		pr, err := w.issuePullRequest(context.Background(), "CAPTURE-1", a)
		mu.Lock()
		heads := append([]string(nil), listed...)
		mu.Unlock()
		if err != nil || number(pr) != 86 || pr.Task != "a" {
			t.Fatalf("the read of task a, with a's #86 open on GitHub and none recorded, holds %+v, %v after listing %v; want a's #86 as its opened recorded it", pr, err, heads)
		}
	})

	t.Run("the read of the issue's own branch that no task holds reads back the pull request GitHub reopened there", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		seedChainOffTheIssuesBranch(t, pool)
		reopenedAt := time.Date(2026, 11, 23, 1, 0, 0, 0, time.UTC)
		var listed atomic.Int32
		w := readRuntime(pool, pullRequestStandIn(t, "head-x", reopenedAt, &listed).URL, quietLogger())
		ctx := context.Background()

		reads, err := w.issuesInWorkflow(ctx)
		if want := []taskRead{{issue: "CAPTURE-1", branch: "legion/CAPTURE-1"}}; err != nil || !slices.Equal(reads, want) {
			t.Fatalf("the start lists %+v, %v; want the read of #86 on legion/CAPTURE-1 alone, by its branch", reads, err)
		}
		closed := pullOn(t, pool, "legion/CAPTURE-1")
		closed.State, closed.HeadUpdatedAt = record.PullRequestClosed, reopenedAt.Add(-time.Hour)
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutPullRequest(ctx, tx, closed)
		}); err != nil {
			t.Fatalf("record #86 closed after the start listed it: %v", err)
		}
		pr, err := w.issuePullRequestOnBranch(ctx, reads[0].issue, reads[0].branch)
		if recorded := pullOn(t, pool, "legion/CAPTURE-1"); recorded.Number != 86 || recorded.State != record.PullRequestOpen {
			t.Fatalf("the record holds #%d %s on legion/CAPTURE-1 after the read, want #86 open: the workflow records the reopen there while b alone merges", recorded.Number, recorded.State)
		}
		if err != nil || number(pr) != 86 || pr.State != record.PullRequestOpen || pr.Branch != "legion/CAPTURE-1" {
			t.Fatalf("the read of legion/CAPTURE-1, listed open and then closed in the record while GitHub shows #86 open again, holds %+v, %v after %d lists; want #86 read back open from the branch's row",
				pr, err, listed.Load())
		}
	})
}
