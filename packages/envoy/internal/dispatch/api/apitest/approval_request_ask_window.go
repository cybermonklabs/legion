//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func AskPartBlockIDs(t *testing.T, database *store.Store, askID string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id from ask_blocks where ask_id = $1::uuid and position is not null order by position
	`, askID)
	if err != nil {
		t.Fatalf("read the parts of ask %s: %v", askID, err)
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var part string
		if err := rows.Scan(&part); err != nil {
			t.Fatalf("read the parts of ask %s: %v", askID, err)
		}
		parts = append(parts, part)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the parts of ask %s: %v", askID, err)
	}
	return parts
}
