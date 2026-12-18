package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// goalJournalWeek is a recorded week, name in testdata/goal, changed by edit and written to a new
// file, whose path it returns.
func goalJournalWeek(t *testing.T, name string, edit func(*goalRecord)) string {
	t.Helper()
	r := readFixture[goalRecord](t, "goal", name)
	edit(&r)
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name+".json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// goalJournalRowOf is the index of pull request number's journal row in r.
func goalJournalRowOf(t *testing.T, r *goalRecord, number int) int {
	t.Helper()
	for i, row := range r.Journal {
		if row.Number == number {
			return i
		}
	}
	t.Fatalf("no journal row of #%d", number)
	return -1
}

// On the no-queue route each landed commit on main is linked to the bot's merge by the merge
// journal: the one row whose commit is that commit, confirmed and not revoked, at the pull
// request's merged head, then that row's staging and its exact-tree evidence run. A landed commit
// that no row holds, or that two rows hold, is UNKNOWN naming it, as a commit with no final tree
// check or two was; so is a row revoked (merge-bot went back to failure on its head, so the merge
// was not the bot's), a row at another head than the merged one, and a row whose staging the record
// does not hold. A row whose merge call GitHub refused and whose merge the bot then found done at
// the tested head counts as the bot's ("A merge found done"). A passing week reads through the
// journal, and the evidence rule fails a merged commit that adds a failed test, found through the
// journal link.
func TestGoalLinksEachLandedCommitThroughTheJournal(t *testing.T) {
	t.Parallel()
	const staging = "019b0234-1234-7000-8000-000000000001"
	for _, tc := range []struct {
		name, fixture string
		edit          func(t *testing.T, r *goalRecord)
		want          fixtureCase
	}{
		{"a passing week reads through the journal", "week", func(*testing.T, *goalRecord) {}, fixtureCase{"week", 0, ""}},
		{"a landed commit with no journal row", "week", func(t *testing.T, r *goalRecord) {
			i := goalJournalRowOf(t, r, 2)
			r.Journal = append(r.Journal[:i], r.Journal[i+1:]...)
		}, fixtureCase{"no row", 3, "#2 merged into main at 2026-12-09T07:00:00Z as commit landed-2, which no journal row of the merge bot holds"}},
		{"a landed commit two journal rows hold", "week", func(t *testing.T, r *goalRecord) {
			row := r.Journal[goalJournalRowOf(t, r, 2)]
			row.Staging = "019b0234-1234-7000-8000-000000000009"
			r.Journal = append(r.Journal, row)
		}, fixtureCase{"two rows", 3, "#2's commit landed-2 maps to 2 journal rows of the merge bot"}},
		{"a revoked row", "week", func(t *testing.T, r *goalRecord) {
			revoked := time.Date(2026, 12, 9, 7, 5, 0, 0, time.UTC)
			r.Journal[goalJournalRowOf(t, r, 2)].RevokedAt = &revoked
		}, fixtureCase{"revoked", 3, "#2's commit landed-2 has journal rows, none of them a merge of the bot's: revoked at 2026-12-09T07:05:00Z"}},
		{"an unconfirmed row", "week", func(t *testing.T, r *goalRecord) {
			r.Journal[goalJournalRowOf(t, r, 2)].ConfirmedAt = nil
		}, fixtureCase{"unconfirmed", 3, "#2's commit landed-2 has journal rows, none of them a merge of the bot's: not confirmed"}},
		{"a refused merge the bot then found done", "week", func(t *testing.T, r *goalRecord) {
			r.Journal[goalJournalRowOf(t, r, 2)].Failure = "Base branch was modified. Review and try the merge again."
		}, fixtureCase{"found done", 0, ""}},
		{"a row at another head", "week", func(t *testing.T, r *goalRecord) {
			r.Journal[goalJournalRowOf(t, r, 2)].Head = "dddddddddddddddddddddddddddddddddddddddd"
		}, fixtureCase{"another head", 3, "#2's commit landed-2: its journal row names #2 at head dddddddddddd, not the merged head bbbbbbbbbbbb"}},
		{"a row whose staging the record does not hold", "week", func(t *testing.T, r *goalRecord) {
			r.Journal[goalJournalRowOf(t, r, 2)].Staging = "019b0234-1234-7000-8000-000000000009"
		}, fixtureCase{"no staging", 3, "019b0234-1234-7000-8000-000000000009"}},
		{"the evidence rule fails through the journal link", "new-failed-test", func(*testing.T, *goalRecord) {},
			fixtureCase{"failed test", 1, "landed commit landed-c, the last merge of staging " + staging + " (#1, #2, #3), added failed target //tests:new"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkGoalFile(t, goalJournalWeek(t, tc.fixture, func(r *goalRecord) { tc.edit(t, r) }), tc.want)
		})
	}
}

// The report names each landing it read through the journal: the staging, its merged pull
// requests and the last of their commits, whose evidence it judged.
func TestGoalReportsEachLandingThroughTheJournal(t *testing.T) {
	t.Parallel()
	r := readFixture[goalRecord](t, "goal", "week")
	report := goalReport(&r)
	want := "landed through the merge journal: staging 019b0234-1234-7000-8000-000000000001 merged #1, #2, #3, its last commit landed-c"
	if !strings.Contains(report, want) {
		t.Errorf("the report omits %q:\n%s", want, report)
	}
}
