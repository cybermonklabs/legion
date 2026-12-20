package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestBaseAncestryReadKeepsOnlyCurrentHeldHeads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		held  bool
		moved bool
	}{
		{name: "held", held: true},
		{name: "not held"},
		{name: "head moves during comparison", held: true, moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTaskBranchRig(t, plannedTask{id: "a"})
			head := r.github.Commit(t, r.branch(t, "a"), map[string]string{"a.txt": "work"}, "work")
			if tc.held {
				fixturegit.Isolated(t, t.TempDir()).Run(r.github.Dir(), "git", "update-ref", "refs/heads/main", head)
			}
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", head)
			}); err != nil {
				t.Fatal(err)
			}
			if tc.moved {
				r.serve(t, func(w http.ResponseWriter, req *http.Request) bool {
					if !strings.Contains(req.URL.Path, "/compare/") {
						return false
					}
					if err := store.Transact(req.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
						return r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", "new-head")
					}); err != nil {
						t.Errorf("move passed head during compare: %v", err)
						w.WriteHeader(http.StatusInternalServerError)
						return true
					}
					return false
				})
			}
			row, err := record.NewOutboxRow(taskBranchIssue.Key, record.BaseAncestryRead{Generation: 1}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			row.ID = 431
			if err := r.runner.run(t.Context(), row); err != nil {
				t.Fatalf("read base ancestry: %v", err)
			}
			got := r.task(t, "a")
			want := ""
			if tc.held && !tc.moved {
				want = head
			}
			if got.PassedHeadOnBase != want {
				t.Fatalf("base-held head = %q, want %q (passed head %q)", got.PassedHeadOnBase, want, got.PassedHead)
			}
			if tc.moved && got.PassedHead != "new-head" {
				t.Fatalf("passed head = %q, want moved head", got.PassedHead)
			}
		})
	}
}

func TestBaseAncestryReadReturnsGitHubFailureForRetry(t *testing.T) {
	t.Parallel()
	r := newTaskBranchRig(t, plannedTask{id: "a"})
	head := r.github.Commit(t, r.branch(t, "a"), map[string]string{"a.txt": "work"}, "work")
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", head)
	}); err != nil {
		t.Fatal(err)
	}
	r.serve(t, func(w http.ResponseWriter, req *http.Request) bool {
		if !strings.Contains(req.URL.Path, "/compare/") {
			return false
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"message":"unavailable"}`)
		return true
	})
	row, err := record.NewOutboxRow(taskBranchIssue.Key, record.BaseAncestryRead{Generation: 1}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.runner.run(t.Context(), row); err == nil {
		t.Fatal("failed GitHub comparison finished the row instead of retrying")
	}
	if got := r.task(t, "a").PassedHeadOnBase; got != "" {
		t.Fatalf("failed read recorded %q, want no head", got)
	}
}

// C needs A, so C's pull request goes to A's branch; D needs nothing, so its pull request goes to
// main, which holds D's passed head. A base that cannot hold C's head (A's branch deleted once a
// person merged A, or a compare that names a commit GitHub does not have) is C's "not held": the read
// goes on, D's fact is written and the row is done. A transient GitHub failure on C still writes
// D's fact, and fails the row so C is read again.
//
// The fault it catches is a read that stops at C's answer, so D, and every task after C, never
// reads as on main while the row retries for ever.
func TestBaseAncestryReadGoesOnPastATaskWhoseBaseCannotHoldIt(t *testing.T) {
	t.Parallel()
	const unknown = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	for _, tc := range []struct {
		name      string
		aBranch   bool
		cHead     string
		transient bool
	}{
		{name: "C's base branch is gone"},
		{name: "the compare names a commit GitHub does not have", aBranch: true, cHead: unknown},
		{name: "a transient GitHub failure on C fails the row", aBranch: true, transient: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "c", needs: []string{"a"}}, plannedTask{id: "d"})
			git := fixturegit.Isolated(t, t.TempDir())
			cHead := r.github.Commit(t, r.branch(t, "c"), map[string]string{"c.txt": "work"}, "c")
			if tc.aBranch {
				git.Run(r.github.Dir(), "git", "update-ref", "refs/heads/"+r.branch(t, "a"), "refs/heads/main")
			}
			if tc.cHead != "" {
				cHead = tc.cHead
			}
			dHead := r.github.Commit(t, r.branch(t, "d"), map[string]string{"d.txt": "work"}, "d")
			git.Run(r.github.Dir(), "git", "update-ref", "refs/heads/main", dHead)
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "c", cHead); err != nil {
					return err
				}
				return r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "d", dHead)
			}); err != nil {
				t.Fatal(err)
			}
			if tc.transient {
				r.serve(t, func(w http.ResponseWriter, req *http.Request) bool {
					if !strings.Contains(req.URL.Path, "/compare/"+cHead+"...") {
						return false
					}
					w.WriteHeader(http.StatusServiceUnavailable)
					fmt.Fprint(w, `{"message":"unavailable"}`)
					return true
				})
			}
			row, err := record.NewOutboxRow(taskBranchIssue.Key, record.BaseAncestryRead{Generation: 1}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			row.ID = 433
			err = r.runner.run(t.Context(), row)
			if tc.transient != (err != nil) {
				t.Fatalf("the read answered %v; want an error %t", err, tc.transient)
			}
			if c, d := r.task(t, "c"), r.task(t, "d"); c.PassedHeadOnBase != "" || d.PassedHeadOnBase != dHead {
				t.Fatalf("after the read C's base-held head = %q and D's = %q; want none for C and %q for D", c.PassedHeadOnBase, d.PassedHeadOnBase, dHead)
			}
		})
	}
}

// A rate limit another row met holds the base ancestry read, which spends the same REST budgets as
// a task branch row's comparisons; a row that spends no GitHub budget is not held.
func TestARateLimitDefersTheBaseAncestryRead(t *testing.T) {
	t.Parallel()
	now := time.Now()
	limits := map[githubrest.Budget]rateLimit{githubrest.BudgetCore: {row: 1, until: now.Add(time.Minute)}}
	for kind, want := range map[record.OutboxKind]bool{
		record.OutboxKindBaseAncestryRead: true,
		record.OutboxKindTaskBranch:       true,
		record.OutboxKindNotice:           false,
	} {
		if _, deferred := standingLimit(limits, kind, now); deferred != want {
			t.Errorf("a standing REST core limit defers %s: %t, want %t", kind, deferred, want)
		}
	}
}
