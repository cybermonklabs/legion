package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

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
//
// The fault it catches is a read that holds the pull request of a task its caller did not ask for,
// or another pull request of no task than the one on the branch it was asked for. Its controls:
// issuePullRequest, the read back after the opened, or startReadFailed for a named task or for a
// listed branch reading issueRecordSelectedTask, under which the first and the second hold
// nothing and the third hands nothing under its own target; judgedTaskSelectedByRecord judging the
// plan's first task in place of the one that merges, under which the read that names no task holds
// a's #86; issueRecord judging the zero task in place of the named one, under which the reads of
// task a hold nothing; and issueRecordOnBranch reading, for a branch no task holds, the issue's
// first pull request that names no task (PullRequestNamingNoTask), under which the read of
// legion/CAPTURE-1.x does not hold #89.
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
}
