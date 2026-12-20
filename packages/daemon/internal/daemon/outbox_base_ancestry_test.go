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
