package store

import (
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
		ok      bool
	}{
		{"LGT02", 1, treelock.KindTrees, true},
		{"LGT02", 2, treelock.KindExclusive, true},
		{"40P01", 1, treelock.KindTrees, true},
		{"40001", 2, treelock.KindExclusive, true},
		{"LGT01", 1, treelock.KindExclusive, true},
		{"LGT03", 1, treelock.KindExclusive, true},
		{"25P02", 1, treelock.KindExclusive, true},
		{"LGT02", 3, 0, false},
		{"23505", 1, 0, false},
	} {
		scope, _, ok := treelock.Next(treelock.ForTrees("A"), &pgconn.PgError{Code: tc.code}, tc.attempt)
		if ok != tc.ok || (ok && scope.Kind != tc.want) {
			t.Errorf("%s attempt %d: scope %v, retry %v; want %v, %v", tc.code, tc.attempt, scope.Kind, ok, tc.want, tc.ok)
		}
	}
}
