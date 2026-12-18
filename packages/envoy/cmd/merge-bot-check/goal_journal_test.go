package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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

// goalJournalRowOf is the index of the journal row whose layers hold pull request number.
func goalJournalRowOf(t *testing.T, r *goalRecord, number int) int {
	t.Helper()
	for i, row := range r.Journal {
		for _, layer := range row.Layers {
			if layer.Number == number {
				return i
			}
		}
	}
	t.Fatalf("no journal row of #%d", number)
	return -1
}

// On the no-queue route each merge on main binds to a receipt of the bot's journal: a confirmed row
// whose action is a merge or a found-done merge, whose layer's commit is the squash commit, at the
// pull request's number and merged head; then that receipt's staging and its exact-tree evidence
// run. A merge the bot made that no receipt holds, or that two receipts hold, is UNKNOWN naming it,
// as a commit with no final tree check or two was; so is a receipt at another head, one whose
// staging the record does not hold, and a row that is no receipt, one not confirmed or of another
// action. A found-done receipt is the bot's own merge, whatever merged_by reads. A passing week
// reads through the journal, and the evidence rule fails a merged commit that adds a failed test,
// found through the receipt.
func TestGoalLinksEachLandedCommitThroughTheJournal(t *testing.T) {
	t.Parallel()
	const staging = "019b0234-1234-7000-8000-000000000001"
	for _, tc := range []struct {
		name, fixture string
		edit          func(t *testing.T, r *goalRecord)
		want          fixtureCase
	}{
		{"a passing week reads through the journal", "week", func(*testing.T, *goalRecord) {}, fixtureCase{"week", 0, ""}},
		{"a merge no receipt holds", "week", func(t *testing.T, r *goalRecord) {
			i := goalJournalRowOf(t, r, 2)
			r.Journal = append(r.Journal[:i], r.Journal[i+1:]...)
		}, fixtureCase{"no receipt", 3, "#2 merged into main at 2026-12-09T07:00:00Z as commit landed-2 by " + goalBotMerger + ", and no receipt of the merge bot holds it"}},
		{"a merge two receipts hold", "week", func(t *testing.T, r *goalRecord) {
			row := r.Journal[goalJournalRowOf(t, r, 2)]
			row.Staging = "019b0234-1234-7000-8000-000000000009"
			r.Journal = append(r.Journal, row)
		}, fixtureCase{"two receipts", 3, "#2's commit landed-2 maps to 2 receipts of the merge bot"}},
		// merge is the row before the post, which mergebot's ConfirmMerge never confirms: one with a
		// confirmed_at planted is still no receipt.
		{"a row still at intent, with a planted confirmed_at", "week", func(t *testing.T, r *goalRecord) {
			row := &r.Journal[goalJournalRowOf(t, r, 2)]
			confirmed := row.IntendedAt.Add(time.Second)
			row.Action, row.ConfirmedAt = "merge", &confirmed
		}, fixtureCase{"at intent", 3, "#2 merged into main at 2026-12-09T07:00:00Z as commit landed-2 by " + goalBotMerger + ", and no receipt of the merge bot holds it"}},
		{"an unconfirmed success_posted row", "week", func(t *testing.T, r *goalRecord) {
			row := &r.Journal[goalJournalRowOf(t, r, 2)]
			if row.Action != goalJournalActionSuccessPosted {
				t.Fatalf("#2's row has action %q; want success_posted", row.Action)
			}
			row.ConfirmedAt = nil
		}, fixtureCase{"unconfirmed", 3, "#2 merged into main at 2026-12-09T07:00:00Z as commit landed-2 by " + goalBotMerger + ", and no receipt of the merge bot holds it"}},
		{"a receipt of a refused call the bot found done", "week", func(t *testing.T, r *goalRecord) {
			row := &r.Journal[goalJournalRowOf(t, r, 2)]
			row.Action, row.RefusedReason = goalJournalActionFoundDone, "Base branch was modified. Review and try the merge again."
		}, fixtureCase{"found done", 0, ""}},
		{"a receipt at another head", "week", func(t *testing.T, r *goalRecord) {
			r.Journal[goalJournalRowOf(t, r, 2)].Layers[0].Head = "dddddddddddddddddddddddddddddddddddddddd"
		}, fixtureCase{"another head", 3, "#2's commit landed-2: its receipt names #2 at head dddddddddddd, not the merged head bbbbbbbbbbbb"}},
		{"a receipt naming another pull request", "week", func(t *testing.T, r *goalRecord) {
			r.Journal[goalJournalRowOf(t, r, 2)].Layers[0].Number = 9
		}, fixtureCase{"another number", 3, "#2's commit landed-2: its receipt names #9 at head bbbbbbbbbbbb, not the merged head bbbbbbbbbbbb"}},
		{"a receipt whose staging the record does not hold", "week", func(t *testing.T, r *goalRecord) {
			r.Journal[goalJournalRowOf(t, r, 2)].Staging = "019b0234-1234-7000-8000-000000000009"
		}, fixtureCase{"no staging", 3, "019b0234-1234-7000-8000-000000000009"}},
		{"a receipt whose staging does not hold the pull request", "week", func(t *testing.T, r *goalRecord) {
			r.Stagings[0].Members = slices.DeleteFunc(slices.Clone(r.Stagings[0].Members), func(m goalMember) bool { return m.Number == 2 })
		}, fixtureCase{"not a member", 3, "#2 at head bbbbbbbbbbbb is no member of staging " + staging + ", which its receipt names"}},
		{"a merge with no merge commit in its facts", "week", func(t *testing.T, r *goalRecord) {
			r.PullRequests[1].MergeCommitSHA = ""
		}, fixtureCase{"no merge commit", 3, "#2 merged at 2026-12-09T07:00:00Z in the window with no merge_commit_sha in its GitHub facts"}},
		{"a landing with no recorded evidence", "week", func(t *testing.T, r *goalRecord) { r.Landed = nil },
			fixtureCase{"no evidence", 3, "the week's failed-test rule is UNKNOWN: staging " + staging + "'s merges #1, #2, #3 have no readable evidence: no landed record holds that staging"}},
		{"a landed record at another commit", "week", func(t *testing.T, r *goalRecord) { r.Landed[0].Commit = "landed-2" },
			fixtureCase{"another commit", 3, "its landed record names commit landed-2 at 2026-12-09T07:00:00Z, not its last merge landed-c at 2026-12-09T07:00:00Z"}},
		{"a landed record at another time", "week", func(t *testing.T, r *goalRecord) { r.Landed[0].MergedAt = r.Landed[0].MergedAt.Add(time.Minute) },
			fixtureCase{"another time", 3, "not its last merge landed-c at 2026-12-09T07:00:00Z"}},
		{"a landed record of a staging no merge binds", "week", func(t *testing.T, r *goalRecord) {
			extra := r.Landed[0]
			extra.Staging = "019b0234-1234-7000-8000-000000000009"
			r.Landed = append(r.Landed, extra)
		}, fixtureCase{"unbound record", 3, "landed record of staging 019b0234-1234-7000-8000-000000000009 at landed-c matches no merge the journal binds"}},
		{"two landed records of one staging", "week", func(t *testing.T, r *goalRecord) { r.Landed = append(r.Landed, r.Landed[0]) },
			fixtureCase{"two records", 3, "staging " + staging + " has more than one landed record"}},
		{"an evidence run that is not the staging's", "week", func(t *testing.T, r *goalRecord) { r.Landed[0].Evidence.Run.ID = 999 },
			fixtureCase{"another run", 3, "run 999 of the record is not the staging's run 201 completed at attempt 1"}},
		{"an incomplete evidence run", "week", func(t *testing.T, r *goalRecord) { r.Landed[0].Evidence.Run.Status = "in_progress" },
			fixtureCase{"incomplete run", 3, "is not the staging's run 201 completed at attempt 1"}},
		// The bot judges its staging push run at attempt 1 alone, and ci.yaml fails ci-ok on any
		// re-run attempt of a push: evidence recorded at another attempt is UNKNOWN.
		{"a re-run attempt as evidence", "week", func(t *testing.T, r *goalRecord) { r.Landed[0].Evidence.Run.Attempt = 2 },
			fixtureCase{"attempt 2", 3, "is not the staging's run 201 completed at attempt 1"}},
		{"an evidence run with no attempt", "week", func(t *testing.T, r *goalRecord) { r.Landed[0].Evidence.Run.Attempt = 0 },
			fixtureCase{"attempt 0", 3, "is not the staging's run 201 completed at attempt 1"}},
		{"an evidence run at another commit", "week", func(t *testing.T, r *goalRecord) { r.Landed[0].Evidence.Run.HeadSHA = "other-c" },
			fixtureCase{"another commit", 3, "its staging run 201 ran at other-c, not at the staging's commit staged-c"}},
		{"a last commit whose tree is not the run's", "week", func(t *testing.T, r *goalRecord) { r.Landed[0].EvidenceTree = "tree-other" },
			fixtureCase{"tree differs", 3, `its last commit landed-c has tree "tree-c", and its staging run's tree is "tree-other"`}},
		{"a tree that is not the staging's", "week", func(t *testing.T, r *goalRecord) { r.Stagings[0].Tree = "tree-other" },
			fixtureCase{"staging tree", 3, `its last commit landed-c has tree "tree-c", and the staging's tree is "tree-other"`}},
		{"a staging with no push run", "week", func(t *testing.T, r *goalRecord) { r.Stagings[0].Pushes = nil },
			fixtureCase{"no run", 3, "its staging run cannot be read: staging " + staging + " has no exact-tree evidence run"}},
		{"an evidence run of no jobs", "week", func(t *testing.T, r *goalRecord) { r.Landed[0].Evidence.Jobs = nil },
			fixtureCase{"no jobs", 3, "landed commit landed-c evidence enumerated no jobs"}},
		// With no landed record, since no landing binds: the one fault is the merges main lacks.
		{"a staging's merges not on main's first-parent history", "week", func(t *testing.T, r *goalRecord) {
			r.MainHistory.Commits = slices.DeleteFunc(r.MainHistory.Commits, func(c goalCommit) bool { return c.Number >= 1 && c.Number <= 3 })
			r.Landed = nil
		}, fixtureCase{"not on history", 3, "is not on main's first-parent history at origin/main"}},
		{"a staging pushed twice reads its last push's run", "week", func(t *testing.T, r *goalRecord) {
			r.Stagings[0].Pushes = append([]struct {
				N   int   `json:"n"`
				Run int64 `json:"run"`
			}{{0, 199}}, r.Stagings[0].Pushes...)
		}, fixtureCase{"week", 0, ""}},
		{"the evidence rule fails through the receipt", "new-failed-test", func(*testing.T, *goalRecord) {},
			fixtureCase{"failed test", 1, "landed commit landed-c, the last merge of staging " + staging + " (#1, #2, #3), added failed target //tests:new"}},
		// A failed job's targets count only from its complete failed-target file of the current
		// version, and only for a job that failed, not one that timed out: anything else is UNKNOWN.
		{"an incomplete failed-target file", "new-failed-test", func(t *testing.T, r *goalRecord) {
			r.Landed[0].Evidence.FailedTargets["31"].Complete = false
		}, fixtureCase{"incomplete", 3, "landed commit landed-c evidence job test-x86_64 (2) has no complete failed-target file"}},
		{"a failed-target file of another version", "new-failed-test", func(t *testing.T, r *goalRecord) {
			r.Landed[0].Evidence.FailedTargets["31"].Version = mergebot.FailedTargetsVersion + 1
		}, fixtureCase{"version", 3, "landed commit landed-c evidence job test-x86_64 (2) has no complete failed-target file"}},
		{"a job that timed out", "new-failed-test", func(t *testing.T, r *goalRecord) {
			r.Landed[0].Evidence.Jobs[0].Conclusion = "timed_out"
		}, fixtureCase{"timed out", 3, "landed commit landed-c evidence job test-x86_64 (2) has no complete failed-target file"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkGoalFile(t, goalJournalWeek(t, tc.fixture, func(r *goalRecord) { tc.edit(t, r) }), tc.want)
		})
	}
}

// The report names a group that landed in part as partial, with the staging run it is judged on and
// its merged members, and names a person's merge that matches no receipt as outside the failed-test
// rule. A merge the receipts bind is judged whatever merged_by reads. Where the week's failed-test
// rule is UNKNOWN for want of readable evidence, the waits, the floor, the backlog and the
// cancellation rule are still computed and reported.
func TestGoalReportsPartialGroupsAndOtherIdentities(t *testing.T) {
	t.Parallel()
	const staging = "019b0234-1234-7000-8000-000000000001"
	for _, tc := range []struct {
		name, fixture string
		want, absent  []string
	}{
		{"a group that landed whole", "week",
			[]string{"landed through the merge journal: staging " + staging + " merged #1, #2, #3; its last commit landed-c"},
			[]string{"partial", "by another identity"}},
		{"a group that landed in part", "partial-group-pass",
			[]string{"landed through the merge journal: staging " + staging + " merged #1, #2 of its 3 members, partial, judged on staging run 201; its last commit landed-2"}, nil},
		{"a person's merge that matches no receipt", "admin-merge",
			[]string{"merged into main by another identity, outside the failed-test rule: #5 by sjawhar"}, nil},
		{"a receipt whose merge a person made", "found-done-by-person", nil, []string{"by another identity"}},
		{"a week whose failed-test rule is UNKNOWN", "partial-group-run-unreadable", []string{
			"top-ranked 10%: 1 of 3 ready pull requests; median wait 1h0m0s",
			"merges a day: 0.29; the week before's: 0.29",
			"ready and not merged: 0 at the start, 0 at the end",
			"group runs cancelled: 0 of 2",
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[goalRecord](t, "goal", tc.fixture)
			report := goalReport(&r)
			for _, want := range tc.want {
				if !strings.Contains(report, want) {
					t.Errorf("the report omits %q:\n%s", want, report)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(report, absent) {
					t.Errorf("the report gives %q:\n%s", absent, report)
				}
			}
		})
	}
}

// A merge that matches no receipt and whose merged_by was not read is UNKNOWN: a reading that
// cannot fail is no pass. So is one whose merged_by.type was not read: only a person's merge, type
// User, leaves the failed-test rule, and an App's (merge-by-another-app.json) is UNKNOWN.
func TestGoalRefusesAMergeItCannotAttribute(t *testing.T) {
	t.Parallel()
	checkGoalFile(t, goalJournalWeek(t, "week", func(r *goalRecord) {
		r.PullRequests[1].MergedBy = ""
		i := goalJournalRowOf(t, r, 2)
		r.Journal = append(r.Journal[:i], r.Journal[i+1:]...)
	}), fixtureCase{"merged_by unread", 3, "#2 merged into main at 2026-12-09T07:00:00Z and the identity that merged it was not read"})
	checkGoalFile(t, goalJournalWeek(t, "admin-merge", func(r *goalRecord) {
		i := slices.IndexFunc(r.PullRequests, func(pr pullRequest) bool { return pr.Number == 5 })
		r.PullRequests[i].MergedByType = ""
	}), fixtureCase{"merged_by.type unread", 3, "#5 merged into main at 2026-12-09T07:30:00Z as commit admin-c by sjawhar, whose account type was not read, and no receipt of the merge bot holds it"})
}
