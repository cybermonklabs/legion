package main

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The full run lists the merged heads the repair owes: a pull request merged in the last 30 days by
// coalesce(merged_at, event_at), as ci_repair_needs takes it. A merged row with no merged_at,
// merged 2 days ago by its event, is listed; one whose event is 31 days old is not. Mutant: merged
// heads selected by merged_at alone (the first is left out; fails).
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

func TestTheFullBackfillListsOnlyStoredRepositoryKeys(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	const parent = "acme-upstream/widgets"
	byHeadRepo, byReadVia, own := backfillSHA(71), backfillSHA(72), backfillSHA(73)
	former, merged := backfillSHA(74), backfillSHA(75)
	for _, row := range []struct {
		repo                   string
		number                 int
		state                  string
		sha, headRepo, readVia string
	}{
		{parent, 71, "open", byHeadRepo, backfillRepo, ""},
		{parent, 72, "open", byReadVia, "", backfillRepo},
		{"acme/own", 73, "open", own, "acme/own", ""},
		{parent, 75, "merged", merged, backfillRepo, ""},
	} {
		if _, err := db.Pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, state, head_sha, head_repo, read_via, event_at)
			values ($1, $2, $3, $4, nullif($5, ''), nullif($6, ''), $7)`, row.repo, row.number, row.state, row.sha, row.headRepo, row.readVia, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Pool.Exec(t.Context(), `insert into pull_request_former_heads (repo, number, head_sha)
		values ($1, 71, $2)`, parent, former); err != nil {
		t.Fatal(err)
	}
	owed, listed, err := listBackfillHeads(t.Context(), db.Pool, backfillEveryHead, now)
	if err != nil {
		t.Fatal(err)
	}
	want := []listedHead{
		{parent, byHeadRepo, true}, {parent, byReadVia, true}, {"acme/own", own, true}, {parent, former, false}, {parent, merged, false},
	}
	// No backfill covered these heads, so the full run owes each head it lists.
	if got := headPairs(listed); !sameHeads(got, want) {
		t.Errorf("the full run listed the repository and head pairs %v, want %v", got, want)
	}
	if got := headPairs(owed); !sameHeads(got, want) {
		t.Errorf("the full run owed the repository and head pairs %v, want %v", got, want)
	}
}

// listedHead is the part of a listed backfillHead that names it: its repository key, its commit, and
// whether an open pull request holds it.
type listedHead struct {
	repo, sha string
	open      bool
}

func headPairs(heads []backfillHead) []listedHead {
	pairs := make([]listedHead, 0, len(heads))
	for _, h := range heads {
		pairs = append(pairs, listedHead{h.repo, h.sha, h.open})
	}
	return pairs
}

func sameHeads(got, want []listedHead) bool {
	if len(got) != len(want) {
		return false
	}
	for _, h := range want {
		if !slices.Contains(got, h) {
			return false
		}
	}
	return true
}
