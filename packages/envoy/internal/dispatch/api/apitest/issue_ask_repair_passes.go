//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const RepairRoomsNeverIdleOut = time.Duration(1<<63 - 1)

func EventCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from events where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the events of %s: %v", issue, err)
	}
	return count
}

func LatestIssueSeq(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var seq int
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(seq), 0) from events where issue_key = $1`, issue).Scan(&seq); err != nil {
		t.Fatalf("read the newest event of %s: %v", issue, err)
	}
	return seq
}

func AwaitOwedSettlement(t *testing.T, database *store.Store, document string) {
	t.Helper()
	testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("document %s to owe a settlement", document), func() (bool, bool) {
		var owed bool
		if err := database.Pool.QueryRow(context.Background(), `
			select exists (select 1 from doc_settlements_pending where artifact_id = $1)
		`, document).Scan(&owed); err != nil {
			t.Fatalf("read the pending settlement: %v", err)
		}
		return owed, owed
	})
}

func StoredUpdateCount(t *testing.T, database *store.Store, document string) int {
	t.Helper()
	var updates int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from doc_updates where artifact_id = $1`, document).Scan(&updates); err != nil {
		t.Fatalf("count the stored updates of document %s: %v", document, err)
	}
	return updates
}

func AwaitStoredUpdates(t *testing.T, database *store.Store, document string, want int) {
	t.Helper()
	testwait.UntilPolling(t, 10*time.Millisecond, fmt.Sprintf("document %s to hold %d stored updates, an append landing (the count it holds)", document, want), func() (int, bool) {
		stored := StoredUpdateCount(t, database, document)
		return stored, stored >= want
	})
}
