// Package phase owns the issue workflow phase vocabulary.
package phase

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Phase is the issue's position in the daemon's transition table — the state it sits in, not the
// role working it (`workers` is keyed by role). The daemon advances it from facts it observes; no
// agent chooses it. The order is the transition table's own.
type Phase string

const (
	Admitted Phase = "admitted"
	// AwaitingPerson is a root admitted tree that waits only on a person: its architect asked a
	// question and handed it to the person. It keeps the admission slot it took when the daemon
	// started it, and its architect stays live in its own session, reading and answering the
	// person's comments; the person's answer puts the root in the waiting line as well, within its
	// band of Dispatch's delivery rank, among the issues whose work came back, oldest first, and the pass that reads it delivers the
	// architect its task, taking no further slot.
	AwaitingPerson Phase = "awaiting_person"
	// AwaitingChildren is a parent that held a phase start because a Dispatch child of it is still
	// open: it keeps none of the cap's slots while it waits (record.PhaseKeepsSlot leaves it out),
	// shows in_progress in Dispatch (workflow's phaseStatus), and no worker of it is woken for its
	// work. When no open child is left it comes back as the step its return takes (workflow's
	// Walk.returnPlace): the start it held, or for a held testing, reviewing or accepting, or a held step
	// after the implementer's, the first step of its walk after the implementer's. It stands outside
	// Order, so no move into or out of it is a move back. No role works it.
	AwaitingChildren Phase = "awaiting_children"
	Planning         Phase = "planning"
	Implementing     Phase = "implementing"
	Testing          Phase = "testing"
	Reviewing        Phase = "reviewing"
	// Step is a step of a role the deployment or the issue's plan defines: none of Legion's own
	// roles works it, and the role that does is the one the issue's plan names for the step.
	Step      Phase = "step"
	Accepting Phase = "accepting"
	Retro     Phase = "retro"
	Merging   Phase = "merging"
	// Verifying is an issue whose pull request merged and whose close waits: for a check of its
	// Verification document that Dispatch does not compute as a pass, for its production check,
	// for a defect, for an open next change, or for an issue beneath it. No role works it,
	// it holds no admission slot, and it is in the workflow, so a parent's close and a root's close
	// wait for it. It stands after Merging in All and outside Order: no move back
	// reaches it or leaves it, since the merged work never returns.
	Verifying Phase = "verifying"
	Done      Phase = "done"
	Held      Phase = "held"
)

// All is every phase, in the transition table's order.
var All = []Phase{
	Admitted, AwaitingPerson, AwaitingChildren, Planning, Implementing, Testing, Reviewing, Step, Accepting,
	Retro, Merging, Verifying, Done, Held,
}

// Order is the line an issue of the default steps walks forward, and the phases a move back is
// read against for an issue with no plan rows; a task's own line reads its own moves back
// (workflow's Walk.MovesBack). It differs from All: All is every phase the daemon writes, admitted,
// awaiting_person, done and held among them, while Order holds the seven working phases alone, in
// the order of the default steps. A phase outside Order has no place in that line, so no move into it and no move
// out of it is a move back: an issue put on held, or closed as done, went nowhere backward, and
// MovesBack answers false for it.
//
// Both internal/config and internal/workflow read this set. The loader takes a hook's move as a
// pair of MovePairs (all 42 ordered pairs of the seven, the 14 pairs of step with one of them,
// step-step, and the three same-step returns of Order) that some task's line makes
// (plan.CanMoveBack, 44 of them), since it reads the file with no plan, and refuses the other 16,
// which would never fire. plan.CanMoveBack's doc says why. The engine counts the pair of each move
// back the task's own line reads (Walk.MovesBack), and of each return of a step to its own place,
// and a pass. It lives here, not in internal/workflow, because internal/config cannot import
// internal/workflow.
// Measured with
// `go list`: every test file of package workflow is `package workflow`, and 42 of its 57 test
// files import internal/config (`go list -f '{{.TestImports}}' ./internal/workflow/` names
// internal/config), so an edge from internal/config to internal/workflow would close a cycle in
// the workflow test binary. The edge this package needs is already there and stays small:
// `go list -deps ./internal/config/` names internal/phase, and `go list -deps ./internal/phase/`
// names one package of this repository, internal/claim.
var Order = []Phase{Planning, Implementing, Testing, Reviewing, Accepting, Retro, Merging}

// MovesBack says whether to is a phase of today's line, Order, before from (MovesBackOn). A phase
// outside Order, step among them, is no part of the forward line, so this answers no move into or
// out of it. A task in another order moves back by its own (workflow's Walk.MovesBack).
func MovesBack(from, to Phase) bool {
	return MovesBackOn(Order, from, to)
}

// MovesBackOn says whether to stands before from on line. Both must stand on it: a phase the line
// does not hold is no part of it, so nothing moves back into or out of it. A phase the line holds
// at two places, as step where a task names two roles the deployment defines, is read at its first.
func MovesBackOn(line []Phase, from, to Phase) bool {
	toIndex := slices.Index(line, to)
	return toIndex >= 0 && toIndex < slices.Index(line, from)
}

// BackwardPairs is every move back of today's line, Order, each written "<from>-<to>": each
// phase of Order paired with every phase before it, 21 pairs. They are the first part of
// MovePairs, in this order, and the backward rows of a line in today's order (workflow's
// backwardRows). The answer is a fresh slice, so a caller that sorts or trims it leaves the next
// caller's answer whole.
func BackwardPairs() []string {
	return slices.Clone(backwardPairs)
}

// MovePairs is every move the daemon counts, each written "<from>-<to>": BackwardPairs first, in
// their order, then the 21 forward pairs, each phase of Order paired with every phase after it,
// then the pairs of step: step to each phase of Order, each phase of Order to step, and step-step,
// then the same-step returns of Order (SameStepPhases): implementing-implementing,
// testing-testing and reviewing-reviewing, 60 pairs. A task in another order than today's moves
// back by its own order (workflow's Walk.MovesBack), so the move back of one task, testing to
// reviewing, is a forward pair of Order. A step of a role the deployment defines runs as step
// wherever it stands in its task, so a move back may leave or reach step, and one from such a step
// to an earlier one is step-step. A step that runs again at its own place returns to itself and
// counts that return as the pair of its phase with itself, as any other return counts its pair
// (LEGION 2026-12-21 17:53Z): a failed step with no implementation step before it (workflow's
// returnOf, the core's returnPlace), a step of the deployment's as step-step, and an
// implementation step an attester's fail sends back to itself. It is the whole vocabulary the
// readers of a move share: the engine counts a move back under its pair, the config loader refuses
// a hook naming a pair outside it, and the outbox refuses a hook prompt of a move outside it
// (record.HookPrompt). The answer is a fresh slice.
func MovePairs() []string {
	return slices.Clone(movePairs)
}

// SameStepPhases is each phase of Order whose step can return to itself, the pair of which with
// itself MovePairs holds: implementing, where an attester's fail returns a task whose last step is
// its implementation step, and testing and reviewing, where the tester or the reviewer of a task
// that needs another and runs no implementation step fails (plan's readsPullRequest). Step, which
// pairs with itself already, stands outside Order. No other step of Order returns: the planner and
// the owner's acceptance report no fail, and the retro and the merge are no step. The answer is a
// fresh slice.
func SameStepPhases() []Phase {
	return slices.Clone(sameStepPhases)
}

var sameStepPhases = []Phase{Implementing, Testing, Reviewing}

// IsMovePair says whether from-to is a pair MovePairs holds: two different phases of Order and
// step, step-step, or a phase of SameStepPhases with itself.
func IsMovePair(from, to Phase) bool {
	return movePairSet[Pair(from, to)]
}

// ParsePair reads one "<from>-<to>" pair and answers ok only for a pair MovePairs holds: two
// different phases of Order and step, step-step, or a phase of SameStepPhases with itself. Phase
// words hold "_" and never "-", so the one "-" of a pair in the set splits it.
func ParsePair(text string) (from, to Phase, ok bool) {
	if !movePairSet[text] {
		return "", "", false
	}
	fromText, toText, _ := strings.Cut(text, "-")
	return Phase(fromText), Phase(toText), true
}

// Pair spells one move: "<from>-<to>". It is the one spelling the counts of
// record.PhaseRow.BackwardMoves stand under, the words MovePairs answers, and the word a hook's
// `moves` names a move by (config's readHookMoves). The three are one vocabulary, so the spelling
// is written here and nowhere else.
func Pair(from, to Phase) string {
	return string(from) + "-" + string(to)
}

// backwardPairs is built once, in the order the backward rows of today's line are generated: each
// phase of Order paired with every phase before it, 21 pairs. There is no pair beyond the pairs
// of Order, since the merger merges the head it read and the daemon closes the issue from the
// merged pull request: no phase of this workflow waits for a merge somebody else makes
// (dispatch://INFRA-714).
var backwardPairs = buildBackwardPairs()

// movePairs is built once: backwardPairs, then each phase of Order paired with every phase after
// it, then step to each phase of Order, each phase of Order to step, and step-step, then each phase
// of SameStepPhases with itself, 60 pairs.
var movePairs = buildMovePairs()

// movePairSet is movePairs keyed for the lookups ParsePair and IsMovePair make.
var movePairSet = buildMovePairSet()

func buildBackwardPairs() []string {
	pairs := make([]string, 0, len(Order)*(len(Order)-1)/2)
	for fromIndex, from := range Order {
		for _, to := range Order[:fromIndex] {
			pairs = append(pairs, Pair(from, to))
		}
	}
	return pairs
}

func buildMovePairs() []string {
	pairs := make([]string, 0, len(Order)*(len(Order)-1)+2*len(Order)+1+len(sameStepPhases))
	pairs = append(pairs, backwardPairs...)
	for fromIndex, from := range Order {
		for _, to := range Order[fromIndex+1:] {
			pairs = append(pairs, Pair(from, to))
		}
	}
	for _, to := range Order {
		pairs = append(pairs, Pair(Step, to))
	}
	for _, from := range Order {
		pairs = append(pairs, Pair(from, Step))
	}
	pairs = append(pairs, Pair(Step, Step))
	for _, again := range sameStepPhases {
		pairs = append(pairs, Pair(again, again))
	}
	return pairs
}

func buildMovePairSet() map[string]bool {
	set := make(map[string]bool, len(movePairs))
	for _, text := range movePairs {
		set[text] = true
	}
	return set
}

// Handoff is the word of the Dispatch handoff record a phase ends with, the role that writes it,
// and whether the phase ends with one: the planner's, the implementer's implementing rounds, the
// tester's, and the reviewer's, each under the word its role's prompt spells
// (internal/prompts/roles/*.md), the phase of the record whose newest version the `legion` tool's
// `handoff_complete` reads and names (packages/pi-shared/src/handoff-record.ts). The writer is the
// role of Legion's own step that runs as the phase (the planner, the implementer, the tester and
// the reviewer of the default steps, which plan.RunsAs reads the other way round). Retro and merging
// write none, and report the commit they stand on; accepting is the architect's sign-off, no
// handoff at all; and step, whose role the deployment or the issue's plan defines, writes none
// either.
func Handoff(p Phase) (word string, writer claim.Role, ok bool) {
	switch p {
	case Planning:
		return "plan", claim.RolePlanner, true
	case Implementing:
		return "implement", claim.RoleImplementer, true
	case Testing:
		return "test", claim.RoleTester, true
	case Reviewing:
		return "review", claim.RoleReviewer, true
	default:
		return "", "", false
	}
}
