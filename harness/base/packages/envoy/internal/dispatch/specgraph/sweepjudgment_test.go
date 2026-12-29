package specgraph

import (
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const (
	waitEnds  = "ends"
	waitHolds = "holds"
)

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

type stateKind struct {
	words  string
	states []string
	top    string
}

func stateKinds() []stateKind {
	statement := []string{statementNotBuilt, statementMet, statementNotMet, statementUnknown}
	return []stateKind{
		{words: "check ", states: []string{CheckTrue, CheckFalse, checkUnknown}, top: CheckTrue},
		{words: "statement ", states: statement, top: statementMet},
		{words: "own state of ", states: statement, top: statementMet},
		{words: "wait of ", states: []string{waitEnds, waitHolds}, top: waitEnds},
	}
}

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
