//go:build testhooks

package testserver

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func RunUsedOf(t *testing.T, w CommandWitness, id string) apitest.RunUsed {
	t.Helper()
	var raw []byte
	if err := w.Db.Pool.QueryRow(t.Context(), `select budget_used from going_runs where id = $1::uuid`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var used apitest.RunUsed
	if err := json.Unmarshal(raw, &used); err != nil {
		t.Fatalf("read the run's budget_used %s: %v", raw, err)
	}
	return used
}
