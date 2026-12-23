//go:build e2e

package daemon

import (
	"cmp"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// statesCase is one case of the proof and the fixture it needs. Project is the Dispatch project key
// its fixtures name, empty where any key does; Repo is the repository Dispatch files its issues in;
// Pane, for a case whose Stack holds the tester pane, names the issue and pull request whose tester
// runs in that pane once the issues are filed.
type statesCase struct {
	Name    string
	Order   int
	Bound   time.Duration
	Stack   []string
	Project string
	Repo    string
	Issues  []statesIssueSpec
	Pane    func(*statesProof) statesPaneTarget
	Run     func(*statesProof)
}

var statesCaseOrder []statesCase
var statesStackParts = map[string]func(*statesProof){}

func registerStatesCase(c statesCase) {
	if c.Name == "" || c.Run == nil || c.Repo == "" || c.Bound < 0 || slices.ContainsFunc(statesCaseOrder, func(other statesCase) bool { return other.Name == c.Name }) {
		panic("invalid or duplicate check-states case: " + c.Name)
	}
	if c.Pane != nil && !slices.Contains(c.Stack, statesTesterPaneStack) {
		panic("check-states case " + c.Name + " names a pane target without the tester pane in its stack")
	}
	if c.Bound == 0 {
		c.Bound = 10 * time.Minute
	}
	statesCaseOrder = append(statesCaseOrder, c)
	sortStatesCases(statesCaseOrder)
}

func sortStatesCases(cases []statesCase) {
	slices.SortFunc(cases, func(a, b statesCase) int {
		if order := cmp.Compare(a.Order, b.Order); order != 0 {
			return order
		}
		return strings.Compare(a.Name, b.Name)
	})
}

func registerStatesStack(name string, start func(*statesProof)) {
	if name == "" || start == nil || statesStackParts[name] != nil {
		panic("invalid or duplicate check-states stack part: " + name)
	}
	statesStackParts[name] = start
}

func selectStatesCases(cases []statesCase, input string) ([]statesCase, error) {
	ordered := slices.Clone(cases)
	sortStatesCases(ordered)
	named := strings.FieldsFunc(input, func(r rune) bool { return r == ',' || r == ' ' })
	for _, name := range named {
		if !slices.ContainsFunc(ordered, func(c statesCase) bool { return c.Name == name }) {
			names := make([]string, 0, len(ordered))
			for _, c := range ordered {
				names = append(names, c.Name)
			}
			return nil, fmt.Errorf("%s names %q, which is no case of this proof; the cases are %s", statesCasesEnv, name, strings.Join(names, ", "))
		}
	}
	var selected []statesCase
	for _, c := range ordered {
		if len(named) == 0 || slices.Contains(named, c.Name) {
			selected = append(selected, c)
		}
	}
	return selected, nil
}

func statesBound(cases []statesCase) time.Duration {
	var bound time.Duration
	for _, c := range cases {
		bound += c.Bound
	}
	return max(bound, 30*time.Minute)
}

func init() {
	flag.BoolFunc("states.bound", "print the selected cases' combined time bound", func(value string) error {
		if value != "true" {
			return nil
		}
		cases, err := selectStatesCases(statesCaseOrder, os.Getenv(statesCasesEnv))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		fmt.Println(statesBound(cases))
		os.Exit(0)
		return nil
	})
}

func (r *statesProof) startStack(cases []statesCase) {
	started := map[string]bool{}
	for _, c := range cases {
		for _, name := range c.Stack {
			if started[name] {
				continue
			}
			start := statesStackParts[name]
			if start == nil {
				r.t.Fatalf("case %s needs unregistered stack part %s", c.Name, name)
			}
			start(r)
			started[name] = true
		}
	}
}

// paneTarget is the issue and pull request that the one selected case naming a pane target names
// (statesCase.Pane), once the issues are filed. The seed records that issue on that pull request,
// with its tester's run started.
func (r *statesProof) paneTarget() statesPaneTarget {
	var naming []statesCase
	for _, c := range r.cases {
		if c.Pane != nil {
			naming = append(naming, c)
		}
	}
	if len(naming) != 1 {
		r.t.Fatalf("the tester pane needs one selected case to name its issue and pull request (statesCase.Pane); %d do", len(naming))
	}
	target := naming[0].Pane(r)
	target.issue.opened, target.issue.tester = target.pull, true
	return target
}
