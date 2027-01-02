//go:build testhooks

package testserver

import (
	"context"
	"testing"
)

func (f *AnswersFixture) Count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	if err := f.Database.Pool.QueryRow(context.Background(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", query, err)
	}
	return count
}
