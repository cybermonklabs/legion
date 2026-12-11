package record

import (
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const (
	authorshipCandidate claim.Token = "legion-legion-legion-1-tester"
	authorshipOther     claim.Token = "legion-legion-legion-1-implementer"
)

// authorshipPlan puts an implementing need beyond a task that implements nothing and another
// implementing task. The check reads b; its authorship includes a through bridge, but not outside.
func authorshipPlan() *StoredPlan {
	return &StoredPlan{TaskAttestations: true, Tasks: []PlanTask{
		{Task: "a"}, {Task: "bridge", Needs: []string{"a"}}, {Task: "b", Needs: []string{"bridge"}},
		{Task: "check", Needs: []string{"b"}}, {Task: "outside"},
	}, Steps: map[string][]PlanStep{
		"a":       {{Position: 1, Role: "maker", Type: "implementation"}},
		"bridge":  {{Position: 1, Role: "tester", Type: "testing"}},
		"b":       {{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "reviewer", Type: "review"}},
		"check":   {{Position: 1, Role: "tester", Type: "testing"}},
		"outside": {{Position: 1, Role: "implementer", Type: "implementation"}},
	}}
}

// authorshipRun supplies a recorded run's identity without a store; each test owns its runs.
func authorshipRun(task, kind string, position int, agent claim.Token, role claim.Role, start, end string) Run {
	return Run{
		Ref:   StepRef{task: TaskID{issue: "LEGION-1", generation: 1, id: task}, kind: kind, place: position, starts: 1},
		Claim: agent, Role: role, StartCommit: start, EndCommit: end,
	}
}

// authorshipReads requires the screen to request reads, so a decision test cannot pass by taking
// a no-read verdict instead of comparing its commit lists.
func authorshipReads(t *testing.T, runs []Run, heads ...string) []AuthorshipRead {
	t.Helper()
	result, reads := ScreenAuthorship(authorshipPlan(), "check", 1, authorshipCandidate, runs, heads)
	if result.Verdict != AuthorshipReadNeeded || result.Reason == "" {
		t.Fatalf("screen = %+v; want read_needed with a reason", result)
	}
	return reads
}

// A claim with no implementation run of the attested tasks needs no GitHub read, even if it ran
// their review or implemented a task the change does not take in.
// One-site control in authorship.go:
// old: 	if !ranImplementation {
// new: 	if ranImplementation {
// The no-read assertion fails with "a claim without a relevant implementation must need no read".
func TestAuthorshipScreenNeedsNoReadForAClaimThatRanNoImplementation(t *testing.T) {
	t.Parallel()
	runs := []Run{
		authorshipRun("b", PlaceStep, 1, authorshipOther, "implementer", "", "other-end"),
		authorshipRun("b", PlaceStep, 2, authorshipCandidate, "reviewer", "", "review-end"),
		authorshipRun("outside", PlaceStep, 1, authorshipCandidate, "implementer", "", "outside-end"),
	}
	got, reads := ScreenAuthorship(authorshipPlan(), "check", 1, authorshipCandidate, runs, []string{"judged"})
	if got.Verdict != AuthorshipNotAuthor || got.Reason == "" || len(reads) != 0 {
		t.Fatal("a claim without a relevant implementation must need no read")
	}
}

// A first implementation run has the range default-branch..EndCommit, not an unknown range;
// a commit it shares with the judged change makes its stored claim an author.
// One-site control in authorship.go:
// old: 	if author {
// new: 	if !author {
// The author assertion fails with "a first implementation run must count as authorship".
func TestAuthorshipCountsAFirstImplementationRun(t *testing.T) {
	t.Parallel()
	own := authorshipRun("b", PlaceStep, 1, authorshipCandidate, "implementer", "", "own-end")
	reads := authorshipReads(t, []Run{own}, "judged")
	want := []AuthorshipRead{
		{Base: AuthorshipDefaultBase, Head: "judged"},
		{Base: AuthorshipDefaultBase, Head: "own-end", Run: own.Ref, Own: true},
	}
	if !reflect.DeepEqual(reads, want) {
		t.Fatalf("a first run's reads = %+v; want %+v", reads, want)
	}
	got := DecideAuthorship(reads, []AuthorshipAnswer{
		{Commits: []string{"made"}, AheadBy: 1}, {Commits: []string{"made"}, AheadBy: 1},
	})
	if got.Verdict != AuthorshipAuthor || got.Reason == "" {
		t.Fatal("a first implementation run must count as authorship")
	}
}

// A first run whose commits the default branch now holds has an empty range. Its claim is not
// an author when the judged commits are covered only by another claim, or when the task merged
// and the judged change is empty too.
// One-site control in authorship.go:
// old: 	if author {
// new: 	if !author {
// The not-author assertion fails with "a merged first run must not count as authorship".
func TestAuthorshipDoesNotCountAFirstRunTheDefaultBranchHolds(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{false, true} {
		t.Run(map[bool]string{false: "another claim's change", true: "the task merged"}[merged], func(t *testing.T) {
			runs := []Run{authorshipRun("b", PlaceStep, 1, authorshipCandidate, "implementer", "", "merged-end")}
			answers := []AuthorshipAnswer{{}, {}}
			if !merged {
				other := authorshipRun("b", PlaceStep, 1, authorshipOther, "implementer", "merged-end", "other-end")
				other.Ref.starts = 2
				runs = append(runs, other)
				answers[0] = AuthorshipAnswer{Commits: []string{"new"}, AheadBy: 1}
				answers = append(answers, AuthorshipAnswer{Commits: []string{"new"}, AheadBy: 1})
			}
			reads := authorshipReads(t, runs, "judged")
			if reads[0].Base != AuthorshipDefaultBase || reads[1].Base != AuthorshipDefaultBase {
				t.Fatal("judged heads and a first run must use the same default-branch commit")
			}
			got := DecideAuthorship(reads, answers)
			if got.Verdict != AuthorshipNotAuthor || got.Reason == "" {
				t.Fatal("a merged first run must not count as authorship")
			}
		})
	}
}

// A first run with no end leaves authorship undecidable without reading GitHub: the run has no
// upper bound yet, whether its stored mark is open or ended without a commit.
// One-site control in authorship.go:
// old: 		if run.EndCommit == "" {
// new: 		if run.EndCommit != "" {
// The no-read assertion fails with "a run without an end must be undecidable without reads".
func TestAuthorshipScreenCannotDecideARunWithoutAnEnd(t *testing.T) {
	t.Parallel()
	for _, mark := range []StepRun{RunOpen, RunEnded} {
		run := authorshipRun("b", PlaceStep, 1, authorshipCandidate, "implementer", "", "")
		run.Mark = mark
		got, reads := ScreenAuthorship(authorshipPlan(), "check", 1, authorshipCandidate, []Run{run}, []string{"judged"})
		if got.Verdict != AuthorshipUndecidable || got.Reason == "" || len(reads) != 0 {
			t.Fatal("a run without an end must be undecidable without reads")
		}
	}
}

// Every judged commit must lie in a recorded implementation range. One known author commit
// cannot decide a change that also contains an unrecorded commit.
// One-site control in authorship.go:
// old: 			if !recorded {
// new: 			if !recorded && commit == "" {
// The coverage assertion fails with "an unrecorded judged commit must leave authorship undecidable".
func TestAuthorshipCannotDecideAnUnrecordedJudgedCommit(t *testing.T) {
	t.Parallel()
	reads := authorshipReads(t, []Run{authorshipRun("b", PlaceStep, 1, authorshipCandidate, "implementer", "start", "end")}, "judged")
	got := DecideAuthorship(reads, []AuthorshipAnswer{
		{Commits: []string{"known", "unrecorded"}, AheadBy: 2}, {Commits: []string{"known"}, AheadBy: 1},
	})
	if got.Verdict != AuthorshipUndecidable || got.Reason == "" {
		t.Fatal("an unrecorded judged commit must leave authorship undecidable")
	}
}

// Every comparison must be complete, for a judged head as well as for a run's range; fewer
// commits than ahead_by cannot decide authorship even when a listed commit proves an overlap.
// One-site control in authorship.go:
// old: 		if len(answer.Commits) < answer.AheadBy {
// new: 		if len(answer.Commits) > answer.AheadBy {
// The completeness assertion fails with "a truncated comparison must leave authorship undecidable".
func TestAuthorshipCannotDecideATruncatedComparison(t *testing.T) {
	t.Parallel()
	for _, truncated := range []int{0, 1} {
		reads := authorshipReads(t, []Run{authorshipRun("b", PlaceStep, 1, authorshipCandidate, "implementer", "start", "end")}, "judged")
		answers := []AuthorshipAnswer{{Commits: []string{"known"}, AheadBy: 1}, {Commits: []string{"known"}, AheadBy: 1}}
		answers[truncated].AheadBy = 2
		got := DecideAuthorship(reads, answers)
		if got.Verdict != AuthorshipUndecidable || got.Reason == "" {
			t.Fatal("a truncated comparison must leave authorship undecidable")
		}
	}
}

// Every read must succeed, including another claim's range after a range already proves
// authorship. A failed judged-head read is no evidence of an empty change either.
// One-site control in authorship.go:
// old: 		if answer.Err != nil {
// new: 		if answer.Err != nil && answer.AheadBy < 0 {
// The successful-reads assertion fails with "a failed comparison must leave authorship undecidable".
func TestAuthorshipCannotDecideAFailedComparison(t *testing.T) {
	t.Parallel()
	for _, failed := range []int{0, 2} {
		other := authorshipRun("b", PlaceStep, 1, authorshipOther, "implementer", "other-start", "other-end")
		other.Ref.starts = 2
		reads := authorshipReads(t, []Run{
			authorshipRun("b", PlaceStep, 1, authorshipCandidate, "implementer", "start", "end"), other,
		}, "judged")
		answers := []AuthorshipAnswer{{Commits: []string{"known"}, AheadBy: 1}, {Commits: []string{"known"}, AheadBy: 1}, {}}
		answers[failed].Err = errors.New("compare failed")
		got := DecideAuthorship(reads, answers)
		if got.Verdict != AuthorshipUndecidable || got.Reason == "" {
			t.Fatal("a failed comparison must leave authorship undecidable")
		}
	}
}

// An empty stored role at an implementation place leaves the claim's authorship undecidable
// without reading GitHub, because the plan cannot prove what role that run had.
// One-site control in authorship.go:
// old: 		if unknownRole {
// new: 		if unknownRole && run.Role != "" {
// The unknown-role assertion fails with "an empty role at implementation must be undecidable without reads".
func TestAuthorshipScreenCannotDecideAnEmptyRoleAtImplementation(t *testing.T) {
	t.Parallel()
	run := authorshipRun("b", PlaceStep, 1, authorshipCandidate, "", "", "end")
	got, reads := ScreenAuthorship(authorshipPlan(), "check", 1, authorshipCandidate, []Run{run}, []string{"judged"})
	if got.Verdict != AuthorshipUndecidable || got.Reason == "" || len(reads) != 0 {
		t.Fatal("an empty role at implementation must be undecidable without reads")
	}
}

// An empty role at a review place, or at a place the current plan lacks, is not an
// implementation run and does not make an otherwise unused claim undecidable.
// One-site control in authorship.go:
// old: 	if !ok || step.Type != plan.TypeImplementation {
// new: 	if !ok || step.Type == plan.TypeImplementation {
// The non-implementation assertion fails with "an empty role outside implementation must not count".
func TestAuthorshipScreenIgnoresAnEmptyRoleOutsideImplementation(t *testing.T) {
	t.Parallel()
	for _, position := range []int{2, 3} {
		run := authorshipRun("b", PlaceStep, position, authorshipCandidate, "", "", "end")
		got, reads := ScreenAuthorship(authorshipPlan(), "check", 1, authorshipCandidate, []Run{run}, []string{"judged"})
		if got.Verdict != AuthorshipNotAuthor || got.Reason == "" || len(reads) != 0 {
			t.Fatal("an empty role outside implementation must not count")
		}
	}
}

// A retro or merge never counts as implementation, even if its stored claim and role are an
// implementer's and its end is the judged head.
// One-site control in authorship.go:
// old: 	step, ok := StepAt(p.Steps[run.Ref.Task().String()], TaskPlace{Kind: run.Ref.Kind(), Position: run.Ref.Position()})
// new: 	step, ok := StepAt(p.Steps[run.Ref.Task().String()], TaskPlace{Kind: PlaceStep, Position: 1})
// The run-kind assertion fails with "a retro or merge must not count as implementation".
func TestAuthorshipScreenIgnoresRetroAndMergeRuns(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{PlaceRetro, PlaceMerge} {
		run := authorshipRun("b", kind, 0, authorshipCandidate, "implementer", "start", "judged")
		got, reads := ScreenAuthorship(authorshipPlan(), "check", 1, authorshipCandidate, []Run{run}, []string{"judged"})
		if got.Verdict != AuthorshipNotAuthor || got.Reason == "" || len(reads) != 0 {
			t.Fatal("a retro or merge must not count as implementation")
		}
	}
}

// The screen reads each judged head and every ended implementation range of every claim of the
// inputs and their implementing needs, across a non-implementing bridge and an implementing
// dependent. Historical generations and attempts still count. Other tasks, roles and kinds do
// not, and another claim's open range cannot supply an end it has not recorded.
// One-site control in authorship.go:
// old: 		for needed := range p.buildsOnImplementations(input) {
// new: 		for needed := range map[string]bool{} {
// The read-set assertion fails with "the reads must include all judged heads and relevant ended implementation ranges".
func TestAuthorshipReadsEveryRelevantHistoricalImplementationRange(t *testing.T) {
	t.Parallel()
	upstream := authorshipRun("a", PlaceStep, 1, authorshipCandidate, "maker", "", "upstream-end")
	upstream.Ref.task.generation = 0
	own := authorshipRun("b", PlaceStep, 1, authorshipCandidate, "implementer", "own-start", "own-end")
	own.Ref.task.generation, own.Ref.starts = 2, 3
	other := authorshipRun("b", PlaceStep, 1, authorshipOther, "implementer", "other-start", "other-end")
	runs := []Run{upstream, own, other,
		authorshipRun("a", PlaceStep, 1, authorshipOther, "maker", "", ""),
		authorshipRun("b", PlaceStep, 1, authorshipOther, "reviewer", "", "wrong-role"),
		authorshipRun("b", PlaceStep, 2, authorshipOther, "reviewer", "", "review-end"),
		authorshipRun("b", PlaceStep, 3, authorshipOther, "implementer", "", "missing-place"),
		authorshipRun("b", PlaceRetro, 0, authorshipOther, "implementer", "", "retro-end"),
		authorshipRun("outside", PlaceStep, 1, authorshipOther, "implementer", "", "outside-end"),
	}
	got, reads := ScreenAuthorship(authorshipPlan(), "check", 1, authorshipCandidate, runs, []string{"judged-b", "judged-a"})
	want := []AuthorshipRead{
		{Base: AuthorshipDefaultBase, Head: "judged-b"}, {Base: AuthorshipDefaultBase, Head: "judged-a"},
		{Base: AuthorshipDefaultBase, Head: "upstream-end", Run: upstream.Ref, Own: true},
		{Base: "own-start", Head: "own-end", Run: own.Ref, Own: true},
		{Base: "other-start", Head: "other-end", Run: other.Ref},
	}
	if got.Verdict != AuthorshipReadNeeded || got.Reason == "" || !reflect.DeepEqual(reads, want) {
		t.Fatal("the reads must include all judged heads and relevant ended implementation ranges")
	}
	decision := DecideAuthorship(reads, []AuthorshipAnswer{
		{Commits: []string{"other"}, AheadBy: 1}, {Commits: []string{"old"}, AheadBy: 1},
		{Commits: []string{"old"}, AheadBy: 1}, {}, {Commits: []string{"other"}, AheadBy: 1},
	})
	if decision.Verdict != AuthorshipAuthor || decision.Reason == "" {
		t.Fatal("an upstream historical implementation must count as authorship")
	}
}

// A non-empty stored role must match the current plan's implementation role at that exact
// place; a different role there is not a recorded implementation run.
// One-site control in authorship.go:
// old: 	return run.Role == claim.Role(step.Role), run.Role == ""
// new: 	return run.Role != "", run.Role == ""
// The stored-role assertion fails with "a different stored role must not count as implementation".
func TestAuthorshipScreenRequiresTheStoredImplementationRole(t *testing.T) {
	t.Parallel()
	run := authorshipRun("b", PlaceStep, 1, authorshipCandidate, "reviewer", "", "end")
	got, reads := ScreenAuthorship(authorshipPlan(), "check", 1, authorshipCandidate, []Run{run}, []string{"judged"})
	if got.Verdict != AuthorshipNotAuthor || got.Reason == "" || len(reads) != 0 {
		t.Fatal("a different stored role must not count as implementation")
	}
}

// A commit in both the claim's range and another claim's range still makes this claim an
// author. A later comparison cannot erase the earlier range's ownership.
// One-site control in authorship.go:
// old: 			covered[commit] = covered[commit] || reads[i].Own
// new: 			covered[commit] = reads[i].Own
// The overlap assertion fails with "another claim's overlapping range must not erase authorship".
func TestAuthorshipKeepsOwnershipAcrossOverlappingRanges(t *testing.T) {
	t.Parallel()
	other := authorshipRun("b", PlaceStep, 1, authorshipOther, "implementer", "", "other-end")
	other.Ref.starts = 2
	reads := authorshipReads(t, []Run{
		authorshipRun("b", PlaceStep, 1, authorshipCandidate, "implementer", "", "own-end"), other,
	}, "judged")
	got := DecideAuthorship(reads, []AuthorshipAnswer{
		{Commits: []string{"shared"}, AheadBy: 1}, {Commits: []string{"shared"}, AheadBy: 1}, {Commits: []string{"shared"}, AheadBy: 1},
	})
	if got.Verdict != AuthorshipAuthor || got.Reason == "" {
		t.Fatal("another claim's overlapping range must not erase authorship")
	}
}
