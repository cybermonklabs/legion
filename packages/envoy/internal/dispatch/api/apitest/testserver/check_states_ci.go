//go:build testhooks

package testserver

import (
	"context"
	"testing"
)

func (r *CheckStatesRig) CountRows(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var count int
	if err := r.Database.Pool.QueryRow(context.Background(), sql, args...).Scan(&count); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return count
}
