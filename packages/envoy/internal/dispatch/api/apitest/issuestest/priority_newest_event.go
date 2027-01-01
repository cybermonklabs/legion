//go:build testhooks

package issuestest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func PriorityCorpusSeed(t *testing.T, database *store.Store, priorities []string) (keys, ids []string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`with recursive `+PriorityMemberTerms+` select key, priority from members_seed order by key, priority`, priorities)
	if err != nil {
		t.Fatalf("read the relations of the corpus's priorities: %v", err)
	}
	defer rows.Close()
	keys, ids = []string{}, []string{}
	for rows.Next() {
		var key, id string
		if err := rows.Scan(&key, &id); err != nil {
			t.Fatalf("read a relation of the corpus's priorities: %v", err)
		}
		keys, ids = append(keys, key), append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the relations of the corpus's priorities: %v", err)
	}
	return keys, ids
}
