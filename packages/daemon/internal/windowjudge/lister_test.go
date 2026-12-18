package windowjudge

import (
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The merge lister's tests read hand-built snapshots of ruleRepo's acme/rules, where each pull
// request's state, checks and approval check are read at its head and it lands alone on main (no
// stack), so the rule judge reads readiness and rank there and a pair can qualify. They drive the
// lister the replay drives (list) and its answer lookup (an answers file through LoadAnswers, read
// by gitReader.ask), not a copy of either.

// mergeRecord is acme/rules's record of #m of issue merged by the squash commit "squash", whose
// parent on main is "parent": main's base commits in their order, the squash last.
func mergeRecord(m int, issue string) *window.Repository {
	return &window.Repository{
		BaseBranch: "main",
		BaseCommits: []window.BaseCommit{
			{SHA: "base0", At: ruleNow.Add(-2 * time.Hour)},
			{SHA: "parent", At: ruleNow.Add(-time.Hour)},
			{SHA: "squash", At: ruleNow.Add(time.Hour), PR: m},
		},
		PullRequests: []window.PullRequest{{
			Number: m, Issue: issue, State: "closed", Base: "main", Merged: ruleNow.Add(time.Hour), MergeCommit: "squash",
			QueueStays: []window.QueueStay{{Entered: ruleNow, Exited: ruleNow.Add(time.Hour), Merged: true, MergeCommit: "squash"}},
		}},
	}
}

// mergeEntry is #m of issue asking to enter the queue at ruleNow, its recorded stay ending in a
// merge.
func mergeEntry(m int, issue string) sim.QueueEntry {
	return sim.QueueEntry{PullRequest: m, Issue: issue, RecordedEntered: ruleNow, RecordedExited: ruleNow.Add(time.Hour), RecordedMerged: true}
}

// answerAt is the worker's verdict of the listing question of head, landed on base with nothing
// below and protecting itself.
func answerAt(base, head string, verdict bridge.Verdict) bridge.BaseAnswer {
	q := bridge.Question{Head: head, Protected: head}
	return bridge.BaseAnswer{Base: base, Answer: bridge.Answer{Question: q, Verdict: verdict, Files: []string{}, Method: bridge.MethodVersion}}
}

// listingRule is a rule observing acme/rules, whose source of Git answers is an answers file of
// listing answers, loaded as the replay loads one (LoadAnswers), or none where listing is nil.
func listingRule(t *testing.T, listing []bridge.BaseAnswer) *Rule {
	t.Helper()
	r := &Rule{books: map[string]*questionBook{"acme/rules": newQuestionBook()}}
	if listing != nil {
		if err := r.LoadAnswers("acme/rules", bridge.AnswerFile{Repo: "acme/rules", Method: bridge.MethodVersion, Listing: listing}); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// listingOf runs the lister over the entry of #m of issue at in, judged e, and answers the
// repository's merge list.
func listingOf(t *testing.T, r *Rule, in bridge.SnapshotInput, e bridge.Evaluation, m int, issue string) sim.ListingReport {
	t.Helper()
	return listingWith(t, r, in, e, mergeRecord(m, issue), mergeEntry(m, issue))
}

// listingWith runs the lister over entry at in, judged e, with record, and answers the
// repository's merge list.
func listingWith(t *testing.T, r *Rule, in bridge.SnapshotInput, e bridge.Evaluation, record *window.Repository, entry sim.QueueEntry) sim.ListingReport {
	t.Helper()
	r.list(newScene(ruleInput(in, e, nil)), record, []sim.QueueEntry{entry}, ruleNow)
	if r.err != nil {
		t.Fatal(r.err)
	}
	return r.QuestionReports()[0].Listing
}

// onCommits makes record's merge one by the squash commit squash, whose parent is parent.
func onCommits(record *window.Repository, parent, squash string) {
	record.BaseCommits[1].SHA, record.BaseCommits[2].SHA = parent, squash
	record.PullRequests[0].MergeCommit, record.PullRequests[0].QueueStays[0].MergeCommit = squash, squash
}

// counts is a listing's counts, its questions and merges left out.
type counts struct{ considered, excluded, qualified, unjudged, answered, clean, listed int }

func countsOf(l sim.ListingReport) counts {
	unjudged := 0
	for _, gap := range l.Unjudged {
		unjudged += gap.Count
	}
	return counts{l.Considered, l.Excluded, l.Qualified, unjudged, l.Answered, l.Clean, l.Listed}
}

// (a) In rivals the window holds #2 of ACME-2 for #1 of ACME-1, ready and above it on the board.
// #2 merges by the squash commit "squash" on "parent" all the same; #1's head lands on the parent
// and no longer on the squash, so the merge is listed, whole, with the window's verdict of #2 at its
// entry, which names #1 as its holder.
func TestTheListerListsAMergeAfterWhichAReadyHigherHeadNoLongerLands(t *testing.T) {
	t.Parallel()
	in, e, _ := rivals(t)
	r := listingRule(t, []bridge.BaseAnswer{
		answerAt("parent", "head1", bridge.VerdictClean),
		answerAt("squash", "head1", bridge.VerdictChangeConflictsBase),
	})
	l := listingOf(t, r, in, e, 2, "ACME-2")
	if got := countsOf(l); got != (counts{considered: 1, qualified: 1, answered: 1, clean: 1, listed: 1}) || !l.Complete {
		t.Fatalf("listing counts %+v, complete %t; want one pair, qualified, answered, clean before the merge and listed, complete", got, l.Complete)
	}
	if l.Asked != 2 || l.Distinct != 2 || l.Overlap != 0 || l.Bound != sim.MaxListedMerges {
		t.Errorf("listing questions %d asked, %d distinct, %d overlap, bound %d; want 2, 2, 0 and %d", l.Asked, l.Distinct, l.Overlap, l.Bound, sim.MaxListedMerges)
	}
	var line string
	for _, h := range e.Heads {
		for _, v := range h.PullRequests {
			if v.Number == 2 {
				line = v.Line
			}
		}
	}
	want := sim.ListedMerge{
		Repo: "acme/rules", Merge: 2, MergeIssue: "ACME-2",
		Entered: momentText(ruleNow), RecordedEntered: momentText(ruleNow), Merged: momentText(ruleNow.Add(time.Hour)),
		Squash: "squash", Parent: "parent", Head: 1, HeadSHA: "head1",
		MergeRanks: []sim.ListedRank{{Issue: "ACME-2", Project: "ACME", Priority: "P1", Board: "b"}},
		HeadRanks:  []sim.ListedRank{{Issue: "ACME-1", Project: "ACME", Priority: "P1", Board: "a"}},
		Verdict:    "held", Line: line, Holders: []int{1}, NamesHead: true,
	}
	if len(l.Merges) != 1 || !reflect.DeepEqual(l.Merges[0], want) || line == "" {
		t.Fatalf("listed merges %+v; want %+v", l.Merges, want)
	}
}

// (b) A merge is listed only where the head landed before it and no longer lands after it. A head
// that lands at both, or at neither, is answered and not listed; a conflict with the protected head
// alone is a head that lands, so a conflict before and a base conflict after is listed.
func TestTheListerListsOnlyACleanLandingThatTheMergeEnds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		before, after bridge.Verdict
		want          counts
	}{
		{"lands before and after", bridge.VerdictClean, bridge.VerdictClean, counts{considered: 1, qualified: 1, answered: 1, clean: 1}},
		{"lands neither before nor after", bridge.VerdictChangeConflictsBase, bridge.VerdictChangeConflictsBase, counts{considered: 1, qualified: 1, answered: 1}},
		{"lands only after", bridge.VerdictChangeConflictsBase, bridge.VerdictClean, counts{considered: 1, qualified: 1, answered: 1}},
		{"lands before with a conflict of its own head, and not after", bridge.VerdictConflict, bridge.VerdictChangeConflictsBase,
			counts{considered: 1, qualified: 1, answered: 1, clean: 1, listed: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in, e, _ := rivals(t)
			r := listingRule(t, []bridge.BaseAnswer{answerAt("parent", "head1", row.before), answerAt("squash", "head1", row.after)})
			l := listingOf(t, r, in, e, 2, "ACME-2")
			if got := countsOf(l); got != row.want || !l.Complete || len(l.Merges) != row.want.listed {
				t.Fatalf("listing counts %+v, complete %t, merges %d; want %+v, complete", got, l.Complete, len(l.Merges), row.want)
			}
		})
	}
}

// (c) A qualified pair whose answers are not both read stays unjudged with its reason, and the list
// is not complete: no source of Git answers, a source that lacks an answer, and an error answer.
func TestAQualifiedPairWithoutItsAnswersIsUnjudgedAndTheListIncomplete(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		listing []bridge.BaseAnswer
		reason  string
	}{
		{"no source of answers", nil, listNoAnswer},
		{"an answers file without the listing", []bridge.BaseAnswer{}, listNoAnswer},
		{"the answer after the merge missing", []bridge.BaseAnswer{answerAt("parent", "head1", bridge.VerdictClean)}, listNoAnswer},
		{"an error answer", []bridge.BaseAnswer{answerAt("parent", "head1", bridge.VerdictError), answerAt("squash", "head1", bridge.VerdictChangeConflictsBase)}, listErrorAnswer},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in, e, _ := rivals(t)
			l := listingOf(t, listingRule(t, row.listing), in, e, 2, "ACME-2")
			if got := countsOf(l); got != (counts{considered: 1, qualified: 1, unjudged: 1}) || l.Complete {
				t.Fatalf("listing counts %+v, complete %t; want one qualified pair unjudged, not complete", got, l.Complete)
			}
			if want := []sim.ListingGap{{Reason: row.reason, Count: 1}}; !reflect.DeepEqual(l.Unjudged, want) {
				t.Errorf("unjudged %+v; want %+v", l.Unjudged, want)
			}
			if l.Asked != 2 || len(l.Merges) != 0 {
				t.Errorf("listing asked %d questions and listed %d merges; want 2 and none", l.Asked, len(l.Merges))
			}
		})
	}
}

// (d) A pair whose head the rule judge reads not ready, or whose merge does not rank below the head,
// is excluded and asks Git nothing, though the answers file would answer it.
func TestAPairOfAHeadNotReadyOrNotAboveIsExcludedAndAsksNothing(t *testing.T) {
	t.Parallel()
	conflicting := readyPull(1, "ACME-1")
	conflicting.Conflicting = true
	for _, row := range []struct {
		name   string
		in     bridge.SnapshotInput
		reason string
	}{
		{"a head GitHub answers conflicts with its base branch", ruleRepo(conflicting, readyPull(2, "ACME-2")), listNotReady},
		{"a head below the merge on the board", ruleRepo(readyPull(3, "ACME-3"), readyPull(2, "ACME-2")), listNotAbove},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := listingRule(t, []bridge.BaseAnswer{
				answerAt("parent", "head1", bridge.VerdictClean), answerAt("squash", "head1", bridge.VerdictChangeConflictsBase),
				answerAt("parent", "head3", bridge.VerdictClean), answerAt("squash", "head3", bridge.VerdictChangeConflictsBase),
			})
			l := listingOf(t, r, row.in, judgedBy(t, row.in, 0, nil), 2, "ACME-2")
			if got := countsOf(l); got != (counts{considered: 1, excluded: 1}) || !l.Complete {
				t.Fatalf("listing counts %+v, complete %t; want one pair excluded, complete", got, l.Complete)
			}
			if l.Asked != 0 || l.Distinct != 0 {
				t.Errorf("an excluded pair asked %d questions (%d distinct); want none", l.Asked, l.Distinct)
			}
			if want := []sim.ListingGap{{Reason: row.reason, Count: 1}}; !reflect.DeepEqual(l.ExcludedBy, want) {
				t.Errorf("excluded by %+v; want %+v", l.ExcludedBy, want)
			}
		})
	}
}

// (e) A head whose readiness or rank the facts leave open leaves the pair unjudged with the rule
// judge's own reason, never ready, never equal and never below: a head whose state was not read at
// it, and two issues at one board place, which only their creation times would order.
func TestAPairTheFactsLeaveOpenIsUnjudgedWithTheJudgesReason(t *testing.T) {
	t.Parallel()
	unread := readyPull(1, "ACME-1")
	unread.FactsHead = ""
	tied := ruleRepo(readyPull(1, "ACME-1"), readyPull(2, "ACME-2"))
	tied.Issues["ACME-2"] = rawIssue("ACME", "a", new(1), time.Time{})
	for _, row := range []struct {
		name   string
		in     bridge.SnapshotInput
		reason string
	}{
		{"a head whose state is not read", ruleRepo(unread, readyPull(2, "ACME-2")), gapState},
		{"two issues at one board place", tied, gapCreation},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := listingRule(t, []bridge.BaseAnswer{answerAt("parent", "head1", bridge.VerdictClean), answerAt("squash", "head1", bridge.VerdictChangeConflictsBase)})
			l := listingOf(t, r, row.in, judgedBy(t, row.in, 0, nil), 2, "ACME-2")
			if got := countsOf(l); got != (counts{considered: 1, unjudged: 1}) || l.Complete {
				t.Fatalf("listing counts %+v, complete %t; want one pair unjudged, not complete", got, l.Complete)
			}
			if want := []sim.ListingGap{{Reason: row.reason, Count: 1}}; !reflect.DeepEqual(l.Unjudged, want) || l.Asked != 0 {
				t.Errorf("unjudged %+v, %d asked; want %+v and none asked", l.Unjudged, l.Asked, want)
			}
		})
	}
}

// (f) The lister's questions are a family of their own: listing them changes no count of the
// entry-base questions the snapshot's judgement listed (judge), and they are counted apart, the
// distinct ones both families list counted as an overlap from either side.
func TestTheListingQuestionsAreCountedApartFromTheEntryBaseQuestions(t *testing.T) {
	t.Parallel()
	in, e, _ := rivals(t)
	r := listingRule(t, []bridge.BaseAnswer{answerAt("parent", "head1", bridge.VerdictClean), answerAt("squash", "head1", bridge.VerdictChangeConflictsBase)})
	r.judge(in, ruleNow, false)
	book := r.books["acme/rules"]
	listed := bridge.Question{Head: "head1", Protected: "head1"}
	// The entry-base family lists the listing question at the squash first.
	if err := book.count("squash", true, []bridge.Question{listed}, nil, false); err != nil {
		t.Fatal(err)
	}
	before := r.QuestionReports()[0]
	if r.err != nil || before.Asked < 2 {
		t.Fatalf("the snapshot's judgement listed %d entry-base questions, %v; want its own and the one counted", before.Asked, r.err)
	}
	l := listingOf(t, r, in, e, 2, "ACME-2")
	after := r.QuestionReports()[0]
	if l.Asked != 2 || l.Distinct != 2 || l.Overlap != 1 || l.Listed != 1 {
		t.Fatalf("listing %d asked, %d distinct, %d overlap, %d listed; want 2, 2, 1 and 1", l.Asked, l.Distinct, l.Overlap, l.Listed)
	}
	before.Listing, after.Listing = sim.ListingReport{}, sim.ListingReport{}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("the lister changed the entry-base counts: before %+v, after %+v", before, after)
	}
	// The entry-base family lists the listing question at the parent after the lister did.
	if err := book.count("parent", true, []bridge.Question{listed}, nil, false); err != nil {
		t.Fatal(err)
	}
	if got := r.QuestionReports()[0]; got.Listing.Overlap != 2 || got.Distinct != before.Distinct+1 || got.Listing.Distinct != 2 {
		t.Errorf("after the entry-base family listed the parent's question: overlap %d, entry-base distinct %d, listing distinct %d; want 2, %d and 2",
			got.Listing.Overlap, got.Distinct, got.Listing.Distinct, before.Distinct+1)
	}
}

// A recorded repository keeps the lister's distinct questions in its questions file's Listing, each
// base once, in the order first listed, apart from Bases.
func TestARecordedRepositoryKeepsTheListingQuestions(t *testing.T) {
	t.Parallel()
	in, e, _ := rivals(t)
	r := listingRule(t, nil)
	book := r.books["acme/rules"]
	book.file, book.bases = &bridge.QuestionFile{Repo: "acme/rules"}, map[string]int{}
	listingOf(t, r, in, e, 2, "ACME-2")
	listingOf(t, r, in, e, 2, "ACME-2")
	q := bridge.Question{Head: "head1", Protected: "head1"}
	want := []bridge.BaseQuestions{{Base: "parent", Questions: []bridge.Question{q}}, {Base: "squash", Questions: []bridge.Question{q}}}
	if file, held := r.Questions("acme/rules"); !held || !reflect.DeepEqual(file.Listing, want) || len(file.Bases) != 0 {
		t.Fatalf("the recorded questions hold Listing %+v and Bases %+v; want %+v and none", file.Listing, file.Bases, want)
	}
}

// (j) Not parallel: it lowers the bound on listed merges, which every listing reads. #3 of ACME-3
// merges after which #1 and #2, both ready and above it, no longer land: the second listed merge
// passes a bound of one and refuses the run, naming the bound, the repository and the moment, with
// exactly the bound kept.
func TestListedMergesPastTheirBoundRefuseTheRun(t *testing.T) {
	defer func(bound int) { listedBound = bound }(listedBound)
	listedBound = 1
	in := ruleRepo(readyPull(1, "ACME-1"), readyPull(2, "ACME-2"), readyPull(3, "ACME-3"))
	r := listingRule(t, []bridge.BaseAnswer{
		answerAt("parent", "head1", bridge.VerdictClean), answerAt("squash", "head1", bridge.VerdictChangeConflictsBase),
		answerAt("parent", "head2", bridge.VerdictClean), answerAt("squash", "head2", bridge.VerdictChangeConflictsBase),
	})
	r.list(newScene(ruleInput(in, judgedBy(t, in, 0, nil), nil)), mergeRecord(3, "ACME-3"), []sim.QueueEntry{mergeEntry(3, "ACME-3")}, ruleNow)
	for _, text := range []string{"listed merges reached their bound of 1", "acme/rules", momentText(ruleNow), "drops none"} {
		if r.err == nil || !strings.Contains(r.err.Error(), text) {
			t.Fatalf("listing past the bound: %v; want a refusal naming %q", r.err, text)
		}
	}
	if l := r.QuestionReports()[0].Listing; len(l.Merges) != 1 || l.Listed != 1 || l.Bound != 1 {
		t.Fatalf("kept %d listed merges (bound %d); want exactly the bound", len(l.Merges), l.Bound)
	}
}

// The real replay over rule-judge-rank.json, an answers file supplied: the record holds no state
// of a pull request at its head and no stack, so the rule judge reads none of 10, 11 and 20 ready
// at 30's entry, and its merge, by the squash commit b0000002 on b0000001, leaves each of the three
// pairs unjudged with the judge's own reason. Every pair is excluded or unjudged, none qualifies,
// no question of the listing is asked, and the list, empty, is not complete.
func TestARecordedWindowsMergeListLeavesEveryPairExcludedOrUnjudged(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "answers.json")
	full := func(d byte) string { return strings.Repeat(string(d), 40) }
	if err := bridge.WriteAnswerFile(path, bridge.AnswerFile{
		Repo: repository, Method: bridge.MethodVersion,
		Listing: []bridge.BaseAnswer{answerAt(full('a'), full('b'), bridge.VerdictClean)},
	}); err != nil {
		t.Fatal(err)
	}
	result, err := sim.Run(fixture(t, "rule-judge-rank"), sim.Options{
		Admission: "main", Merge: "recorded-window", Priority: "priority-first", Seed: 1, Answers: map[string]string{repository: path},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Questions) != 1 || result.RuleJudgement.Failure() != nil {
		t.Fatalf("questions %+v, rule judgement failure %v; want one repository and no break", result.Questions, result.RuleJudgement.Failure())
	}
	l := result.Questions[0].Listing
	got := countsOf(l)
	if got.considered != 3 || got.qualified != 0 || got.excluded+got.unjudged != got.considered || got.listed != 0 || len(l.Merges) != 0 {
		t.Fatalf("listing counts %+v; want three pairs, each excluded or unjudged, none qualified or listed", got)
	}
	if l.Complete || l.Asked != 0 {
		t.Fatalf("an empty list with unjudged pairs is complete %t, %d questions asked; want not complete and none asked", l.Complete, l.Asked)
	}
	judges := []string{gapNotInSnapshot, gapLink, gapIssue, gapBlockedBy, gapBlockedIssue, gapCreation, gapDefaultBranch, gapBaseBranch,
		gapHeadBranch, gapStack, gapStackRead, gapState, gapReviews, gapCarry, gapApprovalCheck, gapChecks, gapQueuePlace}
	for _, gap := range l.Unjudged {
		if !slices.Contains(judges, gap.Reason) {
			t.Errorf("a recorded window's pair is unjudged for %q, which is no reason of the rule judge", gap.Reason)
		}
	}
	if want := []sim.ListingGap{{Reason: gapState, Count: 3}}; !reflect.DeepEqual(l.Unjudged, want) {
		t.Errorf("unjudged %+v; want %+v", l.Unjudged, want)
	}
}

// The lister reads each merge from the record, from the rivals scenario, where #2's merge after
// which #1 no longer lands is listed, each row changing one fact:
//
//   - a stay that did not merge makes no pair;
//   - a merge with no merge commit leaves its pair unjudged, and a stay's merge commit stands in
//     for the pull request's;
//   - the parent is the commit before the squash among the base commits of the merge's base
//     branch: a commit of another branch between them is skipped, and none before the squash, a
//     squash on another branch, an untimed squash or parent, and a squash the record names as
//     another pull request's merge leave the parent unread;
//   - a recorded Git gap on the head covers both questions;
//   - a stay already in the queue at the replay's first moment, or an entry the run read at another
//     moment than its recorded one, leaves every pair of the merge unjudged;
//   - a head the record shows merged at or before the merge is excluded, one merged after it is not,
//     and one merged while the merge's own time is not recorded is unjudged.
func TestTheListerReadsTheRecordOfEachMerge(t *testing.T) {
	t.Parallel()
	listed := counts{considered: 1, qualified: 1, answered: 1, clean: 1, listed: 1}
	unread := counts{considered: 1, qualified: 1, unjudged: 1}
	open := counts{considered: 1, unjudged: 1}
	headMerged := func(at time.Time) func(*window.Repository, *sim.QueueEntry, *Rule) {
		return func(record *window.Repository, _ *sim.QueueEntry, _ *Rule) {
			record.PullRequests = append(record.PullRequests, window.PullRequest{Number: 1, Issue: "ACME-1", Base: "main", Merged: at, MergeCommit: "own1"})
		}
	}
	for _, row := range []struct {
		name             string
		change           func(*window.Repository, *sim.QueueEntry, *Rule)
		want             counts
		unjudged, reason string
	}{
		{"as recorded", func(*window.Repository, *sim.QueueEntry, *Rule) {}, listed, "", ""},
		{"a stay that did not merge", func(_ *window.Repository, entry *sim.QueueEntry, _ *Rule) { entry.RecordedMerged = false }, counts{}, "", ""},
		{"no merge commit", func(record *window.Repository, _ *sim.QueueEntry, _ *Rule) {
			record.PullRequests[0].MergeCommit, record.PullRequests[0].QueueStays[0].MergeCommit = "", ""
		}, unread, listNoSquash, ""},
		{"the stay's merge commit where the pull request names none", func(record *window.Repository, _ *sim.QueueEntry, _ *Rule) {
			record.PullRequests[0].MergeCommit = ""
		}, listed, "", ""},
		{"a commit of another branch before the squash", func(record *window.Repository, _ *sim.QueueEntry, _ *Rule) {
			record.BaseCommits = slices.Insert(record.BaseCommits, 2, window.BaseCommit{SHA: "release1", At: ruleNow, Branch: "release"})
		}, listed, "", ""},
		{"no commit before the squash", func(record *window.Repository, _ *sim.QueueEntry, _ *Rule) {
			record.BaseCommits = record.BaseCommits[2:]
		}, unread, listNoParent, ""},
		{"the squash on another branch", func(record *window.Repository, _ *sim.QueueEntry, _ *Rule) {
			record.BaseCommits[2].Branch = "release"
		}, unread, listNoParent, ""},
		{"an untimed squash", func(record *window.Repository, _ *sim.QueueEntry, _ *Rule) { record.BaseCommits[2].At = time.Time{} }, unread, listNoParent, ""},
		{"an untimed parent", func(record *window.Repository, _ *sim.QueueEntry, _ *Rule) { record.BaseCommits[1].At = time.Time{} }, unread, listNoParent, ""},
		{"a squash the record names another pull request's merge", func(record *window.Repository, _ *sim.QueueEntry, _ *Rule) {
			record.BaseCommits[2].PR = 9
		}, unread, listNoParent, ""},
		{"a recorded Git gap on the head", func(_ *window.Repository, _ *sim.QueueEntry, r *Rule) {
			r.gaps = map[string]*gaps{"acme/rules": {commits: map[string]bool{"head1": true}}}
		}, unread, listCovered, ""},
		{"a stay standing before the replay's first moment", func(_ *window.Repository, entry *sim.QueueEntry, r *Rule) {
			r.from, entry.RecordedEntered = ruleNow, ruleNow.Add(-time.Hour)
		}, open, listBeforeReplay, ""},
		{"an entry the run read at another moment than its recorded one", func(_ *window.Repository, entry *sim.QueueEntry, _ *Rule) {
			entry.RecordedEntered = ruleNow.Add(-time.Minute)
		}, open, listMovedEntry, ""},
		{"a head merged before the merge", headMerged(ruleNow.Add(30 * time.Minute)), counts{considered: 1, excluded: 1}, "", listHeadMerged},
		{"a head merged at the merge", headMerged(ruleNow.Add(time.Hour)), counts{considered: 1, excluded: 1}, "", listHeadMerged},
		{"a head merged after the merge", headMerged(ruleNow.Add(2 * time.Hour)), listed, "", ""},
		{"a head merged while the merge's time is not recorded", func(record *window.Repository, entry *sim.QueueEntry, r *Rule) {
			record.PullRequests[0].Merged, record.PullRequests[0].QueueStays[0].Exited = time.Time{}, time.Time{}
			headMerged(ruleNow)(record, entry, r)
		}, open, listNoMergeTime, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in, e, _ := rivals(t)
			r := listingRule(t, []bridge.BaseAnswer{answerAt("parent", "head1", bridge.VerdictClean), answerAt("squash", "head1", bridge.VerdictChangeConflictsBase)})
			record, entry := mergeRecord(2, "ACME-2"), mergeEntry(2, "ACME-2")
			row.change(record, &entry, r)
			l := listingWith(t, r, in, e, record, entry)
			if got := countsOf(l); got != row.want || l.Complete != (row.unjudged == "") {
				t.Fatalf("listing counts %+v, complete %t; want %+v, complete %t", got, l.Complete, row.want, row.unjudged == "")
			}
			wantUnjudged, wantExcluded := []sim.ListingGap{}, []sim.ListingGap{}
			if row.unjudged != "" {
				wantUnjudged = []sim.ListingGap{{Reason: row.unjudged, Count: 1}}
			}
			if row.reason != "" {
				wantExcluded = []sim.ListingGap{{Reason: row.reason, Count: 1}}
			}
			if !reflect.DeepEqual(l.Unjudged, wantUnjudged) || !reflect.DeepEqual(l.ExcludedBy, wantExcluded) {
				t.Errorf("unjudged %+v, excluded by %+v; want %+v and %+v", l.Unjudged, l.ExcludedBy, wantUnjudged, wantExcluded)
			}
			if row.want.listed == 1 && (l.Merges[0].Parent != "parent" || l.Merges[0].Squash != "squash" || l.Merges[0].Merged != momentText(ruleNow.Add(time.Hour))) {
				t.Errorf("listed merge %+v; want the squash on its parent, merged an hour after its entry", l.Merges[0])
			}
		})
	}
}

// A qualified pair whose head is not read, a queued #1 at no head, stays unjudged.
func TestAPairWhoseHeadIsNotReadIsUnjudged(t *testing.T) {
	t.Parallel()
	held := queuedPull(1, "ACME-1")
	moveHead(&held, "")
	held.QueueHead = ""
	in := ruleRepo(held, readyPull(2, "ACME-2"))
	l := listingOf(t, listingRule(t, []bridge.BaseAnswer{}), in, bridge.Evaluation{}, 2, "ACME-2")
	if got := countsOf(l); got != (counts{considered: 1, qualified: 1, unjudged: 1}) || l.Asked != 0 {
		t.Fatalf("listing counts %+v, %d asked; want one qualified pair unjudged, none asked", got, l.Asked)
	}
	if want := []sim.ListingGap{{Reason: listNoHead, Count: 1}}; !reflect.DeepEqual(l.Unjudged, want) {
		t.Errorf("unjudged %+v; want %+v", l.Unjudged, want)
	}
}

// A captured clone answers the listing questions through the executor the entry-base questions
// use: #1 at protected, ready and above #2 at clean, lands on base, the parent of #2's squash
// commit conflicting, and not on conflicting, which edits the file protected edits. The merge is
// listed, and listing it again asks nothing more: the memo holds the two answers alone.
func TestTheListerAsksTheListingQuestionsOfACapturedClone(t *testing.T) {
	t.Parallel()
	source, base, protected, conflicting, clean := capturedRepo(t)
	r := &Rule{books: map[string]*questionBook{repository: newQuestionBook()}}
	if err := r.ConfigureGitDirs(map[string]string{repository: source}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	}()
	held, merging := readyPull(1, "ACME-1"), readyPull(2, "ACME-2")
	moveHead(&held, protected)
	moveHead(&merging, clean)
	in := ruleRepo(held, merging)
	in.Repo = repository
	record := mergeRecord(2, "ACME-2")
	onCommits(record, base, conflicting)
	for range 2 {
		r.list(newScene(ruleInput(in, bridge.Evaluation{}, nil)), record, []sim.QueueEntry{mergeEntry(2, "ACME-2")}, ruleNow)
		if r.err != nil {
			t.Fatal(r.err)
		}
	}
	l := r.QuestionReports()[0].Listing
	if got := countsOf(l); got != (counts{considered: 2, qualified: 2, answered: 2, clean: 2, listed: 2}) {
		t.Fatalf("listing counts %+v; want the merge listed at each of the two steps", got)
	}
	if m := l.Merges[0]; m.Parent != base || m.Squash != conflicting || m.HeadSHA != protected {
		t.Errorf("listed merge %+v; want protected's head on base before conflicting", m)
	}
	if l.Asked != 4 || l.Distinct != 2 || len(r.readers[repository].conflicts) != 2 {
		t.Errorf("%d listing questions asked, %d distinct, %d answers held; want 4, 2 and 2", l.Asked, l.Distinct, len(r.readers[repository].conflicts))
	}
}

// Not parallel: it lowers the bound on a questions file's entries, which every recorded book reads.
// A recorded repository keeps at most one file's entries of every family together: two entry-base
// questions fill a bound of two, and a listing question past it refuses the run, naming the bound.
func TestARecordedQuestionsFileHoldsAtMostOneFilesEntries(t *testing.T) {
	defer func(bound int) { fileBound = bound }(fileBound)
	fileBound = 2
	book := newQuestionBook()
	book.file, book.bases = &bridge.QuestionFile{Repo: "acme/rules"}, map[string]int{}
	if err := book.count("base0", true, []bridge.Question{{Head: "head1", Protected: "head2"}, {Head: "head2", Protected: "head1"}}, nil, false); err != nil {
		t.Fatalf("two questions, a whole file at the bound, were refused: %v", err)
	}
	err := book.countListing("parent", bridge.Question{Head: "head1", Protected: "head1"})
	for _, text := range []string{"at most 2 questions of every family together", "acme/rules", "the most one file holds"} {
		if err == nil || !strings.Contains(err.Error(), text) {
			t.Fatalf("a question past the file's bound: %v; want a refusal naming %q", err, text)
		}
	}
	if len(book.file.Listing) != 0 {
		t.Errorf("the refused question was kept: %+v", book.file.Listing)
	}
}

// Not parallel: it lowers the bound on distinct questions, which every book reads. Past it the
// entry-base family's distinct set stops growing, so a listing question it lists too may count as
// no overlap: the overlap is then reported as a lower bound, and only then.
func TestTheOverlapOfACappedCountIsALowerBound(t *testing.T) {
	defer func(bound int) { distinctBound = bound }(distinctBound)
	distinctBound = 1
	listed := bridge.Question{Head: "head1", Protected: "head1"}
	capped := newQuestionBook()
	if err := capped.count("parent", true, []bridge.Question{{Head: "head2", Protected: "head1"}, listed}, nil, false); err != nil {
		t.Fatal(err)
	}
	if err := capped.countListing("parent", listed); err != nil {
		t.Fatal(err)
	}
	if l := capped.listing.report(capped.conflictsCapped); l.Overlap != 0 || !l.OverlapCapped {
		t.Errorf("a capped entry-base count reports overlap %d, capped %t; want 0, a lower bound", l.Overlap, l.OverlapCapped)
	}
	whole := newQuestionBook()
	if err := whole.count("parent", true, []bridge.Question{listed}, nil, false); err != nil {
		t.Fatal(err)
	}
	if err := whole.countListing("parent", listed); err != nil {
		t.Fatal(err)
	}
	if l := whole.listing.report(whole.conflictsCapped); l.Overlap != 1 || l.OverlapCapped {
		t.Errorf("uncapped counts report overlap %d, capped %t; want 1, exact", l.Overlap, l.OverlapCapped)
	}
}

func TestListedRanksHidePrivateAndUnknownVisibility(t *testing.T) {
	t.Parallel()
	for _, private := range []*bool{new(true), nil} {
		in := ruleRepo(readyPull(1, "ACME-1"), readyPull(2, "ACME-2"))
		issue := in.Issues["ACME-1"]
		issue.Private = private
		in.Issues["ACME-1"] = issue
		issue = in.Issues["ACME-2"]
		issue.Private = private
		in.Issues["ACME-2"] = issue
		s := newScene(ruleInput(in, bridge.Evaluation{}, nil))
		ranks, gap := s.issueRanks(oneRank, 1)
		if gap != "" {
			t.Fatal(gap)
		}
		if got := listedRanks(ranks); !reflect.DeepEqual(got, []sim.ListedRank{{Issue: "an issue of a private project"}}) {
			t.Fatalf("private rank metadata was exposed: %+v", got)
		}
		listed := s.listedMerge(bridge.Evaluation{}, sim.QueueEntry{PullRequest: 2, Issue: "ACME-2"},
			1, ruleNow, ruleNow.Add(time.Hour), "squash", "parent")
		if listed.MergeIssue != "" || strings.Contains(fmt.Sprintf("%+v", listed), "ACME-") {
			t.Fatalf("private issue details were exposed: %+v", listed)
		}
	}
}
