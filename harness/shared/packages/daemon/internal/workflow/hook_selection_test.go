package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func firedAt(t *testing.T, pool *pgxpool.Pool, hook string) []int {
	t.Helper()
	counts := []int{}
	for _, prompt := range hookPrompts(t, pool) {
		if prompt.Hook == hook {
			counts = append(counts, prompt.Count)
		}
	}
	return counts
}

func nonNil(counts []int) []int {
	if counts == nil {
		return []int{}
	}
	return counts
}
