//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type ResumeSend struct {
	Key, Target, Urgency string
}

func AttemptStates(t *testing.T, database *store.Store, table, column, id string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select attempt::text || ':' || state from `+table+` where `+column+` = $1 order by attempt
	`, id)
	if err != nil {
		t.Fatalf("read the attempts of %s %s: %v", table, id, err)
	}
	defer rows.Close()
	var states []string
	for rows.Next() {
		var state string
		if err := rows.Scan(&state); err != nil {
			t.Fatalf("read an attempt of %s %s: %v", table, id, err)
		}
		states = append(states, state)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the attempts of %s %s: %v", table, id, err)
	}
	return states
}
