package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
	heads, _, err := listBackfillHeads(t.Context(), db.Pool, false, now)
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

// A parent's open pull request whose head is the fork's commit lists the fork's record at that commit
// for the backfill, beside the parent's own (INFRA-3663 PR B, the SQL readers' backfill row): the
// parent's row names the fork by head_repo (this build) or by read_via (a row the release before
// wrote), and the count of open heads still held counts the fork's record too. Control: a row of
// the repository's own head (head_repo its own key) lists that one record alone. Mutant: the selects
// by the row key alone (the fork's records are left out; fails).
func TestTheCIBackfillTakesTheForkAtAParentsHead(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	const parent = "acme-upstream/widgets"
	byHeadRepo, byReadVia, own := backfillSHA(71), backfillSHA(72), backfillSHA(73)
	for _, row := range []struct {
		repo                   string
		number                 int
		sha, headRepo, readVia string
	}{
		{parent, 71, byHeadRepo, backfillRepo, ""},
		{parent, 72, byReadVia, "", backfillRepo},
		{"acme/own", 73, own, "acme/own", ""},
	} {
		if _, err := db.Pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, state, head_repo, read_via)
			values ($1, $2, $3, 'open', nullif($4, ''), nullif($5, ''))`, row.repo, row.number, row.sha, row.headRepo, row.readVia); err != nil {
			t.Fatal(err)
		}
	}
	heads, listed, err := listBackfillHeads(t.Context(), db.Pool, false, now)
	if err != nil {
		t.Fatal(err)
	}
	got := map[backfillHead]bool{}
	for _, h := range heads {
		got[backfillHead{repo: strings.ToLower(h.repo), sha: h.sha}] = true
	}
	want := []backfillHead{
		{backfillRepo, byHeadRepo}, {parent, byHeadRepo}, {backfillRepo, byReadVia}, {parent, byReadVia}, {"acme/own", own},
	}
	for _, h := range want {
		if !got[h] {
			t.Errorf("the full run listed %v; want %s at %s among them", heads, h.repo, h.sha)
		}
	}
	if len(heads) != len(want) || listed != len(want) {
		t.Errorf("the full run listed %d heads of %d seen (%v); want %d of %d: the own row's record once", len(heads), listed, heads, len(want), len(want))
	}
	// stillHeld counts, among these records, those a lane activation holds; the records it reads are
	// the ones it can count.
	rows, err := db.Pool.Query(t.Context(), stillHeldHeads)
	if err != nil {
		t.Fatal(err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (backfillHead, error) {
		var h backfillHead
		return h, row.Scan(&h.repo, &h.sha)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sameHeads(read, want) {
		t.Errorf("stillHeld reads the records %v; want %v, the forks' records at the parent's heads included", read, want)
	}
}

// sameHeads is whether got holds each of want once and nothing else.
func sameHeads(got, want []backfillHead) bool {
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
