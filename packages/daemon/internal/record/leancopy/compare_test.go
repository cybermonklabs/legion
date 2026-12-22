package leancopy

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func requireLean(tb testing.TB) {
	tb.Helper()
	if !leanlink.Available {
		tb.Skip("built without the tags leancopy and cgo: no Lean copy is linked")
	}
}

// closeWaitOf is a Go judge the comparison holds to the close's Lean judge (Rules.closeWaitOf):
// record.CloseWaitOf, or a planted fault of it.
type closeWaitOf func(record.CloseFacts) record.CloseWait

// compareWithLean has the Lean judge judge f, and returns an error that names both answers where
// the Lean wait or its done differs from judge's.
func compareWithLean(judge closeWaitOf, f record.CloseFacts) (record.CloseWait, error) {
	facts := EncodeFacts(f)
	want := judge(f)
	var w leancodec.Writer
	PutWait(&w, want)
	got, err := Judge.RoundTrip(JudgeWait, facts)
	if err != nil {
		return want, err
	}
	if !bytes.Equal(got, w.Bytes()) {
		wait, err := DecodeWait(got)
		return want, fmt.Errorf("the Lean wait is %+v (%v), Go's is %+v, of the facts %+v", wait, err, want, FactsOf(f))
	}
	done, err := Judge.RoundTrip(JudgeDone, facts)
	if err != nil {
		return want, err
	}
	if lean, err := DecodeDone(done); err != nil || lean != want.Done() {
		return want, fmt.Errorf("the Lean done is %v (%v), Go's is %v, of the facts %+v", lean, err, want.Done(), FactsOf(f))
	}
	return want, nil
}

// closeCase is a named fact the comparison judges beside the generated ones, with the Go answer
// that makes it the case it names.
type closeCase struct {
	name  string
	facts record.CloseFacts
	is    func(record.CloseWait) bool
}

var (
	caseEntered = time.Unix(100, 0)
	caseReadAt  = time.Unix(200, 0)
	caseMerge   = record.Merge{Number: 7, Head: "h7", SHA: "m7", Base: "main", Repo: "o/r", MergedAt: time.Unix(50, 0)}
	caseYes     = dispatch.PassStands{Answer: dispatch.PassStandsYes, Results: []string{"r1"}, Commit: "m7"}
	caseBranch  = dispatch.CheckBasis{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: "m7"}
)

func caseCheck(id, when string, stands dispatch.PassStands, bases ...dispatch.CheckBasis) dispatch.CheckBlock {
	return dispatch.CheckBlock{BlockID: id, When: when, ComparedWith: bases, PassStands: stands}
}

// caseFacts is an issue merged as m7 into main of o/r, entered in generation 3, read after its entry
// in that generation with the answer a.
func caseFacts(a record.CheckReadAnswer, change func(*record.CloseFacts)) record.CloseFacts {
	f := record.CloseFacts{Repo: "o/r", Merge: caseMerge, Entered: caseEntered, EnteredGeneration: 3, Generation: 3,
		Read: &record.CheckRead{Issue: "LEG-1", Generation: 3, ReadAt: caseReadAt, Answer: marshal(a)}}
	if change != nil {
		change(&f)
	}
	return f
}

func caseAnswer(checks ...dispatch.CheckBlock) record.CheckReadAnswer {
	return record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: "LEG-1", Checks: checks}}
}

func done(w record.CloseWait) bool { return w.Done() }

func unread(w record.CloseWait) bool { return w.Unread && !w.Done() }

func listed(state record.CheckState) func(record.CloseWait) bool {
	return func(w record.CloseWait) bool {
		return slices.ContainsFunc(w.Checks, func(c record.CheckWait) bool { return c.State == state })
	}
}

func closeCases() []closeCase {
	afterPass := caseCheck("c1", dispatch.CheckAfterMerge, caseYes, caseBranch)
	closed := time.Unix(300, 0)
	recorded := record.ProductionCheck{Number: 7, MergeSHA: "m7", ClosedAt: &closed, Outcome: record.CheckRecorded, Generation: 3}
	approved := []dispatch.DocumentBlock{{ID: "c1", Type: record.CheckBlockType, Attributes: map[string]string{"when": "after_merge"}, Text: "t"}}
	subjectAt := func(commit string, merged bool, answer, reason string) dispatch.PassStandsSubject {
		return dispatch.PassStandsSubject{Basis: dispatch.CheckBasis{Kind: dispatch.CheckBasisPullRequest, Commit: commit, Merged: merged},
			Answer: answer, Reason: reason, Results: []string{"r9"}}
	}
	return []closeCase{
		{"no read", caseFacts(caseAnswer(), func(f *record.CloseFacts) { f.Read = nil }), unread},
		{"failed read", caseFacts(caseAnswer(), func(f *record.CloseFacts) { f.Read.Failure = "timeout" }), unread},
		{"read before the entry", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) { f.Read.ReadAt = time.Unix(99, 0) }), unread},
		{"read at the entry", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) { f.Read.ReadAt = caseEntered }), unread},
		{"empty answer", caseFacts(caseAnswer(), func(f *record.CloseFacts) { f.Read.Answer = nil }), unread},
		{"undecodable answer", caseFacts(caseAnswer(), func(f *record.CloseFacts) { f.Read.Answer = []byte("{") }), unread},
		{"null answer", caseFacts(caseAnswer(), func(f *record.CloseFacts) { f.Read.Answer = []byte("null") }), unread},
		{"no entry", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) { f.Entered, f.EnteredGeneration = time.Time{}, 0 }), unread},
		{"entry of another generation", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) { f.EnteredGeneration = 2 }), unread},
		{"read of another generation", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) { f.Read.Generation = 2 }), unread},
		{"after_merge pass", caseFacts(caseAnswer(afterPass), nil), done},
		{"after_merge fail", caseFacts(caseAnswer(caseCheck("c1", dispatch.CheckAfterMerge,
			dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonFail, Results: []string{"r2", "r3"}, Commit: "m7"},
			caseBranch)), nil), listed(record.CheckStateFail)},
		{"after_merge unknown", caseFacts(caseAnswer(caseCheck("c1", dispatch.CheckAfterMerge,
			dispatch.PassStands{Answer: dispatch.PassStandsUnknown, Reason: dispatch.PassStandsReasonNotPlaced}, caseBranch)), nil),
			listed(record.CheckStateUnknown)},
		{"live check without a deploy", caseFacts(caseAnswer(caseCheck("c1", dispatch.CheckAfterMerge,
			dispatch.PassStands{Answer: dispatch.PassStandsUnknown, Reason: dispatch.PassStandsReasonNoDeploy}, caseBranch)), nil),
			listed(record.CheckStateNoResult)},
		{"after_merge basis of another merge", caseFacts(caseAnswer(caseCheck("c1", dispatch.CheckAfterMerge, caseYes,
			dispatch.CheckBasis{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: "m6"})), nil), unread},
		{"after_merge merge bound by ancestry", caseFacts(record.CheckReadAnswer{
			Results: dispatch.IssueResults{Checks: []dispatch.CheckBlock{caseCheck("c1", dispatch.CheckAfterMerge, caseYes,
				dispatch.CheckBasis{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: "m8"})}},
			MergeAncestry: []record.MergeAncestry{{Repo: "O/R", Base: "main", RecordedMerge: "M7", BasisMerge: "m8"}}}, nil), done},
		{"after_merge basis commit in another case", caseFacts(caseAnswer(caseCheck("c1", dispatch.CheckAfterMerge, caseYes,
			dispatch.CheckBasis{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: "M7"})), nil), done},
		{"default_branch on the merge's base", caseFacts(caseAnswer(caseCheck("c1", dispatch.CheckDefaultBranch, caseYes, caseBranch)), nil), done},
		{"default_branch off the merge's base", caseFacts(caseAnswer(caseCheck("c1", dispatch.CheckDefaultBranch,
			dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult},
			dispatch.CheckBasis{Kind: dispatch.CheckBasisBranch, Branch: "trunk"})), func(f *record.CloseFacts) { f.Merge.Base = "integration" }),
			listed(record.CheckStateNoResult)},
		{"before_merge subject at the head", caseFacts(caseAnswer(caseCheck("c1", dispatch.CheckBeforeMerge,
			dispatch.PassStands{Answer: dispatch.PassStandsNo, Subjects: []dispatch.PassStandsSubject{
				subjectAt("h6", false, dispatch.PassStandsNo, dispatch.PassStandsReasonFail), subjectAt("H7", true, dispatch.PassStandsYes, "")}})), nil), done},
		{"before_merge subject's fail", caseFacts(caseAnswer(caseCheck("c1", dispatch.CheckBeforeMerge,
			dispatch.PassStands{Answer: dispatch.PassStandsNo, Subjects: []dispatch.PassStandsSubject{
				subjectAt("h7", true, dispatch.PassStandsNo, dispatch.PassStandsReasonFail)}})), nil), listed(record.CheckStateFail)},
		{"before_merge not yet due", caseFacts(caseAnswer(caseCheck("c1", dispatch.CheckBeforeMerge,
			dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNotYetDue})), nil), listed(record.CheckStateUnknown)},
		{"before_merge on branches still open", caseFacts(caseAnswer(func() dispatch.CheckBlock {
			c := caseCheck("c1", dispatch.CheckBeforeMerge, dispatch.PassStands{Answer: dispatch.PassStandsYes,
				Subjects: []dispatch.PassStandsSubject{subjectAt("h9", false, dispatch.PassStandsYes, "")}})
			c.Branches = []string{"feat"}
			return c
		}()), nil), unread},
		{"before_merge on branches, all merged", caseFacts(caseAnswer(func() dispatch.CheckBlock {
			c := caseCheck("c1", dispatch.CheckBeforeMerge, dispatch.PassStands{Answer: dispatch.PassStandsNo,
				Subjects: []dispatch.PassStandsSubject{subjectAt("h9", true, dispatch.PassStandsYes, "")}})
			c.Branches = []string{"feat"}
			return c
		}()), nil), done},
		{"before_merge read at the merge's head", caseFacts(record.CheckReadAnswer{
			Results: dispatch.IssueResults{Checks: []dispatch.CheckBlock{caseCheck("c1", dispatch.CheckBeforeMerge,
				dispatch.PassStands{Answer: dispatch.PassStandsNo, Subjects: []dispatch.PassStandsSubject{subjectAt("h8", false, dispatch.PassStandsYes, "")}})}},
			AtMergeHead: &dispatch.IssueResults{Checks: []dispatch.CheckBlock{caseCheck("c1", dispatch.CheckBeforeMerge, caseYes,
				dispatch.CheckBasis{Kind: dispatch.CheckBasisNamed, Commit: "h7"})}}}, nil), done},
		{"before_merge with no read at the head", caseFacts(caseAnswer(caseCheck("c1", dispatch.CheckBeforeMerge,
			dispatch.PassStands{Answer: dispatch.PassStandsNo, Subjects: []dispatch.PassStandsSubject{subjectAt("h8", false, dispatch.PassStandsYes, "")}})), nil), unread},
		{"scoped check of another repository's newest merge", caseFacts(caseAnswer(func() dispatch.CheckBlock {
			c := caseCheck("c1", dispatch.CheckAfterMerge, caseYes, dispatch.CheckBasis{Kind: dispatch.CheckBasisBranch, Repo: "x/y", Branch: "main", MergeCommit: "x2"})
			c.CIRepo = " X/Y.git "
			return c
		}()), func(f *record.CloseFacts) {
			f.Merges = []record.Merge{{Number: 3, SHA: "x1", Base: "main", Repo: "x/y", MergedAt: time.Unix(10, 0)},
				{Number: 4, SHA: "x2", Base: "main", Repo: "x/y", MergedAt: time.Unix(20, 0)}}
		}), done},
		{"scoped check of an unparsable repository", caseFacts(caseAnswer(func() dispatch.CheckBlock {
			c := afterPass
			c.CIRepo = "not a repository"
			return c
		}()), nil), unread},
		{"scoped check through a rename", caseFacts(caseAnswer(func() dispatch.CheckBlock {
			c := afterPass
			c.CIRepo = "n/r"
			return c
		}()), func(f *record.CloseFacts) { f.Renames = ghrepo.MustRenames(ghrepo.MustRename("o/r", "n/r")) }), done},
		{"kelvin sign folds to k", caseFacts(caseAnswer(caseCheck("c1", dispatch.CheckAfterMerge, caseYes,
			dispatch.CheckBasis{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: "\u212A7"})), func(f *record.CloseFacts) { f.Merge.SHA = "k7" }), done},
		{"approved check reworded", caseFacts(record.CheckReadAnswer{Results: dispatch.IssueResults{Checks: []dispatch.CheckBlock{afterPass}},
			Approval: &record.CheckApproval{Version: 2, Approved: approved, Current: []dispatch.DocumentBlock{{ID: "c1", Type: record.CheckBlockType,
				Attributes: map[string]string{"when": "after_merge"}, Text: "t, reworded"}}}}, nil),
			func(w record.CloseWait) bool { return w.Unapproved }},
		{"approved check removed", caseFacts(record.CheckReadAnswer{Results: dispatch.IssueResults{Checks: []dispatch.CheckBlock{afterPass}},
			Approval: &record.CheckApproval{Version: 2, Approved: approved}}, nil), func(w record.CloseWait) bool { return w.Unapproved }},
		{"approved check gained a program", caseFacts(record.CheckReadAnswer{Results: dispatch.IssueResults{Checks: []dispatch.CheckBlock{afterPass}},
			Approval: &record.CheckApproval{Version: 2, Approved: approved, Current: []dispatch.DocumentBlock{{ID: "c1", Type: record.CheckBlockType,
				Attributes: map[string]string{"when": "after_merge", "program": "p"}, Text: "t"}}}}, nil), done},
		{"production check recorded", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) {
			f.ProductionOn, f.Production = true, []record.ProductionCheck{recorded}
		}), done},
		{"production check open", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) {
			open := recorded
			open.ClosedAt = nil
			f.ProductionOn, f.Production = true, []record.ProductionCheck{recorded, open}
		}), func(w record.CloseWait) bool { return w.Production == record.ProductionOpen }},
		{"production check of an earlier generation", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) {
			earlier := recorded
			earlier.Generation = 2
			f.ProductionOn, f.Production = true, []record.ProductionCheck{earlier}
		}), func(w record.CloseWait) bool { return w.Production == record.ProductionOpening }},
		{"production awaiting the next change", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) {
			f.ProductionOn, f.OpenChange = true, true
		}), func(w record.CloseWait) bool { return w.Production == record.ProductionAwaitingChange }},
		{"open defect and request", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) {
			withdrawn := time.Unix(150, 0)
			f.Defects = []record.Defect{{ID: 1, Kind: record.DefectKindDefect}, {ID: 2, Kind: record.DefectKindRequest},
				{ID: 3, Kind: record.DefectKindCheck}, {ID: 4, Kind: record.DefectKindDefect, WithdrawnAt: &withdrawn}}
		}), func(w record.CloseWait) bool {
			return slices.Equal(w.Defects, []string{"1", "3"}) && slices.Equal(w.Requests, []string{"2"})
		}},
		{"open check reason of a passing check", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) {
			f.Defects = []record.Defect{{ID: 3, Kind: record.DefectKindCheck, Check: "c1"}}
		}), done},
		{"open check reason of a check the answer does not list", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) {
			f.Defects = []record.Defect{{ID: 3, Kind: record.DefectKindCheck, Check: "c9"}}
		}), func(w record.CloseWait) bool { return slices.Equal(w.Defects, []string{"3"}) }},
		{"an approved version removed the failed check", caseFacts(record.CheckReadAnswer{
			Approval: &record.CheckApproval{Version: 2}}, func(f *record.CloseFacts) {
			f.Defects = []record.Defect{{ID: 3, Kind: record.DefectKindCheck, Check: "c9"}}
		}), done},
		{"an approved removal answers the reason even with an obsolete failing result", caseFacts(record.CheckReadAnswer{
			Results: caseAnswer(caseCheck("c9", dispatch.CheckAfterMerge,
				dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonFail}, caseBranch)).Results,
			Approval: &record.CheckApproval{Version: 2}}, func(f *record.CloseFacts) {
			f.Defects = []record.Defect{{ID: 3, Kind: record.DefectKindCheck, Check: "c9"}}
		}), func(w record.CloseWait) bool { return len(w.Defects) == 0 && len(w.Checks) == 1 }},
		{"the approved version still requires an omitted failed check", caseFacts(record.CheckReadAnswer{
			Approval: &record.CheckApproval{Version: 2, Approved: approved, Current: approved}}, func(f *record.CloseFacts) {
			f.Defects = []record.Defect{{ID: 3, Kind: record.DefectKindCheck, Check: "c1"}}
		}), func(w record.CloseWait) bool { return !w.Done() && slices.Equal(w.Defects, []string{"3"}) }},
		{"open production reason while production checking is off", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) {
			f.Defects = []record.Defect{{ID: 4, Kind: record.DefectKindProduction}}
		}), func(w record.CloseWait) bool { return slices.Equal(w.Defects, []string{"4"}) }},
		{"open production reason answered by the production check", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) {
			f.ProductionOn, f.Production = true, []record.ProductionCheck{recorded}
			f.Defects = []record.Defect{{ID: 4, Kind: record.DefectKindProduction}}
		}), done},
		{"approved check the answer does not list", caseFacts(record.CheckReadAnswer{
			Approval: &record.CheckApproval{Version: 2, Approved: approved, Current: approved}}, nil),
			func(w record.CloseWait) bool {
				return slices.Equal(w.Unlisted, []string{"c1"}) && slices.Equal(w.Tell, []string{"c1"}) && slices.Equal(w.Told, []string{"c1"})
			}},
		{"approved check the answer does not list, told before", caseFacts(record.CheckReadAnswer{
			Approval: &record.CheckApproval{Version: 2, Approved: approved, Current: approved}}, func(f *record.CloseFacts) { f.Told = []string{"c1"} }),
			func(w record.CloseWait) bool {
				return slices.Equal(w.Unlisted, []string{"c1"}) && len(w.Tell) == 0 && slices.Equal(w.Told, []string{"c1"})
			}},
		{"assessment no corrective merge replaced", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) {
			f.ProductionOn = true
			f.Production = []record.ProductionCheck{recorded, {Repo: "o/r", Number: 7, MergeSHA: "m7", Generation: 3, RelookSeq: 1}}
		}), func(w record.CloseWait) bool { return w.Production == record.ProductionOpen }},
		{"assessment a corrective merge replaced", caseFacts(caseAnswer(caseCheck("c1", dispatch.CheckAfterMerge,
			dispatch.PassStands{Answer: dispatch.PassStandsYes, Results: []string{"r1"}, Commit: "m8"},
			dispatch.CheckBasis{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: "m8"})), func(f *record.CloseFacts) {
			f.Merge = record.Merge{Number: 8, Head: "h8", SHA: "m8", Base: "main", Repo: "o/r", MergedAt: time.Unix(60, 0)}
			f.NextChangeFollows, f.NextChangeFollowsRepo = 7, "O/R"
			f.ProductionOn = true
			f.Production = []record.ProductionCheck{{Repo: "o/r", Number: 8, MergeSHA: "m8", ClosedAt: &closed, Outcome: record.CheckRecorded, Generation: 3},
				{Repo: "o/r", Number: 7, MergeSHA: "m7", Generation: 3, RelookSeq: 1}}
		}), done},
		{"production uses the carrier and replaces the previous assessment", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) {
			f.Carried = record.Merge{Number: 8, Head: "h8", SHA: "m8", Base: "main", Repo: "o/r", MergedAt: time.Unix(60, 0)}
			f.NextChangeFollows, f.NextChangeFollowsRepo = 7, "o/r"
			f.ProductionOn = true
			f.Production = []record.ProductionCheck{
				{Repo: "o/r", Number: 8, MergeSHA: "m8", ClosedAt: &closed, Outcome: record.CheckRecorded, Generation: 3},
				{Repo: "o/r", Number: 7, MergeSHA: "m7", Generation: 3, RelookSeq: 1},
			}
		}), done},
		{"production keeps the original merge when the carrier has no pull request", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) {
			f.Carried = record.Merge{SHA: "not-a-merged-pull-request"}
			f.ProductionOn = true
			f.Production = []record.ProductionCheck{recorded}
		}), done},
		{"uncarried pull request holds the close", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) {
			f.PullRequests = []record.HeldPullRequest{{Repo: "o/r", Number: 7, Hold: record.PullRequestHoldUncarried}}
		}), func(w record.CloseWait) bool {
			return !w.Done() && slices.Equal(w.PullRequests, []record.HeldPullRequest{{Repo: "o/r", Number: 7, Hold: record.PullRequestHoldUncarried}})
		}},
		{"beneath, children, pull requests and an open change", caseFacts(caseAnswer(afterPass), func(f *record.CloseFacts) {
			f.Beneath, f.OpenChildren, f.OpenChange = []string{"LEG-2"}, []string{"LEG-3"}, true
			f.PullRequests = []record.HeldPullRequest{{Repo: "o/r", Number: 9, Hold: record.PullRequestHoldUnread}}
		}), func(w record.CloseWait) bool {
			return len(w.Beneath) == 1 && len(w.OpenChildren) == 1 && len(w.PullRequests) == 1 && w.OpenChange
		}},
	}
}

func marshal(a record.CheckReadAnswer) []byte {
	b, err := json.Marshal(a)
	if err != nil {
		panic(err)
	}
	return b
}

const genSeedBase, genSeedCount = 6532, 20000

type genSeedPlan struct {
	base     uint64
	count    int
	duration time.Duration
	fixed    bool
	plant    bool
}

// seedPlan is the fixed seeds, or the ones LEANCOPY_SEED, LEANCOPY_COUNT and LEANCOPY_DURATION name:
// cores.bzl's fixed-seed test sets a base and a count, and its fresh-seed run target a base from its
// run's clock and a time to run for (a count, where one is given, reproduces such a run). A run
// compares a count of seeds or runs for a time, so LEANCOPY_COUNT and LEANCOPY_DURATION together are
// an error, as is a duration of zero or less: zero would read as no duration, and a negative one
// would never end the run.
// LEANCOMPARE_PLANT=1 compares the first seed against plantedCloseWaitOf, so a run that plants it
// must report that seed.
func seedPlan() (genSeedPlan, error) {
	plant := os.Getenv("LEANCOMPARE_PLANT") == "1"
	plan := genSeedPlan{base: genSeedBase, count: genSeedCount, fixed: !plant, plant: plant}
	if v := os.Getenv("LEANCOPY_SEED"); v != "" {
		base, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return plan, fmt.Errorf("LEANCOPY_SEED: %w", err)
		}
		plan.base, plan.fixed = base, false
	}
	if v := os.Getenv("LEANCOPY_COUNT"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return plan, fmt.Errorf("LEANCOPY_COUNT: %q is no count of seeds", v)
		}
		plan.count, plan.fixed = n, false
	}
	if v := os.Getenv("LEANCOPY_DURATION"); v != "" {
		if os.Getenv("LEANCOPY_COUNT") != "" {
			return plan, fmt.Errorf("LEANCOPY_COUNT and LEANCOPY_DURATION are both set: give a count of seeds or a time to run for")
		}
		d, err := time.ParseDuration(v)
		if err != nil {
			return plan, fmt.Errorf("LEANCOPY_DURATION: %w", err)
		}
		if d <= 0 {
			return plan, fmt.Errorf("LEANCOPY_DURATION: %q is no time to run for", v)
		}
		plan.duration, plan.fixed = d, false
	}
	return plan, nil
}

// plantedCloseWaitOf is record.CloseWaitOf with one difference planted: its read marked the other
// way, which the copy never answers for the same facts. It is the control of a run that sets
// LEANCOMPARE_PLANT=1: that run must report the seed it planted it at, or the comparison could not
// see a difference.
func plantedCloseWaitOf(f record.CloseFacts) record.CloseWait {
	w := record.CloseWaitOf(f)
	w.Unread = !w.Unread
	return w
}

func recordFailure(path string, seed uint64) error {
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, seed)
	return cmp.Or(err, f.Close())
}

// reached names what a judged fact shows of the close's rules, so the fixed seeds can be held to
// reach each of them.
func reached(seen map[string]bool, f record.CloseFacts, w record.CloseWait) {
	mark := func(name string, ok bool) {
		if ok {
			seen[name] = true
		}
	}
	mark("done", w.Done())
	mark("not done", !w.Done())
	mark("unread", w.Unread)
	mark("unapproved", w.Unapproved)
	mark("defects", len(w.Defects) > 0)
	mark("requests", len(w.Requests) > 0)
	mark("production "+w.Production, f.ProductionOn)
	for _, c := range w.Checks {
		mark("listed "+string(c.State), true)
	}
	mark("unlisted", len(w.Unlisted) > 0)
	mark("unlisted told before", len(w.Unlisted) > 0 && len(w.Tell) < len(w.Unlisted))
	mark("entry of another generation", f.EnteredGeneration != f.Generation)
	mark("replaced assessment", f.ProductionOn && slices.ContainsFunc(f.Production, func(c record.ProductionCheck) bool {
		return c.ReplacedAssessment(record.Issue{Key: c.Issue, Generation: f.Generation, Merge: f.Merge,
			NextChangeFollows: f.NextChangeFollows, NextChangeFollowsRepo: f.NextChangeFollowsRepo})
	}))
	answer := Answer{}
	if f.Read != nil {
		answer = AnswerOf(f.Read.Answer)
		mark("null answer", answer.Kind == AnswerNull)
		mark("read of another generation", f.Read.Generation != f.Generation)
	}
	if answer.Decoded == nil || w.Unread {
		return
	}
	a := answer.Decoded
	for _, c := range a.Results {
		mark("counted "+c.When, true)
		mark("counted scoped "+c.When, strings.TrimSpace(c.CIRepo) != "")
		mark("counted on branches", c.When == dispatch.CheckBeforeMerge && len(c.Branches) > 0)
		mark("counted at the merge head", c.When == dispatch.CheckBeforeMerge && a.AtMergeHead != nil)
	}
	mark("counted through a rename", len(f.Renames.Pairs()) > 0 && len(a.Results) > 0)
	mark("check reason answered", slices.ContainsFunc(f.Defects, func(d record.Defect) bool {
		return d.Open() && d.Kind == record.DefectKindCheck
	}) && !slices.ContainsFunc(w.Defects, func(id string) bool {
		return slices.ContainsFunc(f.Defects, func(d record.Defect) bool {
			return strconv.FormatInt(d.ID, 10) == id && d.Kind == record.DefectKindCheck
		})
	}))
}

var reachedRules = []string{"done", "not done", "unread", "unapproved", "defects", "requests",
	"production ", "production " + record.ProductionOpening, "production " + record.ProductionAwaitingChange,
	"production " + record.ProductionOpen, "production " + record.ProductionNotRun, "production " + record.ProductionDefect,
	"listed fail", "listed no_result", "listed unknown",
	"counted " + dispatch.CheckAfterMerge, "counted " + dispatch.CheckDefaultBranch, "counted " + dispatch.CheckBeforeMerge,
	"counted scoped " + dispatch.CheckAfterMerge, "counted scoped " + dispatch.CheckBeforeMerge,
	"counted on branches", "counted at the merge head", "counted through a rename",
	"unlisted", "unlisted told before", "entry of another generation", "replaced assessment", "null answer",
	"read of another generation", "check reason answered"}

func TestCloseWaitAgreesWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	t.Run("cases", func(t *testing.T) {
		t.Parallel()
		for _, c := range closeCases() {
			want, err := compareWithLean(record.CloseWaitOf, c.facts)
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			if !c.is(want) {
				t.Errorf("%s: Go's wait %+v is not the case the name says", c.name, want)
			}
		}
	})
	t.Run("generated", func(t *testing.T) {
		t.Parallel()
		plan, err := seedPlan()
		if err != nil {
			t.Fatal(err)
		}
		failures := os.Getenv("LEANCOPY_FAILURES")
		seen := map[string]bool{}
		seeds, done := 0, 0
		began := time.Now()
		for seed := plan.base; ; seed++ {
			if plan.duration > 0 && time.Since(began) >= plan.duration || plan.duration == 0 && seeds == plan.count {
				break
			}
			judge := closeWaitOf(record.CloseWaitOf)
			if plan.plant && seeds == 0 {
				judge = plantedCloseWaitOf
			}
			f := newFactsGen(seed).facts()
			want, err := compareWithLean(judge, f)
			if err != nil {
				t.Errorf("seed %d: %v", seed, err)
				if err := recordFailure(failures, seed); err != nil {
					t.Errorf("LEANCOPY_FAILURES: %v", err)
				}
			}
			reached(seen, f, want)
			if want.Done() {
				done++
			}
			seeds++
		}
		t.Logf("compared %d generated facts from seed %d, %d of them done, in %s", seeds, plan.base, done, time.Since(began))
		// The line entry-test.sh reads the run's seed range from (cores.bzl's run targets and its
		// fixed-seed test).
		t.Logf("leancopy seeds: first=%d count=%d", plan.base, seeds)
		if seeds == 0 {
			t.Fatal("UNKNOWN: no generated fact was compared")
		}
		if !plan.fixed {
			return
		}
		var missed []string
		for _, rule := range reachedRules {
			if !seen[rule] {
				missed = append(missed, rule)
			}
		}
		if len(missed) > 0 {
			t.Errorf("no fixed seed reaches these rules of CloseWaitOf: %q", missed)
		}
	})
}

// dropsUnknown is CloseWaitOf with a filter that leaves out each check of unknown state, the Go
// form of the Lean planted fault Faults/DropsUnknown.
func dropsUnknown(f record.CloseFacts) record.CloseWait {
	w := record.CloseWaitOf(f)
	w.Checks = slices.DeleteFunc(slices.Clone(w.Checks), func(c record.CheckWait) bool { return c.State == record.CheckStateUnknown })
	if len(w.Checks) == 0 {
		w.Checks = nil
	}
	return w
}

// The comparison of the cases against a Go judge that drops each check of unknown state fails at
// the first case that lists one, so the comparison can fail.
func TestCloseWaitAgreesWithLean_PlantedFault(t *testing.T) {
	t.Parallel()
	requireLean(t)
	t.Run("drops_unknown", func(t *testing.T) {
		t.Parallel()
		var first string
		for _, c := range closeCases() {
			if _, err := compareWithLean(dropsUnknown, c.facts); err != nil {
				first = c.name
				break
			}
		}
		if want := "after_merge unknown"; first != want {
			t.Fatalf("the comparison against a judge that drops unknown checks first failed at %q, want %q", first, want)
		}
	})
	t.Run("drops_carried_merge", func(t *testing.T) {
		t.Parallel()
		dropsCarried := func(f record.CloseFacts) record.CloseWait {
			f.Carried = record.Merge{}
			return record.CloseWaitOf(f)
		}
		var first string
		for _, c := range closeCases() {
			if wait, err := compareWithLean(dropsCarried, c.facts); err != nil {
				if wait.Production != record.ProductionOpen || !strings.HasPrefix(err.Error(), "the Lean wait is ") {
					t.Fatalf("%s: want a production wait disagreement, got %v", c.name, err)
				}
				first = c.name
				break
			}
		}
		if want := "production uses the carrier and replaces the previous assessment"; first != want {
			t.Fatalf("the comparison against a judge that drops the carrier first failed at %q, want %q", first, want)
		}
	})
}

// fuzzSeeds are the fuzz target's corpus, which testdata/fuzz/FuzzCloseWaitAgreesWithLean holds
// too.
var fuzzSeeds = []uint64{6532, 6533, 6534, 6535}

func FuzzCloseWaitAgreesWithLean(f *testing.F) {
	requireLean(f)
	for _, seed := range fuzzSeeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		if _, err := compareWithLean(record.CloseWaitOf, newFactsGen(seed).facts()); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	})
}
