package record

import (
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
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

// authorshipRun supplies a recorded run without a store; each test owns its runs. The fixture
// roles keep the type their step ran as: maker and implementer implemented, reviewer reviewed,
// and tester tested. A test of an untyped historical row clears Kept.Type explicitly.
func authorshipRun(task, kind string, position int, agent claim.Token, role claim.Role, start, end string) Run {
	run := Run{
		Ref:   StepRef{task: TaskID{issue: "LEGION-1", generation: 1, id: task}, kind: kind, place: position, starts: 1},
		Claim: agent, Role: role, StartCommit: start, EndCommit: end,
	}
	switch role {
	case "maker", "implementer":
		run.Kept.Type = "implementation"
	case "reviewer":
		run.Kept.Type = "review"
	case "tester":
		run.Kept.Type = "testing"
	}
	return run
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
// old: 		if unknownType {
// new: 		if unknownType && run.Role != "" {
// The unknown-role assertion fails with "an empty role at implementation must be undecidable without reads".
func TestAuthorshipScreenCannotDecideAnEmptyRoleAtImplementation(t *testing.T) {
	t.Parallel()
	run := authorshipRun("b", PlaceStep, 1, authorshipCandidate, "", "", "end")
	got, reads := ScreenAuthorship(authorshipPlan(), "check", 1, authorshipCandidate, []Run{run}, []string{"judged"})
	if got.Verdict != AuthorshipUndecidable || got.Reason == "" || len(reads) != 0 {
		t.Fatal("an empty role at implementation must be undecidable without reads")
	}
}

// A kept review type, even with an empty stored role at a place the current plan lacks, is not
// an implementation run and does not make an otherwise unused claim undecidable.
// One-site control in authorship.go:
// old: 		return run.Kept.Type == string(plan.TypeImplementation), false
// new: 		return run.Kept.Type != string(plan.TypeImplementation), false
// The non-implementation assertion fails with "an empty role outside implementation must not count".
func TestAuthorshipScreenIgnoresAnEmptyRoleOutsideImplementation(t *testing.T) {
	t.Parallel()
	for _, position := range []int{2, 3} {
		run := authorshipRun("b", PlaceStep, position, authorshipCandidate, "", "", "end")
		run.Kept.Type = "review"
		got, reads := ScreenAuthorship(authorshipPlan(), "check", 1, authorshipCandidate, []Run{run}, []string{"judged"})
		if got.Verdict != AuthorshipNotAuthor || got.Reason == "" || len(reads) != 0 {
			t.Fatal("an empty role outside implementation must not count")
		}
	}
}

// A retro or merge never counts as implementation, even if its stored claim and role are an
// implementer's and its end is the judged head.
// One-site control in authorship.go:
// old: 	if run.Ref.Kind() != PlaceStep {
// new: 	if run.Ref.Kind() == PlaceStep {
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
	missingPlace := authorshipRun("b", PlaceStep, 3, authorshipOther, "implementer", "", "missing-place")
	missingPlace.Kept.Type = ""
	runs := []Run{upstream, own, other,
		authorshipRun("a", PlaceStep, 1, authorshipOther, "maker", "", ""),
		authorshipRun("b", PlaceStep, 1, authorshipOther, "reviewer", "", "wrong-role"),
		authorshipRun("b", PlaceStep, 2, authorshipOther, "reviewer", "", "review-end"),
		missingPlace,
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

// A kept review run does not become an implementation run when the current plan gives its
// place an implementation role. The stored review type, not that current role, decides.
// One-site control in authorship.go:
// old: 		return run.Kept.Type == string(plan.TypeImplementation), false
// new: 		return run.Kept.Type != "", false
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

// Each decision input and each stored field of every run in the screen's task set fences an
// authorship read (R24), including upstream runs across non-implementing needs and runs that
// are not implementations themselves. A new relevant run must invalidate an earlier read.
// One-site control in authorship.go:
// old: 	writeInt64(starts)
// new: 	writeInt64(0)
// The starts assertion fails with "changing starts alone must change the authorship fence".
func TestAuthorshipFenceChangesWithEachDecisionInput(t *testing.T) {
	t.Parallel()
	type input struct {
		task      string
		position  int
		starts    int64
		attempt   int
		candidate claim.Token
		runs      []Run
		heads     []string
	}
	newInput := func() input {
		own := authorshipRun("b", PlaceStep, 1, authorshipCandidate, "implementer", "own-start", "own-end")
		upstream := authorshipRun("a", PlaceStep, 1, authorshipOther, "maker", "upstream-start", "upstream-end")
		upstream.Ref.task.generation = 0
		own.Mark, upstream.Mark = RunEnded, RunEnded
		return input{task: "check", position: 1, starts: 3, attempt: 2, candidate: authorshipCandidate,
			runs: []Run{own, upstream}, heads: []string{"judged-b", "judged-a"}}
	}
	digest := func(in input) string {
		return AuthorshipFence(authorshipPlan(), in.task, in.position, in.starts, in.attempt, in.candidate, in.runs, in.heads)
	}
	baseline := digest(newInput())
	decoded, err := hex.DecodeString(baseline)
	if err != nil || len(decoded) != 32 || hex.EncodeToString(decoded) != baseline {
		t.Fatalf("an authorship fence must be a lowercase hex SHA-256 digest: %q, %v", baseline, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*input)
	}{
		{"task", func(in *input) { in.task = "b" }},
		{"position", func(in *input) { in.position++ }},
		{"starts", func(in *input) { in.starts++ }},
		{"join attempt", func(in *input) { in.attempt++ }},
		{"candidate claim", func(in *input) { in.candidate = authorshipOther }},
		{"judged head", func(in *input) { in.heads[0] = "a-new-judged-head" }},
		{"run generation", func(in *input) { in.runs[0].Ref.task.generation++ }},
		{"run task", func(in *input) { in.runs[0].Ref.task.id = "a" }},
		{"run kind", func(in *input) { in.runs[0].Ref.kind = PlaceRetro }},
		{"run place", func(in *input) { in.runs[0].Ref.place++ }},
		{"run starts", func(in *input) { in.runs[0].Ref.starts++ }},
		{"run mark", func(in *input) { in.runs[0].Mark = RunOpen }},
		{"run stored role", func(in *input) { in.runs[0].Role = "reviewer" }},
		{"run kept type", func(in *input) { in.runs[0].Kept.Type = "review" }},
		{"run claim", func(in *input) { in.runs[0].Claim = authorshipOther }},
		{"run start commit", func(in *input) { in.runs[0].StartCommit = "another-start" }},
		{"run end commit", func(in *input) { in.runs[0].EndCommit = "another-end" }},
		{"upstream run end commit", func(in *input) { in.runs[1].EndCommit = "another-upstream-end" }},
		{"new relevant run", func(in *input) {
			next := in.runs[1]
			next.Ref.starts++
			in.runs = append(in.runs, next)
		}},
		{"new non-implementation run", func(in *input) {
			in.runs = append(in.runs, authorshipRun("b", PlaceRetro, 0, authorshipOther, "implementer", "retro-start", "retro-end"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := newInput()
			tc.change(&in)
			if digest(in) == baseline {
				t.Fatalf("changing %s alone must change the authorship fence", tc.name)
			}
		})
	}
}

// The fence ignores runs outside the screen's task set and the supplied ordering of heads and
// runs; computing it must not reorder the caller's slices. Thus a store read's ordering alone
// cannot invalidate a recorded decision (R24).
// One-site controls in authorship.go:
// old: 	slices.Sort(sortedHeads)
// new: 	slices.Reverse(sortedHeads)
// The head-order assertion fails with "reordering judged heads must not change the authorship fence".
// old: 		if !tasks[taskID] {
// new: 		if !tasks[taskID] && taskID == "" {
// The unrelated-run assertion fails with "an unrelated run must not change the authorship fence".
func TestAuthorshipFenceIgnoresUnrelatedRunsAndInputOrder(t *testing.T) {
	t.Parallel()
	runs := []Run{
		authorshipRun("b", PlaceStep, 1, authorshipCandidate, "implementer", "b-start", "b-end"),
		authorshipRun("a", PlaceStep, 1, authorshipOther, "maker", "a-start", "a-end"),
		authorshipRun("b", PlaceRetro, 0, authorshipOther, "implementer", "retro-start", "retro-end"),
	}
	heads := []string{"judged-b", "judged-a"}
	keptRuns, keptHeads := slices.Clone(runs), slices.Clone(heads)
	digest := func(runs []Run, heads []string) string {
		return AuthorshipFence(authorshipPlan(), "check", 1, 3, 2, authorshipCandidate, runs, heads)
	}
	baseline := digest(runs, heads)
	if !reflect.DeepEqual(runs, keptRuns) || !slices.Equal(heads, keptHeads) {
		t.Fatal("computing an authorship fence must not reorder the caller's runs or heads")
	}
	for _, task := range []string{"outside", "bridge"} {
		withUnrelated := append(slices.Clone(runs), authorshipRun(task, PlaceStep, 1, authorshipCandidate, "implementer", "other-start", "other-end"))
		if digest(withUnrelated, heads) != baseline {
			t.Fatal("an unrelated run must not change the authorship fence")
		}
	}
	reorderedRuns := slices.Clone(runs)
	slices.Reverse(reorderedRuns)
	if digest(reorderedRuns, heads) != baseline {
		t.Fatal("reordering runs must not change the authorship fence")
	}
	reorderedHeads := slices.Clone(heads)
	slices.Reverse(reorderedHeads)
	if digest(runs, reorderedHeads) != baseline {
		t.Fatal("reordering judged heads must not change the authorship fence")
	}
	if digest(reorderedRuns, reorderedHeads) != baseline {
		t.Fatal("reordering runs and heads together must not change the authorship fence")
	}
}

// A kept implementation type still counts when a later plan version puts a review step with
// another role at its place and moves implementation later, so task b still implements.
// One-site control in authorship.go:
// old: 		return run.Kept.Type == string(plan.TypeImplementation), false
// new: 		return false, false
// The historical-type assertion fails with "a kept implementation must count after the plan changes its role".
func TestAuthorshipCountsAKeptImplementationAfterThePlanRoleChanges(t *testing.T) {
	t.Parallel()
	p := authorshipPlan()
	p.Steps["b"] = []PlanStep{{Position: 1, Role: "reviewer", Type: "review"}, {Position: 2, Role: "implementer", Type: "implementation"}}
	run := authorshipRun("b", PlaceStep, 1, authorshipCandidate, "implementer", "start", "end")
	got, reads := ScreenAuthorship(p, "check", 1, authorshipCandidate, []Run{run}, []string{"judged"})
	want := []AuthorshipRead{{Head: "judged"}, {Base: "start", Head: "end", Run: run.Ref, Own: true}}
	if got.Verdict != AuthorshipReadNeeded || !reflect.DeepEqual(reads, want) {
		t.Fatal("a kept implementation must count after the plan changes its role")
	}
	decision := DecideAuthorship(reads, []AuthorshipAnswer{
		{Commits: []string{"made"}, AheadBy: 1}, {Commits: []string{"made"}, AheadBy: 1},
	})
	if decision.Verdict != AuthorshipAuthor {
		t.Fatal("a kept implementation must count after the plan changes its role")
	}
}

// A candidate's untyped run whose stored role differs from the current step is unknown, not
// a known non-implementation. It needs no commit read and gives a reason distinct from no role.
// One-site control in authorship.go:
// old: 	if !ok || run.Role != claim.Role(step.Role) {
// new: 	if !ok {
// The unknown-type assertion fails with "an untyped candidate with another role must be undecidable without reads".
func TestAuthorshipCannotClassifyAnUntypedCandidateWithAnotherRole(t *testing.T) {
	t.Parallel()
	run := authorshipRun("b", PlaceStep, 1, authorshipCandidate, "former-maker", "start", "end")
	got, reads := ScreenAuthorship(authorshipPlan(), "check", 1, authorshipCandidate, []Run{run}, []string{"judged"})
	if got.Verdict != AuthorshipUndecidable || len(reads) != 0 ||
		got.Reason != "step run has no kept type and its stored role does not identify the current step" {
		t.Fatal("an untyped candidate with another role must be undecidable without reads")
	}
}

// An untyped candidate run can use the current step's type when their stored and current
// roles agree, whether that step implements, reviews or tests.
// One-site control in authorship.go:
// old: 	return step.Type == plan.TypeImplementation, false
// new: 	return false, false
// The fallback assertion fails with "an untyped candidate with the current role must use that step's type".
func TestAuthorshipClassifiesAnUntypedCandidateByAMatchingCurrentRole(t *testing.T) {
	t.Parallel()
	p := authorshipPlan()
	p.Steps["b"] = append(p.Steps["b"], PlanStep{Position: 3, Role: "tester", Type: "testing"})
	for _, step := range p.Steps["b"] {
		t.Run(string(step.Type), func(t *testing.T) {
			run := authorshipRun("b", PlaceStep, step.Position, authorshipCandidate, claim.Role(step.Role), "start", "end")
			run.Kept.Type = ""
			got, reads := ScreenAuthorship(p, "check", 1, authorshipCandidate, []Run{run}, []string{"judged"})
			wantVerdict, wantReads := AuthorshipNotAuthor, 0
			if step.Type == "implementation" {
				wantVerdict, wantReads = AuthorshipReadNeeded, 2
			}
			if got.Verdict != wantVerdict || len(reads) != wantReads || got.Reason == "" {
				t.Fatal("an untyped candidate with the current role must use that step's type")
			}
		})
	}
}

// Another claim's untyped run supplies no read or range even if its role matches the current
// implementation step. A judged commit known only to that run must stay uncovered.
// One-site control in authorship.go:
// old: 		if !tasks[run.Ref.Task().String()] || run.EndCommit == "" || run.Kept.Type == "" && run.Claim != candidate {
// new: 		if !tasks[run.Ref.Task().String()] || run.EndCommit == "" {
// The coverage assertion fails with "a judged commit of another claim's untyped run must remain uncovered".
func TestAuthorshipLeavesAnUntypedOtherClaimsCommitUncovered(t *testing.T) {
	t.Parallel()
	own := authorshipRun("b", PlaceStep, 1, authorshipCandidate, "implementer", "start", "own-end")
	other := authorshipRun("b", PlaceStep, 1, authorshipOther, "implementer", "start", "untyped-end")
	other.Ref.starts, other.Kept.Type = 2, ""
	got, reads := ScreenAuthorship(authorshipPlan(), "check", 1, authorshipCandidate, []Run{own, other}, []string{"judged"})
	want := []AuthorshipRead{{Head: "judged"}, {Base: "start", Head: "own-end", Run: own.Ref, Own: true}}
	if got.Verdict != AuthorshipReadNeeded || !reflect.DeepEqual(reads, want) {
		t.Fatal("a judged commit of another claim's untyped run must remain uncovered")
	}
	decision := DecideAuthorship(reads, []AuthorshipAnswer{
		{Commits: []string{"untyped-commit"}, AheadBy: 1}, {Commits: []string{"own-commit"}, AheadBy: 1},
	})
	if decision.Verdict != AuthorshipUndecidable || decision.Reason != "judged commit is outside every recorded implementation run" {
		t.Fatal("a judged commit of another claim's untyped run must remain uncovered")
	}
}

// A kept review or testing type never counts as implementation, even when the current plan
// and the run's stored role both say implementer.
// One-site control in authorship.go:
// old: 		return run.Kept.Type == string(plan.TypeImplementation), false
// new: 		return run.Kept.Type != string(plan.TypeImplementation), false
// The kept-type assertion fails with "a kept review or testing run must never count as implementation".
func TestAuthorshipIgnoresKeptReviewAndTestingRuns(t *testing.T) {
	t.Parallel()
	for _, keptType := range []string{"review", "testing"} {
		t.Run(keptType, func(t *testing.T) {
			run := authorshipRun("b", PlaceStep, 1, authorshipCandidate, "implementer", "start", "end")
			run.Kept.Type = keptType
			got, reads := ScreenAuthorship(authorshipPlan(), "check", 1, authorshipCandidate, []Run{run}, []string{"judged"})
			if got.Verdict != AuthorshipNotAuthor || got.Reason == "" || len(reads) != 0 {
				t.Fatal("a kept review or testing run must never count as implementation")
			}
		})
	}
}

// An untyped run's fallback classification consults the current plan. A changed current role
// or type that changes that classification must invalidate a decision even with equal runs.
// The changed place is the review step, so task b still implements and the task set stays.
// One-site control in authorship.go:
// old: 		writeInt64(run.typeClass)
// new: 		writeInt64(0)
// The fallback-fence assertion fails with "changing an untyped run's fallback classification must change the authorship fence".
func TestAuthorshipFenceChangesWithUntypedRunClassification(t *testing.T) {
	t.Parallel()
	run := authorshipRun("b", PlaceStep, 2, authorshipCandidate, "reviewer", "start", "end")
	run.Kept.Type = ""
	digest := func(p *StoredPlan) string {
		return AuthorshipFence(p, "check", 1, 0, 0, authorshipCandidate, []Run{run}, []string{"judged"})
	}
	baseline := digest(authorshipPlan())
	for _, field := range []string{"role", "type"} {
		t.Run(field, func(t *testing.T) {
			p := authorshipPlan()
			if field == "role" {
				p.Steps["b"][1].Role = "another-reviewer"
			} else {
				p.Steps["b"][1].Type = "implementation"
			}
			if digest(p) == baseline {
				t.Fatal("changing an untyped run's fallback classification must change the authorship fence")
			}
		})
	}
}
