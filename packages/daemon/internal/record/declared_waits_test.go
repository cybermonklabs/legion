package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A declared wait is its own task's: LEGION-1 stands in implementing, where task y's implementer
// declared a wait on its run, and the issue waits on that declaration (LineFacts.DeclaredWait)
// only while nothing it does beside it keeps a slot under the facts' rule. A running step whose
// run declared no wait keeps it where its phase keeps a slot: a reviewer, the later step of a join
// at its own place, a merge or the owner's acceptance under a live binding, or a merge under a
// rule that keeps the slot in merging. So does a start the issue owes, which waits for its slot,
// unless it is the resume of the declaring worker, its step no longer stands, or it is of an
// earlier generation. A merge or the owner's acceptance with no binding, and a held step, keep
// none, and the issue gives its slot back for y's wait.
func TestADeclaredWaitGivesTheSlotBackOnlyWhileEveryActThatNeedsTheSlotWaits(t *testing.T) {
	const key = "LEGION-1"
	stepAt := func(position int) TaskPlace { return TaskPlace{Kind: PlaceStep, Position: position} }
	running := func(task string, place, at TaskPlace, in phase.Phase, role claim.Role) RunningStep {
		return RunningStep{Task: task, Place: place, At: at, Phase: in, Role: role}
	}
	y := running("y", stepAt(1), stepAt(1), phase.Implementing, claim.RoleImplementer)
	yWaits := y.At.StepPlace("y")
	reviewer := running("a", stepAt(2), stepAt(2), phase.Reviewing, claim.RoleReviewer)
	tester := running("a", stepAt(2), stepAt(2), phase.Testing, claim.RoleTester)
	joined := running("a", stepAt(2), stepAt(3), phase.Testing, claim.RoleReviewer)
	merge := running("a", TaskPlace{Kind: PlaceMerge}, TaskPlace{Kind: PlaceMerge}, phase.Merging, claim.RoleMerger)
	owner := running("a", stepAt(3), stepAt(3), phase.Accepting, claim.RoleArchitect)
	heldReviewer := reviewer
	heldReviewer.Held = true
	mergingRule := SlotRule{Name: "keeps-merging", KeepsSlotIn: []phase.Phase{phase.Implementing, phase.Merging}}
	yClaim := claim.Token("legion-legion-legion-1-implementer")
	owedReview := OwedStart{Issue: key, Phase: phase.Reviewing, Generation: 1, Claim: "legion-legion-legion-1-reviewer", Stands: true}
	yResume := OwedStart{Issue: key, Phase: phase.Implementing, Generation: 1, Claim: yClaim, Stands: true}
	staleReview := owedReview
	staleReview.Stands = false
	earlierReview := owedReview
	earlierReview.Generation = 0
	for _, row := range []struct {
		name     string
		running  []RunningStep
		owed     []OwedStart
		declared []StepPlace
		bound    bool
		rule     SlotRule
		waits    bool
	}{
		{name: "the declaring step alone", running: []RunningStep{y}, declared: []StepPlace{yWaits}, waits: true},
		{name: "another task's reviewer at work", running: []RunningStep{y, reviewer}, declared: []StepPlace{yWaits}},
		{name: "a start the issue owes", running: []RunningStep{y}, owed: []OwedStart{owedReview}, declared: []StepPlace{yWaits}},
		{name: "the resume of the declaring worker", running: []RunningStep{y}, owed: []OwedStart{yResume}, declared: []StepPlace{yWaits},
			waits: true},
		{name: "an owed start whose step no longer stands", running: []RunningStep{y}, owed: []OwedStart{staleReview},
			declared: []StepPlace{yWaits}, waits: true},
		{name: "an owed start of an earlier generation", running: []RunningStep{y}, owed: []OwedStart{earlierReview},
			declared: []StepPlace{yWaits}, waits: true},
		{name: "the later step of a join at its own place", running: []RunningStep{tester, joined},
			declared: []StepPlace{tester.At.StepPlace("a")}},
		{name: "control: both steps of the join declared", running: []RunningStep{tester, joined},
			declared: []StepPlace{tester.At.StepPlace("a"), joined.At.StepPlace("a")}, waits: true},
		{name: "a merge with no binding", running: []RunningStep{y, merge}, declared: []StepPlace{yWaits}, waits: true},
		{name: "a merge under a live binding", running: []RunningStep{y, merge}, declared: []StepPlace{yWaits}, bound: true},
		{name: "the owner's acceptance with no binding", running: []RunningStep{y, owner}, declared: []StepPlace{yWaits}, waits: true},
		{name: "the owner's acceptance under a live binding", running: []RunningStep{y, owner}, declared: []StepPlace{yWaits}, bound: true},
		{name: "a merge under a rule that keeps the slot in merging", running: []RunningStep{y, merge}, declared: []StepPlace{yWaits},
			rule: mergingRule},
		{name: "a held reviewer", running: []RunningStep{y, heldReviewer}, declared: []StepPlace{yWaits}, waits: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := Issue{Key: key, Tree: key, Generation: 1, Phase: phase.Implementing, Status: "in_progress", Running: row.running}
			if row.bound {
				issue.SlotBinding = &SlotBinding{Tree: key, Generation: 1}
			}
			declared := declaredRuns{places: make(map[StepPlace]struct{}), claims: map[claim.Token]struct{}{yClaim: {}}}
			for _, place := range row.declared {
				declared.places[place] = struct{}{}
			}
			facts := LineFacts{DeclaredWaits: map[string]RunWait{key: {ID: "y-wait", WaitingOn: "CI on head-42"}}, Rule: row.rule}
			if beside := atWorkBeside(issue, row.owed, declared); len(beside) > 0 {
				facts.declaredAtWork = map[string][]phase.Phase{key: beside}
			}
			wait, waits := facts.DeclaredWait(issue)
			if waits != row.waits || waits && wait.WaitingOn != "CI on head-42" {
				t.Fatalf("%s beside the running steps %+v, the owed starts %+v and the declared runs %v waits on %+v (%t), want %t",
					key, row.running, row.owed, row.declared, wait, waits, row.waits)
			}
		})
	}
}
