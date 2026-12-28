package phase

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

type Phase string

const (
	Admitted         Phase = "admitted"
	AwaitingPerson   Phase = "awaiting_person"
	AwaitingChildren Phase = "awaiting_children"
	Planning         Phase = "planning"
	Implementing     Phase = "implementing"
	Testing          Phase = "testing"
	Reviewing        Phase = "reviewing"
	Step             Phase = "step"
	Accepting        Phase = "accepting"
	Retro            Phase = "retro"
	Merging          Phase = "merging"
	Verifying        Phase = "verifying"
	Done             Phase = "done"
	Held             Phase = "held"
)

var All = []Phase{
	Admitted, AwaitingPerson, AwaitingChildren, Planning, Implementing, Testing, Reviewing, Step, Accepting,
	Retro, Merging, Verifying, Done, Held,
}

var Order = []Phase{Planning, Implementing, Testing, Reviewing, Accepting, Retro, Merging}

func MovesBack(from, to Phase) bool {
	return MovesBackOn(Order, from, to)
}

func MovesBackOn(line []Phase, from, to Phase) bool {
	toIndex := slices.Index(line, to)
	return toIndex >= 0 && toIndex < slices.Index(line, from)
}

func BackwardPairs() []string {
	return slices.Clone(backwardPairs)
}

func MovePairs() []string {
	return slices.Clone(movePairs)
}

var sameStepPhases = []Phase{Implementing, Testing, Reviewing}

func IsMovePair(from, to Phase) bool {
	return movePairSet[Pair(from, to)]
}

func ParsePair(text string) (from, to Phase, ok bool) {
	if !movePairSet[text] {
		return "", "", false
	}
	fromText, toText, _ := strings.Cut(text, "-")
	return Phase(fromText), Phase(toText), true
}

func Pair(from, to Phase) string {
	return string(from) + "-" + string(to)
}

var backwardPairs = buildBackwardPairs()

var movePairs = buildMovePairs()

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
