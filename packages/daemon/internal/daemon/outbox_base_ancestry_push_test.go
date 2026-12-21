package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// pushOf is the push of branch from before to after, forced or not, as intake decodes the
// listener's push envelope (TestDecodeAPushSaysWhetherGitHubForcedIt): the Push of an issue's or a
// task's branch, else the BasePush of a base. It is built from its JSON, so the test compiles at a
// release whose push facts carry no flag, where the flag is dropped and the push reads as not forced.
func pushOf(t *testing.T, branch, before, after string, forced bool) intake.Fact {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{"Repo": taskBranchIssue.Repo, "Branch": branch, "Before": before, "After": after, "Forced": forced})
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(branch, "legion/") {
		var push intake.Push
		if err := json.Unmarshal(encoded, &push); err != nil {
			t.Fatal(err)
		}
		return push
	}
	var push intake.BasePush
	if err := json.Unmarshal(encoded, &push); err != nil {
		t.Fatal(err)
	}
	return push
}

// baseReads is the count of base ancestry reads the outbox holds of taskBranchIssue.
func (rig *taskBranchRig) baseReads(t *testing.T) int {
	t.Helper()
	var n int
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2`,
			taskBranchIssue.Key, string(record.OutboxKindBaseAncestryRead)).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// Main holds A's passed head, and the read records it. GitHub then rewrites main by a forced push
// that drops the head. A forced push is no fast-forward, so the answer of the commit the read found
// stands no longer: it is cleared as the push is applied, before any read answers, so A's work is
// not on main, and the read the push queues decides again. A forced push of a need's branch, which
// intake decodes as the Push of that task's branch, takes back the answer of the task based on it the
// same way. The control is the same rewrite of main pushed with no flag, as a listener that does not
// send it delivers it: the answer stands until the read finds the head gone
// (TestARewriteOfTheBaseTakesThePassedHeadOffMainAndAFastForwardKeepsIt).
//
// The fault it catches is a forced push read as one that may be a fast-forward, which leaves work
// the rewrite took off main as on main until the read answers.
func TestAForcedPushOfTheBaseTakesThePassedHeadOffMainAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		need, control bool
	}{
		{name: "a forced push of main"},
		{name: "a forced push of a need's branch", need: true},
		{name: "control: the same push of main with no flag", control: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "c", needs: []string{"a"}}, plannedTask{id: "d"})
			git := fixturegit.Isolated(t, t.TempDir())
			// The rewritten branch is a commit of main as it stood before any task's work: it lacks the head.
			rewritten := r.github.Commit(t, "rewrite", map[string]string{"other.txt": "other"}, "other")
			task, base := "d", "main"
			if tc.need {
				task, base = "c", r.branch(t, "a")
			}
			head := r.github.Commit(t, r.branch(t, task), map[string]string{task + ".txt": "work"}, task)
			git.Run(r.github.Dir(), "git", "update-ref", "refs/heads/"+base, head)
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, task, head)
			}); err != nil {
				t.Fatal(err)
			}
			r.readBases(t, 501)
			if got := r.task(t, task).PassedHeadOnBase; got != head {
				t.Fatalf("before the push %s's base-held head = %q, want %q on %s", task, got, head, base)
			}
			git.Run(r.github.Dir(), "git", "update-ref", "refs/heads/"+base, rewritten)
			if err := r.applyGitHub(t.Context(), "push-"+base, pushOf(t, base, head, rewritten, !tc.control)); err != nil {
				t.Fatal(err)
			}
			want := ""
			if tc.control {
				want = head
			}
			if got := r.task(t, task).PassedHeadOnBase; got != want {
				t.Fatalf("after the push of %s to %s, before any read, %s's base-held head = %q, want %q", base, rewritten, task, got, want)
			}
			if n := r.baseReads(t); n != 1 {
				t.Fatalf("the push of %s queued %d reads of the bases, want one", base, n)
			}
			r.readBases(t, 502)
			if got := r.task(t, task).PassedHeadOnBase; got != "" {
				t.Fatalf("after the read of the rewritten %s %s's base-held head = %q, want none", base, task, got)
			}
		})
	}
}

// setStatus writes taskBranchIssue's own status through the workflow's one writer of an issue
// (workflow.Engine.WriteIssue), as it writes a status Dispatch sends: backlog takes the issue out of
// the workflow, in_progress brings it back. It runs on the fake's goroutine too, so it answers its
// failure rather than failing the test.
func (rig *taskBranchRig) setStatus(ctx context.Context, status string) error {
	engine, ok := rig.runner.handlers[0].(*workflow.Engine)
	if !ok {
		return fmt.Errorf("the rig's first handler is %T, not the workflow engine", rig.runner.handlers[0])
	}
	return store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := rig.records.Issue(ctx, tx, taskBranchIssue.Key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("the record holds no issue %s", taskBranchIssue.Key)
		}
		issue.Status = status
		return engine.WriteIssue(ctx, tx, *issue)
	})
}

// A's passed head stands on main, A's issue is out of the workflow (a person moved it to the
// backlog), and a read of A's base begins: it reads the commit main stood at, which holds the head.
// While the read is out, GitHub rewrites main, whose push takes back nothing of an issue out of the
// workflow, and the issue comes back into the workflow. The read's answer is of a commit main no
// longer stands at, so it records nothing: the issue's return moved its tasks' epochs on and queued a
// read of its bases, which finds the rewritten main lacks the head.
//
// The fault it catches is an issue back in the workflow that keeps an answer read, or still being
// read, while it was out, and reads its bases again only at their next push.
func TestAnIssueBackInTheWorkflowReadsItsBasesAgain(t *testing.T) {
	t.Parallel()
	r := newTaskBranchRig(t, plannedTask{id: "a"})
	rewritten := r.github.Commit(t, "rewrite", map[string]string{"other.txt": "other"}, "other")
	head := r.github.Commit(t, r.branch(t, "a"), map[string]string{"a.txt": "work"}, "a")
	// GitHub already holds the rewrite; the read's first request answers the commit main stood at
	// when the read began, and the push and the issue's return are applied before that answer
	// reaches the read.
	fixturegit.Isolated(t, t.TempDir()).Run(r.github.Dir(), "git", "update-ref", "refs/heads/main", rewritten)
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", head)
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.setStatus(t.Context(), "backlog"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2`, taskBranchIssue.Key,
		string(record.OutboxKindBaseAncestryRead)); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	r.serve(t, func(w http.ResponseWriter, req *http.Request) bool {
		if !strings.HasSuffix(req.URL.Path, "/git/ref/heads/main") {
			return false
		}
		answered := false
		once.Do(func() {
			answered = true
			if err := r.applyGitHub(req.Context(), "push-main-rewrite", pushOf(t, "main", head, rewritten, false)); err != nil {
				t.Errorf("apply the push of the rewrite: %v", err)
			}
			if err := r.setStatus(req.Context(), "in_progress"); err != nil {
				t.Errorf("bring the issue back into the workflow: %v", err)
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q,"type":"commit"}}`, head)
		})
		return answered
	})
	r.readBases(t, 511)
	if got := r.task(t, "a").PassedHeadOnBase; got != "" {
		t.Fatalf("after the late answer of the read begun while the issue was out A's base-held head = %q, want none", got)
	}
	if n := r.baseReads(t); n != 1 {
		t.Fatalf("the issue's return to the workflow queued %d reads of its bases, want one", n)
	}
	r.readBases(t, 512)
	if got := r.task(t, "a").PassedHeadOnBase; got != "" {
		t.Fatalf("after the read of the rewritten main A's base-held head = %q, want none", got)
	}
}
