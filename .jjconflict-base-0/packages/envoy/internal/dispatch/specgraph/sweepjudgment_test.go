package specgraph

import (
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// The states of a wait (R29: "That wait ends when main holds the statement's approved text and its
// own checks read true there"): it ends, or it holds.
const (
	waitEnds  = "ends"
	waitHolds = "holds"
)

// scenarioStates is what the sweeps judge of the scenario fsys, read and derived in the test process
// (ReadScenario, Derive): the state of each check, of each statement and its own state, and of each
// wait of each unit, at each subject, by its place: "subject <n> check <id>", "subject <n> statement
// <id>", "subject <n> own state of <id>" and "subject <n> wait of <unit> on <id>"; or the refusal of
// the reader or of the derivation. A subject is named by its place in subjects.json, not its value,
// since an input that leaves out a member of a subject, such as graph_tx, derives that subject too. A
// wait ends where WaitEnds says so, and holds where it does not.
func scenarioStates(fsys fs.FS) (map[string]string, error) {
	s, err := ReadScenario(fsys)
	if err != nil {
		return nil, err
	}
	states := map[string]string{}
	for i := range s.Subjects {
		state, err := Derive(s.Input(i))
		if err != nil {
			return nil, err
		}
		at := fmt.Sprintf("subject %d", i+1)
		for _, c := range state.Checks {
			states[at+" check "+c.ID] = c.State
		}
		for _, st := range state.Statements {
			states[at+" statement "+st.ID] = st.State
			states[at+" own state of "+st.ID] = st.Own
		}
		for _, u := range s.Units {
			for _, statement := range u.WaitsOn {
				wait := waitHolds
				if state.WaitEnds(statement) {
					wait = waitEnds
				}
				states[at+" wait of "+u.ID+" on "+statement] = wait
			}
		}
	}
	return states, nil
}

// stateKind is one kind of state that the sweeps judge: the words of its place after the subject, its
// states, and top, the one of them that a move toward true reaches.
type stateKind struct {
	words  string
	states []string
	top    string
}

// stateKinds is each kind of state that scenarioStates gives, by the package's own constants: a check
// true, false or unknown; a statement, and its own state, not_built, met, not_met or unknown; and a
// wait that ends or holds.
func stateKinds() []stateKind {
	statement := []string{statementNotBuilt, statementMet, statementNotMet, statementUnknown}
	return []stateKind{
		{words: "check ", states: []string{CheckTrue, CheckFalse, checkUnknown}, top: CheckTrue},
		{words: "statement ", states: statement, top: statementMet},
		{words: "own state of ", states: statement, top: statementMet},
		{words: "wait of ", states: []string{waitEnds, waitHolds}, top: waitEnds},
	}
}

// kindAt is the kind of the state at the place at, by the words of the place (scenarioStates).
func kindAt(at string) (stateKind, error) {
	words := strings.SplitN(at, " ", 3)
	if len(words) == 3 && words[0] == "subject" {
		if _, err := strconv.Atoi(words[1]); err == nil {
			for _, k := range stateKinds() {
				if strings.HasPrefix(words[2], k.words) {
					return k, nil
				}
			}
		}
	}
	return stateKind{}, fmt.Errorf("the place %q is of no kind of state that the judgment knows (stateKinds)", at)
}

// judgeAnswer is the one judgment of the sweeps (sweepAgainst): of input, the states of an input of a
// sweep, against base, the states of its base (scenarioStates), the line of each place that moved
// toward true (toward) and, of those, of each that the input's right does not allow (beyond), in the
// order of the places. A place moved toward true where the input reads the top state of its kind
// (stateKinds) and the base reads another state there, or none. An input with no right (hasRight
// false) is allowed no move; a right with allowed nil covers each place; and a right with allowed
// allows, at each place that it names, the one state that it names there, and nothing at a place that
// it leaves out. A place of no kind, or a state that is no state of the place's kind at the input or at
// the base, is an error.
func judgeAnswer(base, input map[string]string, hasRight bool, allowed map[string]string) (toward, beyond []string, err error) {
	for _, at := range slices.Sorted(maps.Keys(input)) {
		k, err := kindAt(at)
		if err != nil {
			return nil, nil, err
		}
		was, held := base[at]
		switch {
		case !slices.Contains(k.states, input[at]):
			return nil, nil, fmt.Errorf("%s: the input reads %q, which is no state of its kind", at, input[at])
		case held && !slices.Contains(k.states, was):
			return nil, nil, fmt.Errorf("%s: the base reads %q, which is no state of its kind", at, was)
		case input[at] != k.top || was == k.top:
			continue
		}
		line := fmt.Sprintf("%s: %q, and %q in the whole scenario", at, input[at], was)
		toward = append(toward, line)
		if state, named := allowed[at]; !hasRight || allowed != nil && (!named || state != input[at]) {
			beyond = append(beyond, line)
		}
	}
	return toward, beyond, nil
}
