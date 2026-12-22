package plan

import (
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
	tester := func(id string, needs ...string) Block {
		b := taskNeeding(id, needs...)
		b.Attributes["steps"] = "tester acceptance:owner"
		return b
	}
	const waits = "the waits of the plan form a cycle"
	return []waitCase{
		{
			name:   "the attester needs a waiter on the merge",
			blocks: []Block{merging("a"), taskNeeding("b", "a"), tester("t", "a", "b")},
			want:   [][]string{{"step 1 of task t attests task a", "task b", "waits for the merge"}, {waits, "task a", "task b", "task t"}},
		},
		{
			name:   "the attester needs a waiter through another task",
			blocks: []Block{merging("a"), taskNeeding("b", "a"), taskNeeding("c", "b"), tester("t", "a", "c")},
			want:   [][]string{{"step 1 of task t attests task a", "task c, which needs task b"}, {waits, "task a", "task b", "task c", "task t"}},
		},
		{
			name:   "a merge inherits a wait for an attestation of its input",
			blocks: []Block{taskNeeding("a"), merging("j", "a"), taskNeeding("b", "j"), tester("x", "a", "b")},
			want:   [][]string{{waits, "task j", "task b", "the report of step 1 of task x"}},
		},
		{
			name:   "the attested task does not merge by itself",
			blocks: []Block{taskNeeding("a"), taskNeeding("b", "a"), tester("t", "a", "b")},
		},
		{
			name: "each attester waits for the merge held by the other",
			blocks: []Block{merging("a"), merging("b"), taskNeeding("ua", "a"), taskNeeding("ub", "b"),
				tester("ta", "a", "ub"), tester("tb", "b", "ua")},
			want: [][]string{{waits, "task a", "task b", "task ta", "task tb"}},
		},
		{
			name: "only one attester waits for a merge",
			blocks: []Block{merging("a"), merging("b"), taskNeeding("ua", "a"), taskNeeding("ub", "b"),
				tester("ta", "a", "ub"), tester("tb", "b")},
		},
		{
			name:   "the attester does not need the waiter on the merge",
			blocks: []Block{merging("a"), taskNeeding("b", "a"), tester("t", "a")},
		},
		{
			name:   "the inherited attestation does not wait for the merge",
			blocks: []Block{taskNeeding("a"), merging("j", "a"), taskNeeding("b", "j"), tester("x", "b")},
		},
		{
			name:   "another attester co-reads b without holding the merge of a",
			blocks: []Block{merging("a"), taskNeeding("b"), taskNeeding("c", "a"), tester("t", "a", "b"), tester("u", "b", "c")},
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
			graph := newWaitGraph(p.Tasks, needs, resolveWaits(p.Tasks, needs, steps))
			want := len(tc.want) == 0
			if ranked := graphCanRank(graph.edges); ranked != want {
				t.Fatalf("graph can rank = %t; want %t", ranked, want)
			}
			refused := SelectedWaitRefusals(p.Tasks, steps)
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

func TestCompositionRefusesImplicitAttestationMergeCycle(t *testing.T) {
	a := taskNeeding("a")
	a.Attributes["merges"] = "true"
	compose := func(needs ...string) []ComposedPlan {
		attester := taskNeeding("t", needs...)
		attester.Attributes["steps"] = "tester acceptance:owner"
		return []ComposedPlan{
			composedFixture(t, "ACME-1", attester, a),
			composedFixture(t, "ACME-2", taskNeeding("u", needWord("a")), taskNeeding("v", "u")),
		}
	}
	plans := compose("a", "dispatch://ACME-2/artifact/plan-md#b-u")
	for _, tc := range []struct {
		subject, task, want string
	}{
		{"ACME-1", "a", "the start of task u of ACME-2"},
		{"ACME-2", "u", "the merge of task a of ACME-1"},
		{"ACME-3", "", "the report of step 1 of task t of ACME-1"},
	} {
		t.Run(tc.subject, func(t *testing.T) {
			refused := CompositionWaitRefusals(tc.subject, plans)
			for _, reason := range refused {
				if reason.Task != tc.task {
					t.Errorf("refusal task = %q, want %q: %s", reason.Task, tc.task, reason.Reason)
				}
				if strings.Contains(reason.Reason, "the waits of the plan form a cycle") &&
					strings.Contains(reason.Reason, tc.want) && strings.Contains(reason.Reason, "task t") {
					return
				}
			}
			t.Errorf("refusals = %+v, want a cycle through a, u and t naming %q", refused, tc.want)
		})
	}
	if got := CompositionWaitRefusals("ACME-1", compose("a")); len(got) != 0 {
		t.Errorf("the same composition without t's qualified need was refused: %+v", got)
	}
}

func TestCompositionDefaultMergeCountsOnlyLocalInboundNeeds(t *testing.T) {
	const foreignBuild = "dispatch://ACME-1/artifact/plan-md#b-build"
	for _, tc := range []struct {
		name, issue, need string
		milestone         waitKind
	}{
		{"qualified inbound need", "ACME-2", foreignBuild, waitMerge},
		{"local inbound need", "ACME-1", "build", waitLast},
	} {
		t.Run(tc.name, func(t *testing.T) {
			build, consumer := taskNeeding("build"), taskNeeding("consumer", tc.need)
			var plans []ComposedPlan
			if tc.issue == "ACME-1" {
				plans = []ComposedPlan{composedFixture(t, tc.issue, build, consumer)}
			} else {
				plans = []ComposedPlan{composedFixture(t, "ACME-1", build), composedFixture(t, tc.issue, consumer)}
			}
			tasks, needs, input := resolveCompositionWaits(plans)
			graph := newWaitGraph(tasks, needs, input)
			waits := graph.edges[graph.waits[1].start]
			if len(waits) != 1 {
				t.Fatalf("consumer start has %d prerequisites, want the build milestone", len(waits))
			}
			if got := graph.events[waits[0]]; got.task != 0 || got.kind != tc.milestone {
				t.Errorf("consumer start waits for %+v, want task 0, milestone kind %d", got, tc.milestone)
			}
		})
	}
}

func TestCompositionKeepsSameTaskIDInTwoIssuesDistinct(t *testing.T) {
	const foreignBuild = "dispatch://ACME-2/artifact/plan-md#b-build"
	consumer := composedFixture(t, "ACME-1", taskNeeding("build", foreignBuild))
	plans := []ComposedPlan{consumer, composedFixture(t, "ACME-2", taskNeeding("build"))}
	for _, order := range [][]ComposedPlan{plans, {plans[1], plans[0]}} {
		if got := CompositionWaitRefusals("ACME-1", order); len(got) != 0 {
			t.Fatalf("ACME-1's build needs a different build, not itself: %+v", got)
		}
	}
	tasks, _, _ := resolveCompositionWaits(plans)
	if tasks[0].ID == tasks[1].ID {
		t.Fatalf("both builds have ID %q in the resolved wait input", tasks[0].ID)
	}
	plans[1] = composedFixture(t, "ACME-2", taskNeeding("build", needWord("build")))
	if got := CompositionWaitRefusals("ACME-1", plans); len(got) == 0 {
		t.Fatal("the two builds now need each other, but the composition was accepted")
	}
}

func TestCompositionAttestationFollowsOnlyLocalNeeds(t *testing.T) {
	a := taskNeeding("a")
	tester := taskNeeding("test", "a", "dispatch://ACME-2/artifact/plan-md#b-build")
	tester.Attributes["steps"] = "tester acceptance:owner"
	plans := []ComposedPlan{
		composedFixture(t, "ACME-1", a, tester),
		composedFixture(t, "ACME-2", taskNeeding("build")),
	}
	tasks, needs, input := resolveCompositionWaits(plans)
	graph := newWaitGraph(tasks, needs, input)
	if got := input[1].reportTargets(0); len(got) != 1 || got[0] != 0 {
		t.Errorf("test report targets = %v, want only the local task at index 0", got)
	}
	foreign := graph.waits[2]
	if len(graph.edges[foreign.attested]) != 1 {
		t.Errorf("foreign task has %d reports, want only its own", len(graph.edges[foreign.attested]))
	}
	var start, builtOn, merge bool
	for _, e := range graph.edges[graph.waits[1].start] {
		start = start || e == foreign.merge
	}
	for _, e := range graph.edges[graph.waits[1].builtOn] {
		builtOn = builtOn || e == foreign.builtOn
	}
	for _, e := range graph.edges[graph.waits[1].merge] {
		merge = merge || e == foreign.merge
	}
	if !start || !builtOn || !merge {
		t.Errorf("qualified need edges: start=%t built-on=%t merge=%t, want all three", start, builtOn, merge)
	}
}

func composedFixture(t *testing.T, issue string, blocks ...Block) ComposedPlan {
	t.Helper()
	p, err := FromBlocks("artifact", "dispatch://"+issue+"/artifact/plan-md", 1, blocks)
	if err != nil {
		t.Fatal(err)
	}
	return ComposedPlan{Issue: issue, Tasks: p.Tasks, Steps: fixtureWaitSteps(p)}
}
