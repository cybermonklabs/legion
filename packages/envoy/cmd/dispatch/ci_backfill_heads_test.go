package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheFullRunListsAMergedHeadByItsEventWhereItHasNoMergedAt(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	recent, old := backfillSHA(61), backfillSHA(62)
	for _, row := range []struct {
		number int
		sha    string
		at     time.Time
	}{{61, recent, now.Add(-48 * time.Hour)}, {62, old, now.Add(-31 * 24 * time.Hour)}} {
		if _, err := db.Pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, state, event_at)
			values ($1, $2, $3, 'merged', $4)`, backfillRepo, row.number, row.sha, row.at); err != nil {
			t.Fatal(err)
		}
	}
	heads, _, err := listBackfillHeads(t.Context(), db.Pool, backfillEveryHead, now)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, h := range heads {
		listed[h.sha] = true
	}
	if !listed[recent] || listed[old] {
		t.Fatalf("the full run listed %v; want the head merged 2 days ago by its event and not the one 31 days ago", heads)
	}
}
