package treelock_test

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestTreeLockFallbacksKeepOrEscalateScope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code    string
		attempt int
		want    treelock.Kind
		reason  treelock.Fallback
		ok      bool
	}{
		{"LGT02", 1, treelock.KindTrees, "placement", true},
		{"LGT02", 2, treelock.KindExclusive, "placement", true},
		{"40P01", 1, treelock.KindTrees, "deadlock", true},
		{"40001", 2, treelock.KindExclusive, "aborted", true},
		{"LGT01", 1, treelock.KindExclusive, "fence", true},
		{"LGT03", 1, treelock.KindExclusive, "unrecorded", true},
		{"25P02", 1, treelock.KindExclusive, "aborted", true},
		{"LGT02", 3, 0, "", false},
		{"23505", 1, 0, "", false},
	} {
		scope, reason, ok := treelock.Next(treelock.ForTrees("A"), &pgconn.PgError{Code: tc.code}, tc.attempt)
		if ok != tc.ok || (ok && (scope.Kind != tc.want || reason != tc.reason)) {
			t.Errorf("%s attempt %d: scope %v, reason %q, retry %v; want %v, %q, %v", tc.code, tc.attempt, scope.Kind, reason, ok, tc.want, tc.reason, tc.ok)
		}
	}
	if scope, reason, ok := treelock.Next(treelock.ForTrees("A"), treelock.ErrNeedsExclusive, 1); !ok || scope.Kind != treelock.KindExclusive || reason != "needs exclusive" {
		t.Errorf("ErrNeedsExclusive: scope %v, reason %q, retry %v; want exclusive, \"needs exclusive\", true", scope.Kind, reason, ok)
	}
	if _, _, ok := treelock.Next(treelock.Exclusive(), &pgconn.PgError{Code: "LGT01"}, 1); ok {
		t.Error("an exclusive scope refused LGT01 was retried, want no retry")
	}
	start := treelock.IssueAndAdmission("TEST-1")
	for _, tc := range []struct {
		err     error
		attempt int
		want    treelock.Kind
	}{
		{&pgconn.PgError{Code: "LGT02"}, 1, treelock.KindTrees},
		{&pgconn.PgError{Code: "LGT02"}, 2, treelock.KindExclusive},
		{&pgconn.PgError{Code: "LGT01"}, 1, treelock.KindExclusive},
		{treelock.ErrNeedsExclusive, 1, treelock.KindExclusive},
		{fmt.Errorf("write issue TEST-1: %w", &treelock.IssueChangedError{Issue: "TEST-1"}), 1, treelock.KindExclusive},
	} {
		again, reason, ok := treelock.Next(start, tc.err, tc.attempt)
		if !ok || again.Kind != tc.want || !again.Admission {
			t.Errorf("a start refused with %v at attempt %d: scope %+v, reason %q, retry %v; want kind %v with the lock of admission kept", tc.err, tc.attempt, again, reason, ok, tc.want)
		}
	}
	changed := fmt.Errorf("write issue TEST-1: %w", &treelock.IssueChangedError{Issue: "TEST-1"})
	for _, first := range []treelock.Scope{treelock.ForTrees("A"), treelock.Exclusive()} {
		again, reason, ok := treelock.Next(first, changed, treelock.MaxAttempts)
		if !ok || again.Kind != treelock.KindExclusive || !again.Admission || reason != "issue changed" {
			t.Errorf("an old copy under %v: scope %+v, reason %q, retry %v; want both locks, \"issue changed\", true", first.Kind, again, reason, ok)
		}
		if _, _, ok := treelock.Next(again, changed, 1); ok {
			t.Errorf("an old copy under both locks after %v was retried, want no retry", first.Kind)
		}
	}
}
