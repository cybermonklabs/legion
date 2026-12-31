//go:build testhooks

package apitest

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const PastResultsChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" +
	":::check{#k2 when=\"default_branch\"}\n" +
	"The default branch answers at the merged commit.\n" +
	":::\n"

type CheckReadAtTheCut struct {
	Place   string
	Members map[string]any
	Results []map[string]any
}

func PendingSettlementIDs(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select artifact_id::text from doc_settlements_pending order by artifact_id`)
	if err != nil {
		t.Fatalf("read pending document settlements: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect pending document settlements: %v", err)
	}
	return ids
}
