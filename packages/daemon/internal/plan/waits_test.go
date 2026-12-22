package plan

import (
	"slices"
	"strings"
	"testing"
)

type waitCase struct {
	name   string
	blocks []Block
	want   [][]string
}

func waitCases() []waitCase {
	merging := func(id string, needs ...string) Block {
		b := taskNeeding(id, needs...)
		b.Attributes["merges"] = "true"
		b.Attributes["steps"] = "implementer reviewer acceptance:owner"
		return b
	}
	tester := func(id, attests string, needs ...string) Block {
		b := taskNeeding(id, needs...)
		b.Attributes["steps"] = "tester acceptance:owner"
		if attests != "" {
			b.Attributes["attests"] = attests
		}
		return b
	}
	const waits = "the waits of the plan form a cycle"
	return []waitCase{
		{
			name:   "the attester needs a waiter on the merge",
			blocks: []Block{merging("a"), taskNeeding("b", "a"), tester("t", "a", "a", "b")},
			want:   [][]string{{"step 1 of task t attests task a", "task b", "waits for the merge"}, {waits, "task a", "task b", "task t"}},
		},
		{
			name:   "the attester needs a waiter through another task",
			blocks: []Block{merging("a"), taskNeeding("b", "a"), taskNeeding("c", "b"), tester("t", "a", "a", "c")},
			want:   [][]string{{"step 1 of task t attests task a", "task c, which needs task b"}, {waits, "task a", "task b", "task c", "task t"}},
		},
		{
			name:   "a merge inherits a wait for an attestation of its input",
			blocks: []Block{taskNeeding("a"), merging("j", "a"), taskNeeding("b", "j"), tester("x", "a", "a", "b")},
			want:   [][]string{{waits, "task j", "task b", "the report of step 1 of task x"}},
		},
		{
			name:   "the attested task does not merge by itself",
			blocks: []Block{taskNeeding("a"), taskNeeding("b", "a"), tester("t", "a b", "a", "b")},
		},
		{
			name: "each attester waits for the merge held by the other",
			blocks: []Block{merging("a"), merging("b"), taskNeeding("ua", "a"), taskNeeding("ub", "b"),
				tester("ta", "a", "a", "ub"), tester("tb", "b", "b", "ua")},
			want: [][]string{{waits, "task a", "task b", "task ta", "task tb"}},
		},
		{
			name: "only one attester waits for a merge",
			blocks: []Block{merging("a"), merging("b"), taskNeeding("ua", "a"), taskNeeding("ub", "b"),
				tester("ta", "a", "a", "ub"), tester("tb", "b", "b")},
		},
		{
			name:   "explicit attesters of different inputs wait directly for each other's merge",
			blocks: []Block{merging("a"), merging("b"), tester("ta", "a", "a", "b"), tester("tb", "b", "a", "b")},
			want:   [][]string{{waits, "task a", "task b", "task ta", "task tb"}},
		},
		{
			name:   "dropping one explicit attestation opens the cycle",
			blocks: []Block{merging("a"), merging("b"), tester("ta", "a", "a", "b"), tester("tb", "", "a", "b")},
		},
		{
			name:   "the attester does not need the waiter on the merge",
			blocks: []Block{merging("a"), taskNeeding("b", "a"), tester("t", "a", "a")},
		},
		{
			name:   "a need alone does not attest the work it reads",
			blocks: []Block{merging("a"), taskNeeding("b", "a"), tester("t", "", "a", "b")},
		},
		{
			name:   "another attester co-reads b without holding the merge of a",
			blocks: []Block{merging("a"), taskNeeding("b"), taskNeeding("c", "a"), tester("t", "a b", "a", "b"), tester("u", "b c", "b", "c")},
		},
		{
			name:   "an ordinary needs cycle keeps its own reason",
			blocks: []Block{taskNeeding("a", "b"), taskNeeding("b", "a")},
			want:   [][]string{{"task a needs itself", "a needs b", "b needs a"}},
		},
	}
}

func TestAPlanWhoseWaitsFormACycleIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range waitCases() {
		t.Run(tc.name, func(t *testing.T) {
			got := Validate(planOf(t, 1, tc.blocks...), builtin)
			if len(got) != len(tc.want) {
				t.Fatalf("Validate = %+v; want %d wait or need reasons: %v", got, len(tc.want), tc.want)
			}
			for i, words := range tc.want {
				for _, word := range words {
					if !strings.Contains(got[i].Reason, word) {
						t.Errorf("reason %d = %q; want it to name %q", i+1, got[i].Reason, word)
					}
				}
			}
		})
	}
}

func TestWaitReportsUseTheEligibleAttestingSteps(t *testing.T) {
	t.Parallel()
	implement := WaitStep{Step: Step{Role: "implementer"}, Type: TypeImplementation}
	review := WaitStep{Step: Step{Role: "reviewer"}, Type: TypeReview}
	test := WaitStep{Step: Step{Role: "tester"}, Type: TypeTesting}
	accept := WaitStep{Step: Step{Role: "acceptance", Key: "owner"}, Type: TypeReview}
	tasks := []Task{{ID: "b"}, {ID: "x", Needs: []string{"b"}, Attests: []string{"b"}}}
	for _, tc := range []struct {
		name    string
		line    []WaitStep
		targets []int
		reports [][]int
	}{
		{"after implementation", []WaitStep{review, implement, review, test}, []int{1, 0}, [][]int{nil, nil, {1, 0}, {1, 0}}},
		{"earlier fallback", []WaitStep{review, test, implement, accept}, []int{0}, [][]int{{0}, {0}, nil, nil}},
		{"no implementation", []WaitStep{review, test}, []int{0}, [][]int{{0}, {0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := resolveWaits(tasks, func(task Task) []WaitStep {
				if task.ID == "b" {
					return []WaitStep{implement}
				}
				return tc.line
			})[1]
			if !slices.Equal(input.targets, tc.targets) {
				t.Errorf("task x waits for attestations of %v, want %v", input.targets, tc.targets)
			}
			for p, want := range tc.reports {
				if got := input.reportTargets(p); !slices.Equal(got, want) {
					t.Errorf("step %d attests %v, want %v", p+1, got, want)
				}
			}
		})
	}
}

// A plan with ordinary acyclic needs still cannot be selected if its execution waits have no
// rank. The test first checks that each control's graph really does (or does not) admit a rank,
// then calls the production selection gate. Deleting that gate takes both cyclic controls.
func TestSelectionCannotTakeAnUnrankedWaitGraph(t *testing.T) {
	t.Parallel()
	for _, tc := range waitCases() {
		p := planOf(t, 1, tc.blocks...)
		needs := indexedNeeds(p.Tasks)
		if len(cycles(p.Tasks, needs)) != 0 {
			continue // Ordinary needs are checked before selected waits.
		}
		t.Run(tc.name, func(t *testing.T) {
			steps := fixtureWaitSteps(p)
			graph := newWaitGraph(p.Tasks, needs, resolveWaits(p.Tasks, steps))
			want := len(tc.want) == 0
			if ranked := graphCanRank(graph.edges); ranked != want {
				t.Fatalf("graph can rank = %t; want %t", ranked, want)
			}
			refused := SelectedWaitRefusals(p.Tasks, steps, nil)
			if (len(refused) == 0) != want {
				t.Fatalf("selection refusals = %+v; graph's acyclicity is %t", refused, want)
			}
		})
	}
}

func fixtureWaitSteps(p Plan) func(Task) []WaitStep {
	roles := RolesOf(p, builtin)
	return func(task Task) []WaitStep {
		steps := StepsOf(task, defaultSteps)
		out := make([]WaitStep, len(steps))
		for i, s := range steps {
			out[i] = WaitStep{Step: s, Type: roles[s.Role].Type}
		}
		return out
	}
}

// Count visits with prerequisites removed, independently of the admission code's SCC search.
func graphCanRank(edges [][]int) bool {
	indegree := make([]int, len(edges))
	dependents := make([][]int, len(edges))
	queue := make([]int, 0, len(edges))
	for v, from := range edges {
		indegree[v] = len(from)
		if len(from) == 0 {
			queue = append(queue, v)
		}
		for _, prereq := range from {
			dependents[prereq] = append(dependents[prereq], v)
		}
	}
	for at := 0; at < len(queue); at++ {
		for _, v := range dependents[queue[at]] {
			indegree[v]--
			if indegree[v] == 0 {
				queue = append(queue, v)
			}
		}
	}
	return len(queue) == len(edges)
}
