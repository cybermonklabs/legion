package record_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// The class of an issue's merge history is what its rows show, and nothing else. Seven closed
// issues: one with a merge snapshot, one whose pull request merged as its task's own, and one whose
// closed production check names a pull request derive ANSWERED. One whose run names an open pull
// request, one whose only row is the clock a clear kept of it, and one whose production check names
// pull request 0 derive PARTIAL. The seventh holds no row that bears on a merge: it stands at
// generation 1, its repository and GitHub's spelling of it match, and nothing of a rename is
// configured. It derives NONE, since neither its generation nor its names prove that its work
// never merged. ANSWERED's known merge is the row's own fields. The reads change no row.
func TestMergeHistoryOfUsesOnlyEvidence(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	closed := at.Add(2 * time.Hour)
	head, sha := strings.Repeat("a", 40), strings.Repeat("b", 40)
	keys := []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4", "ACME-5", "ACME-6", "ACME-7"}
	inTx(t, st, func(tx pgx.Tx) {
		for _, key := range keys {
			generation := uint64(2)
			if key == "ACME-7" {
				generation = 1
			}
			seedAt(t, tx, closedIssueFixture(key, generation), phase.Done)
		}
		_, err := records.PutMergeSnapshot(ctx, tx, "ACME-1", Merge{Number: 11, Head: head, SHA: sha, Base: "main", Repo: "acme/widgets", MergedAt: at})
		must(t, err)
		must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: "ACME-2", Repo: "acme/widgets", Number: 12, Branch: "legion/ACME-2", Base: "main",
			HeadSHA: head, MergeSHA: sha, State: PullRequestMerged, MergedAsOwn: true}))
		must(t, records.PutProductionCheck(ctx, tx, ProductionCheck{Issue: "ACME-3", Project: "ACME", Tree: "ACME-3", Repo: "acme/widgets", Number: 13,
			MergeSHA: sha, OpenedAt: at, BoundAt: at.Add(time.Hour), ClosedAt: &closed, Outcome: CheckRecorded}))
		must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: "ACME-4", Repo: "acme/widgets", Number: 14, Branch: "legion/ACME-4", Base: "main",
			HeadSHA: head, State: PullRequestOpen}))
		must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: "ACME-5", Repo: "acme/widgets", Number: 15, Branch: "legion/ACME-5", Base: "main",
			HeadSHA: head, HeadUpdatedAt: at, State: PullRequestClosed}))
		_, err = records.ClearGeneration(ctx, tx, closedIssueFixture("ACME-5", 2), forgetNothing)
		must(t, err)
		must(t, records.PutProductionCheck(ctx, tx, ProductionCheck{Issue: "ACME-6", Project: "ACME", Tree: "ACME-6", Repo: "acme/widgets",
			OpenedAt: at, BoundAt: at.Add(time.Hour)}))
		defaultPlan(t, tx, "ACME-4", 2)
		runNaming(t, tx, "ACME-4", 2, "default", "acme/widgets", 14)
	})

	before := testdb.TableRows(t, st.Pool())
	histories := map[string]MergeHistoryRow{}
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := records.MergeHistoryRows(ctx, tx, "ACME", nil)
		must(t, err)
		for _, history := range rows {
			histories[history.Key] = history
		}
	})
	if changed := testdb.ChangedTables(before, testdb.TableRows(t, st.Pool())); len(changed) != 0 {
		t.Fatalf("the reads of the merge history changed %v, want no row written", changed)
	}

	classes := map[string]MergeHistoryClass{}
	for key, history := range histories {
		classes[key] = history.Class
	}
	want := map[string]MergeHistoryClass{
		"ACME-1": MergeHistoryAnswered, "ACME-2": MergeHistoryAnswered, "ACME-3": MergeHistoryAnswered,
		"ACME-4": MergeHistoryPartial, "ACME-5": MergeHistoryPartial, "ACME-6": MergeHistoryPartial,
		"ACME-7": MergeHistoryNone,
	}
	if !reflect.DeepEqual(classes, want) {
		t.Fatalf("the classes = %v, want %v: three of positive evidence, three of other rows and one silent", classes, want)
	}
	for key, merge := range map[string]Merge{
		"ACME-1": {Number: 11, Head: head, SHA: sha, Base: "main", Repo: "acme/widgets", MergedAt: at},
		"ACME-2": {Number: 12, Head: head, SHA: sha, Base: "main", Repo: "acme/widgets"},
		"ACME-3": {Number: 13, SHA: sha, Repo: "acme/widgets"},
		"ACME-4": {}, "ACME-5": {}, "ACME-6": {}, "ACME-7": {},
	} {
		if got := histories[key].Evidence.Merge; got != merge {
			t.Errorf("the known merge of %s = %+v, want %+v", key, got, merge)
		}
	}
	if got, want := histories["ACME-5"].Evidence.Clocks, []MergeEvidenceClock{{Repo: "acme/widgets", Number: 15}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the clocks of ACME-5 = %+v, want %+v", got, want)
	}
	if got := histories["ACME-4"].Evidence.PullRequest; got == nil || got.Number != 14 || got.State != PullRequestOpen {
		t.Errorf("the pull request of ACME-4 = %+v, want its open #14", got)
	}
	if got := histories["ACME-6"].Evidence.Check; got == nil || got.Number != 0 {
		t.Errorf("the production check of ACME-6 = %+v, want its assessment of pull request 0", got)
	}
	if silent := histories["ACME-7"].Evidence; silent.PullRequest != nil || silent.Check != nil || len(silent.Clocks) != 0 || silent.OtherRows {
		t.Errorf("the evidence of ACME-7 = %+v, want no row", silent)
	}
	for key, history := range histories {
		if missing := key == "ACME-3"; history.MissingMetadata != missing {
			t.Errorf("the missing metadata of %s = %t, want %t: only the merge-only check knows no base and no final head", key, history.MissingMetadata, missing)
		}
	}
}

func TestTheMergeHistoryOfAnIssueWithTwoCheckRowsReadsTheNewestMergesCheck(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	issue := closedIssueFixture("ACME-1", 2)
	sha := strings.Repeat("a", 40)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		for i, commit := range []string{sha, strings.Repeat("b", 40)} {
			must(t, records.PutProductionCheck(ctx, tx, ProductionCheck{Issue: issue.Key, Project: issue.Project,
				Tree: issue.Tree, Repo: issue.Repo, Number: 11 + i, MergeSHA: commit, Generation: issue.Generation,
				OpenedAt: at.Add(time.Duration(i) * time.Hour), BoundAt: at.Add(3 * time.Hour)}))
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		assert := func(want int) {
			t.Helper()
			row, err := records.MergeHistoryOf(ctx, tx, issue.Key)
			must(t, err)
			rows, err := records.MergeHistoryRows(ctx, tx, issue.Project, []string{issue.Repo})
			must(t, err)
			if row.Evidence.Check == nil || row.Evidence.Check.Number != want ||
				len(rows) != 1 || !reflect.DeepEqual(rows[0], row) {
				t.Fatalf("history check = %+v, batch = %+v, want one row showing check #%d", row.Evidence.Check, rows, want)
			}
		}
		assert(12)
		_, err := records.PutMergeSnapshot(ctx, tx, issue.Key, Merge{Number: 11, SHA: sha, Base: "main", Repo: issue.Repo, MergedAt: at})
		must(t, err)
		assert(11)
	})
}

// A merge into another issue's branch (PullRequest.MergedIntoIssueBase) is no merge of the issue,
// at each site of the record that would take a merged row as the issue's merge. Each odd issue
// holds such a merge and the even issue after it the same merge into main, merged as its task's
// own, its control. ACME-1 and ACME-2 keep their merged row, which their run names: ACME-1's is
// another row of the evidence (PARTIAL, no known merge) and ACME-2's its merge (ANSWERED). ACME-3
// and ACME-4 are cleared to a new generation: the clear saves ACME-4's merge as its snapshot and
// none of ACME-3's, whose clock alone stays (PARTIAL). ACME-5 and ACME-6 open a later pull request
// on the merged branch, which replaces no row (dispatch://INFRA-5910 D1), and a later run names it:
// ACME-6's merged row stays its merge (ANSWERED) with no snapshot, and ACME-5's stacked merged row
// stays another row (PARTIAL).
func TestAMergeIntoAnotherIssuesBranchIsNoMergeOfTheIssue(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	head, sha := strings.Repeat("a", 40), strings.Repeat("b", 40)
	merged := func(key string, number int, stacked bool) PullRequest {
		base := "main"
		if stacked {
			base = "legion/ACME-9"
		}
		return PullRequest{Issue: key, Repo: "acme/widgets", Number: number, Branch: "legion/" + key, Base: base, HeadSHA: head, MergeSHA: sha,
			MergedAt: at, State: PullRequestMerged, MergedIntoIssueBase: stacked, MergedAsOwn: !stacked}
	}
	inTx(t, st, func(tx pgx.Tx) {
		for i, key := range []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4", "ACME-5", "ACME-6"} {
			seedAt(t, tx, closedIssueFixture(key, 2), phase.Done)
			must(t, records.PutPullRequest(ctx, tx, merged(key, 11+i, i%2 == 0)))
		}
		for _, key := range []string{"ACME-3", "ACME-4"} {
			_, err := records.ClearGeneration(ctx, tx, closedIssueFixture(key, 2), forgetNothing)
			must(t, err)
		}
		for i, key := range []string{"ACME-5", "ACME-6"} {
			must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: key, Repo: "acme/widgets", Number: 25 + i, Branch: "legion/" + key,
				Base: "main", HeadSHA: head, State: PullRequestOpen}))
		}
		for key, numbers := range map[string][]int{"ACME-1": {11}, "ACME-2": {12}, "ACME-5": {15, 25}, "ACME-6": {16, 26}} {
			defaultPlan(t, tx, key, 2)
			for _, number := range numbers {
				runNaming(t, tx, key, 2, "default", "acme/widgets", number)
			}
		}
	})

	histories := map[string]MergeHistoryRow{}
	snapshots := map[string]Merge{}
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := records.MergeHistoryRows(ctx, tx, "ACME", nil)
		must(t, err)
		for _, history := range rows {
			histories[history.Key] = history
			issue, err := records.Issue(ctx, tx, history.Key)
			must(t, err)
			snapshots[history.Key] = issue.Merge
		}
	})
	for _, tc := range []struct {
		key      string
		class    MergeHistoryClass
		snapshot int
	}{
		{"ACME-1", MergeHistoryPartial, 0}, {"ACME-2", MergeHistoryAnswered, 0},
		{"ACME-3", MergeHistoryPartial, 0}, {"ACME-4", MergeHistoryAnswered, 14},
		{"ACME-5", MergeHistoryPartial, 0}, {"ACME-6", MergeHistoryAnswered, 0},
	} {
		history := histories[tc.key]
		if history.Class != tc.class {
			t.Errorf("the merge history of %s = %s (evidence %+v), want %s", tc.key, history.Class, history.Evidence, tc.class)
		}
		if got := snapshots[tc.key].Number; got != tc.snapshot {
			t.Errorf("the merge snapshot of %s names #%d, want #%d", tc.key, got, tc.snapshot)
		}
	}
	if stacked := histories["ACME-1"].Evidence; stacked.MergedRow || !stacked.OtherRows || stacked.Merge.Merged() ||
		stacked.PullRequest == nil || !stacked.PullRequest.MergedIntoIssueBase {
		t.Errorf("the evidence of ACME-1 = %+v, want its merged row into another issue's branch as another row, with no known merge", stacked)
	}
}

// A production check is merge evidence of the issue only where its pull request is the issue's own
// and that merge did not go into another issue's branch, as the record's rows say: the pull request
// row of the check's repository, compared without case, and number, else the clock a clear kept of
// it. ACME-9 is the base issue, whose pull request #30 merged into main and carried the work merged
// into its branch there. ACME-1 merged its #11 into legion/ACME-9, and its check opened on the
// carrier's merge, #30 (spelled Acme/Widgets), whose row is ACME-9's: PARTIAL, with no known merge,
// and the check kept as a candidate of a merge read. ACME-2 is the same with its own row cleared to
// the clock of #12. ACME-3's check names its own #13, whose row records its merge into
// legion/ACME-9: a check a release before opened on the issue's own stacked merge, PARTIAL too. The
// controls: ACME-4's check names its own #14, merged into main, and ACME-5's its own #15, which a
// clear before the merge snapshot was kept deleted, leaving the clock that names ACME-5: each check
// is positive evidence, and each issue ANSWERED with that merge. A check whose pull request no row
// and no clock names stays positive (TestMergeHistoryOfUsesOnlyEvidence's ACME-3). Each merge into
// main merged as its task's own, and the run of each issue whose stacked row stays names that row.
// Each issue is one row of the read.
func TestAProductionCheckIsMergeEvidenceOnlyOfTheIssuesOwnMerge(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	closed := at.Add(2 * time.Hour)
	head, sha, carried := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	merged := func(key string, number int, base string) PullRequest {
		return PullRequest{Issue: key, Repo: "acme/widgets", Number: number, Branch: "legion/" + key, Base: base, HeadSHA: head, MergeSHA: sha,
			MergedAt: at, State: PullRequestMerged, MergedIntoIssueBase: base != "main", MergedAsOwn: base == "main"}
	}
	check := func(key, repo string, number int, mergeSHA string) ProductionCheck {
		return ProductionCheck{Issue: key, Project: "ACME", Tree: key, Repo: repo, Number: number, MergeSHA: mergeSHA, OpenedAt: at,
			BoundAt: at.Add(time.Hour), ClosedAt: &closed, Outcome: CheckRecorded}
	}
	keys := []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4", "ACME-5", "ACME-9"}
	inTx(t, st, func(tx pgx.Tx) {
		for _, key := range keys {
			seedAt(t, tx, closedIssueFixture(key, 2), phase.Done)
		}
		carrier := merged("ACME-9", 30, "main")
		carrier.MergeSHA = carried
		must(t, records.PutPullRequest(ctx, tx, carrier))
		for i, key := range []string{"ACME-1", "ACME-2", "ACME-3"} {
			must(t, records.PutPullRequest(ctx, tx, merged(key, 11+i, "legion/ACME-9")))
		}
		must(t, records.PutPullRequest(ctx, tx, merged("ACME-4", 14, "main")))
		_, err := records.ClearGeneration(ctx, tx, closedIssueFixture("ACME-2", 2), forgetNothing)
		must(t, err)
		_, err = tx.Exec(ctx, `insert into cleared_pull_requests (repo, number, issue, head_updated_at, cleared_at)
			values ('acme/widgets', 15, 'ACME-5', $1, $1)`, at)
		must(t, err)
		must(t, records.PutProductionCheck(ctx, tx, check("ACME-1", "Acme/Widgets", 30, carried)))
		must(t, records.PutProductionCheck(ctx, tx, check("ACME-2", "acme/widgets", 30, carried)))
		must(t, records.PutProductionCheck(ctx, tx, check("ACME-3", "acme/widgets", 13, sha)))
		must(t, records.PutProductionCheck(ctx, tx, check("ACME-4", "acme/widgets", 14, sha)))
		must(t, records.PutProductionCheck(ctx, tx, check("ACME-5", "acme/widgets", 15, sha)))
		for key, number := range map[string]int{"ACME-1": 11, "ACME-3": 13} {
			defaultPlan(t, tx, key, 2)
			runNaming(t, tx, key, 2, "default", "acme/widgets", number)
		}
	})

	histories := map[string]MergeHistoryRow{}
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := records.MergeHistoryRows(ctx, tx, "ACME", nil)
		must(t, err)
		if len(rows) != len(keys) {
			t.Fatalf("the read answered %d rows, want one for each of the %d issues", len(rows), len(keys))
		}
		for _, history := range rows {
			histories[history.Key] = history
		}
	})
	for _, tc := range []struct {
		key        string
		class      MergeHistoryClass
		checkProof bool
		merge      Merge
		check      MergeEvidenceCheck
	}{
		{"ACME-1", MergeHistoryPartial, false, Merge{}, MergeEvidenceCheck{Repo: "Acme/Widgets", Number: 30, MergeSHA: carried}},
		{"ACME-2", MergeHistoryPartial, false, Merge{}, MergeEvidenceCheck{Repo: "acme/widgets", Number: 30, MergeSHA: carried}},
		{"ACME-3", MergeHistoryPartial, false, Merge{}, MergeEvidenceCheck{Repo: "acme/widgets", Number: 13, MergeSHA: sha}},
		{"ACME-4", MergeHistoryAnswered, true, Merge{Number: 14, Head: head, SHA: sha, Base: "main", Repo: "acme/widgets"},
			MergeEvidenceCheck{Repo: "acme/widgets", Number: 14, MergeSHA: sha}},
		{"ACME-5", MergeHistoryAnswered, true, Merge{Number: 15, SHA: sha, Repo: "acme/widgets"}, MergeEvidenceCheck{Repo: "acme/widgets", Number: 15, MergeSHA: sha}},
	} {
		evidence := histories[tc.key].Evidence
		if got := histories[tc.key].Class; got != tc.class {
			t.Errorf("the merge history of %s = %s (evidence %+v), want %s", tc.key, got, evidence, tc.class)
		}
		if evidence.MergeOnlyCheck != tc.checkProof || evidence.Merge != tc.merge {
			t.Errorf("the check of %s proves a merge %t with the known merge %+v, want %t with %+v", tc.key, evidence.MergeOnlyCheck, evidence.Merge,
				tc.checkProof, tc.merge)
		}
		if evidence.Check == nil || evidence.Check.Repo != tc.check.Repo || evidence.Check.Number != tc.check.Number ||
			evidence.Check.MergeSHA != tc.check.MergeSHA {
			t.Errorf("the production check of %s = %+v, want it kept as %+v", tc.key, evidence.Check, tc.check)
		}
	}
	if got, want := histories["ACME-2"].Evidence.Clocks, []MergeEvidenceClock{{Repo: "acme/widgets", Number: 12}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the clocks of ACME-2 = %+v, want %+v", got, want)
	}
}

// A clock a clear kept counts for the issue its issue column names at the read, never for the
// issue whose repository and number match it. LEGION-1 and LEGION-2 each hold a clock of pull
// request 42, under the old name and the new one, so each derives PARTIAL. The rename of LEGION-1
// merges its clock into the row the new name holds, which then names LEGION-1: LEGION-1 still
// derives PARTIAL, and LEGION-2, which holds no other row, derives NONE.
func TestARenameMovesAClearedClockToAnotherIssue(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	const from, to = "sjawhar/legion", "cybermonklabs/legion"
	applied := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	records := NewStore()
	for _, seed := range []struct {
		key, repo        string
		clock, clearedAt time.Time
	}{
		{"LEGION-1", from, applied.Add(time.Hour), applied.Add(2 * time.Hour)},
		{"LEGION-2", to, applied, applied.Add(3 * time.Hour)},
	} {
		inTx(t, st, func(tx pgx.Tx) {
			issue := issueFixture(seed.key)
			issue.Tree, issue.Parent, issue.Repo, issue.GitHubRepo = seed.key, nil, seed.repo, seed.repo
			seedAt(t, tx, issue, issue.Phase)
			must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: seed.key, Repo: seed.repo, Number: 42, Branch: "legion/" + seed.key,
				HeadSHA: "head", HeadUpdatedAt: seed.clock, State: PullRequestClosed}))
			_, err := records.ClearGeneration(ctx, tx, issue, forgetNothing)
			must(t, err)
			// The clear stamps its row with its transaction's moment; the seed places each clear
			// at its own moment, the later of the two being LEGION-2's.
			_, err = tx.Exec(ctx, `update cleared_pull_requests set cleared_at = $3 where repo = $1 and number = $2`, seed.repo, 42, seed.clearedAt)
			must(t, err)
		})
	}
	classes := func() map[string]MergeHistoryClass {
		t.Helper()
		got := map[string]MergeHistoryClass{}
		inTx(t, st, func(tx pgx.Tx) {
			for _, key := range []string{"LEGION-1", "LEGION-2"} {
				history, err := records.MergeHistoryOf(ctx, tx, key)
				must(t, err)
				got[key] = history.Class
			}
		})
		return got
	}
	if got, want := classes(), map[string]MergeHistoryClass{"LEGION-1": MergeHistoryPartial, "LEGION-2": MergeHistoryPartial}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the classes before the rename = %v, want %v: each holds its own clock", got, want)
	}
	inTx(t, st, func(tx pgx.Tx) {
		_, err := RenameIssueRepository(ctx, tx, "LEGION-1", from, to)
		must(t, err)
	})
	if got, want := classes(), map[string]MergeHistoryClass{"LEGION-1": MergeHistoryPartial, "LEGION-2": MergeHistoryNone}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the classes after the rename = %v, want %v: the one clock left names LEGION-1", got, want)
	}
}

// An issue with several pull requests that its runs name — two on legion/<KEY> in its own
// repository, one of them merged as its task's own, and a third in another repository — appears
// once in MergeHistoryRows and reads its merge among them.
func TestMergeHistoryReturnsOneRowPerIssueWithMultiplePullRequests(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := closedIssueFixture("ACME-10", 1)
	issue.DefaultBranch = "main"
	head, sha := strings.Repeat("a", 40), strings.Repeat("b", 40)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: "ACME-10", Repo: "acme/widgets", Number: 3955, Branch: "legion/ACME-10",
			Base: "legion/ACME-10-ci-base", HeadSHA: head, State: PullRequestOpen}))
		must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: "ACME-10", Repo: "acme/widgets", Number: 3654, Branch: "legion/ACME-10",
			Base: "main", HeadSHA: head, MergeSHA: sha, State: PullRequestMerged, MergedAsOwn: true}))
		must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: "ACME-10", Repo: "acme/gadgets", Number: 7, Branch: "legion/ACME-10",
			Base: "main", HeadSHA: head, State: PullRequestOpen}))
		defaultPlan(t, tx, "ACME-10", 1)
		runNaming(t, tx, "ACME-10", 1, "default", "acme/widgets", 3955)
		runNaming(t, tx, "ACME-10", 1, "default", "acme/widgets", 3654)
		runNaming(t, tx, "ACME-10", 1, "default", "acme/gadgets", 7)
	})
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := records.MergeHistoryRows(ctx, tx, "ACME", nil)
		must(t, err)
		if len(rows) != 1 {
			t.Fatalf("MergeHistoryRows returned %d rows, want 1: %+v", len(rows), rows)
		}
		if rows[0].Class != MergeHistoryAnswered || rows[0].Evidence.PullRequest == nil || rows[0].Evidence.PullRequest.Number != 3654 {
			t.Fatalf("MergeHistoryRows[0] = %+v, want ANSWERED with #3654", rows[0])
		}
	})
}

// An issue's merge history reads only the pull requests that the record ties to the issue's own
// work by repository and number, never by branch. It reads a pull request that merged as its task's
// own (PullRequest.MergedAsOwn: the pull request of its task's run when it merged), and a pull
// request that a run of the issue's current generation names (Run.PullRequest). Of the pull
// requests that such a run names, it does not read one the issue links, one whose row is another
// issue's, one of another repository than the issue's, or a merge that did not merge as its task's
// own. Of the merges it reads, it reads the newest. The branch of a pull request and the number of
// tasks in the plan do not change what it reads.
//
//   - ACME-10's plan holds two tasks that no task needs: build and notes. #31, from agent/widgets, a
//     branch the daemon chose for no task, merged as build's own, and build's run names it. notes
//     does no implementation work, and it never ran. #30 merged on the issue's own branch,
//     legion/ACME-10, as no task's own, and no run names it. The history is #31's merge.
//   - ACME-11's one task ran on the issue's own branch, legion/ACME-11, where #40 stands open. No
//     run names #40. The run names #41, which merged from agent/gadgets as the task's own. The
//     history is #41's merge.
//   - ACME-12's runs name acme/gadgets#50, of another repository; #51, whose row is ACME-13's; #54,
//     open, which ACME-12 links; and #55, which merged as no task's own. #53 merged on the issue's
//     own branch, legion/ACME-12, as no task's own, and no run names it. The history reads no pull
//     request: NONE.
//   - ACME-14's task b needs task a. #60 merged as a's own at 10:00, and #61 merged as b's own at
//     09:00. The history is #60's merge, the newer one, although #61 has the higher number.
//   - ACME-15 stands at generation 2. Only a run of generation 1 names #56, which stands open on the
//     issue's own branch, legion/ACME-15. The history reads no pull request: NONE.
//   - ACME-16 has no plan and no run. #70 merged from agent/own as its task's own. The history is
//     #70's merge.
//   - ACME-17's run names #57, which stands open on agent/open. The history reads #57: PARTIAL.
//
// MergeHistoryRows reads each issue as MergeHistoryOf does. A record whose runs keep no pull request
// (step_starts.pr_repo and pr_number absent, as releases before them wrote it) still reads each
// merge as its task's own, reads no pull request that only a run names, and fails no read.
func TestMergeHistoryReadsTheNamedMergingTasksPullRequest(t *testing.T) {
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	head, sha := strings.Repeat("a", 40), strings.Repeat("b", 40)
	pull := func(issue, repo string, number int, branch string, state PullRequestState, own bool, mergedAt time.Time) PullRequest {
		pr := PullRequest{Issue: issue, Repo: repo, Number: number, Branch: branch, Base: "main", HeadSHA: head, State: state, MergedAsOwn: own}
		if state == PullRequestMerged {
			pr.MergeSHA, pr.MergedAt = sha, mergedAt
		}
		return pr
	}
	inTx(t, st, func(tx pgx.Tx) {
		for key, generation := range map[string]uint64{"ACME-10": 1, "ACME-11": 1, "ACME-12": 1, "ACME-13": 1, "ACME-14": 1, "ACME-15": 2,
			"ACME-16": 1, "ACME-17": 1} {
			issue := closedIssueFixture(key, generation)
			issue.DefaultBranch = "main"
			must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		}
		plan := func(key string, generation uint64, tasks []PlanTask, steps []PlanStep) {
			t.Helper()
			for i := range tasks {
				tasks[i].Issue, tasks[i].Generation, tasks[i].PlanVersion = key, generation, 1
			}
			putPlan(t, tx, PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-" + key, Source: PlanSourceOwner,
				GivenBy: planOwner, GivenAt: planGivenAt}, tasks, steps)
		}
		built := PlanTask{Task: "build", BlockText: "Build the widget.", StepsByDefault: true, State: TaskDone}
		plan("ACME-10", 1, []PlanTask{built, {Task: "notes", BlockText: "Review the notes.", State: TaskWaiting}},
			[]PlanStep{{Issue: "ACME-10", Generation: 1, Task: "notes", Position: 1, Role: "reviewer", Type: "review"}})
		plan("ACME-11", 1, []PlanTask{built}, nil)
		plan("ACME-12", 1, []PlanTask{built}, nil)
		plan("ACME-14", 1, []PlanTask{
			{Task: "a", BlockText: "Build the widget.", StepsByDefault: true, State: TaskDone},
			{Task: "b", BlockText: "Finish the widget.", StepsByDefault: true, State: TaskDone, Needs: []string{"a"}},
		}, nil)
		plan("ACME-15", 1, []PlanTask{built}, nil)
		plan("ACME-15", 2, []PlanTask{built}, nil)
		plan("ACME-17", 1, []PlanTask{built}, nil)
		var unmerged time.Time
		for _, pr := range []PullRequest{
			pull("ACME-10", "acme/widgets", 30, "legion/ACME-10", PullRequestMerged, false, unmerged),
			pull("ACME-10", "acme/widgets", 31, "agent/widgets", PullRequestMerged, true, unmerged),
			pull("ACME-11", "acme/widgets", 40, "legion/ACME-11", PullRequestOpen, false, unmerged),
			pull("ACME-11", "acme/widgets", 41, "agent/gadgets", PullRequestMerged, true, unmerged),
			pull("ACME-12", "acme/gadgets", 50, "legion/ACME-12", PullRequestMerged, true, unmerged),
			pull("ACME-13", "acme/widgets", 51, "legion/ACME-13", PullRequestMerged, true, unmerged),
			pull("ACME-12", "acme/widgets", 53, "legion/ACME-12", PullRequestMerged, false, unmerged),
			pull("ACME-12", "acme/widgets", 54, "fork/feature", PullRequestOpen, false, unmerged),
			pull("ACME-12", "acme/widgets", 55, "agent/sibling", PullRequestMerged, false, unmerged),
			pull("ACME-14", "acme/widgets", 60, "agent/a", PullRequestMerged, true, at.Add(2*time.Hour)),
			pull("ACME-14", "acme/widgets", 61, "agent/b", PullRequestMerged, true, at.Add(time.Hour)),
			pull("ACME-15", "acme/widgets", 56, "legion/ACME-15", PullRequestOpen, false, unmerged),
			pull("ACME-16", "acme/widgets", 70, "agent/own", PullRequestMerged, true, unmerged),
			pull("ACME-17", "acme/widgets", 57, "agent/open", PullRequestOpen, false, unmerged),
		} {
			must(t, records.PutPullRequest(ctx, tx, pr))
		}
		must(t, records.ReplacePullRequestLinks(ctx, tx, "ACME-12", []PullRequestLink{{Repo: "acme/widgets", Number: 54}}))
		for _, run := range []struct {
			key        string
			generation uint64
			task, repo string
			number     int
		}{
			{"ACME-10", 1, "build", "acme/widgets", 31}, {"ACME-11", 1, "build", "acme/widgets", 41},
			{"ACME-12", 1, "build", "acme/gadgets", 50}, {"ACME-12", 1, "build", "acme/widgets", 51},
			{"ACME-12", 1, "build", "acme/widgets", 54}, {"ACME-12", 1, "build", "acme/widgets", 55},
			{"ACME-14", 1, "a", "acme/widgets", 60}, {"ACME-14", 1, "b", "acme/widgets", 61},
			{"ACME-15", 1, "build", "acme/widgets", 56}, {"ACME-17", 1, "build", "acme/widgets", 57},
		} {
			runNaming(t, tx, run.key, run.generation, run.task, run.repo, run.number)
		}
	})
	type expected struct {
		class        MergeHistoryClass
		read, merged int
	}
	wants := map[string]expected{
		"ACME-10": {MergeHistoryAnswered, 31, 31}, "ACME-11": {MergeHistoryAnswered, 41, 41}, "ACME-12": {MergeHistoryNone, 0, 0},
		"ACME-14": {MergeHistoryAnswered, 60, 60}, "ACME-15": {MergeHistoryNone, 0, 0}, "ACME-16": {MergeHistoryAnswered, 70, 70},
		"ACME-17": {MergeHistoryPartial, 57, 0},
	}
	check := func(tx pgx.Tx, wants map[string]expected, where string) {
		t.Helper()
		rows, err := records.MergeHistoryRows(ctx, tx, "ACME", nil)
		must(t, err)
		batch := map[string]MergeHistoryRow{}
		for _, row := range rows {
			batch[row.Key] = row
		}
		for key, want := range wants {
			row, err := records.MergeHistoryOf(ctx, tx, key)
			must(t, err)
			if !reflect.DeepEqual(batch[key], row) {
				t.Errorf("%s, MergeHistoryRows reads %s as %+v, want %+v, as MergeHistoryOf reads it", where, key, batch[key], row)
			}
			read := 0
			if row.Evidence.PullRequest != nil {
				read = row.Evidence.PullRequest.Number
			}
			if row.Class != want.class || read != want.read || row.Evidence.Merge.Number != want.merged {
				t.Errorf("%s, the merge history of %s = %s, reading #%d with the known merge #%d (evidence %+v), want %s reading #%d with the known merge #%d",
					where, key, row.Class, read, row.Evidence.Merge.Number, row.Evidence, want.class, want.read, want.merged)
			}
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		check(tx, wants, "where runs keep their pull requests")
	})
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `alter table step_starts drop column pr_repo cascade, drop column pr_number cascade`)
		must(t, err)
		older := map[string]expected{}
		for key, want := range wants {
			older[key] = want
		}
		older["ACME-17"] = expected{class: MergeHistoryNone}
		check(tx, older, "where runs keep no pull request")
	})
}

// defaultPlan writes the default plan of the generation of key, which holds no plan rows: version 0
// of the source default, and its one task, default, done.
func defaultPlan(t *testing.T, tx pgx.Tx, key string, generation uint64) {
	t.Helper()
	putPlan(t, tx, PlanVersion{Issue: key, Generation: generation, Source: PlanSourceDefault, GivenAt: planGivenAt},
		[]PlanTask{{Issue: key, Generation: generation, Task: "default", BlockText: "The project's default steps.", StepsByDefault: true,
			State: TaskDone}}, nil)
}

// runNaming writes a run of task of the plan of key at generation that names repo#number
// (Run.PullRequest), as a start that decided its pull request names it (RunStart.PullRequest),
// whatever the branch of that pull request is. The run ends at once: a write of a pull request
// names its pull request on open runs alone (Postgres.PutPullRequest), so the run keeps the pull
// request it names.
func runNaming(t *testing.T, tx pgx.Tx, key string, generation uint64, task, repo string, number int) {
	t.Helper()
	ctx := t.Context()
	records := NewStore()
	id, err := recordtest.TaskOf(ctx, tx, records, key, generation, task)
	must(t, err)
	const agent = "legion-acme-implementer"
	at := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	place := TaskPlace{Kind: PlaceStep, Position: 1}
	run, err := records.StartRun(ctx, tx, id, place, RunStart{Claim: agent, StartedAt: at, PullRequestRead: true,
		PullRequest: &PullRequest{Issue: key, Repo: repo, Number: number},
		Record: func(StepRef) StepRecord {
			return StepRecord{Task: task, Step: place.Position, Kind: place.Kind, Agent: agent, Generation: generation, StartedAt: &at}
		}})
	must(t, err)
	if _, ended, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil || !ended {
		t.Fatalf("end the run of task %s of %s naming %s#%d = %t, %v; want it ended", task, key, repo, number, ended, err)
	}
}
