package record

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Each agent of a version gets one name, the last part of its claim token: the steps of one key
// share it, a step with no key gets the role it is on, and the owner gets none, since its claim is
// the issue's own architect. A later version keeps the name a key already has, and an agent beside
// it that would take the same name takes a numbered name instead.
func TestNameAgentsGivesOneNameToEachAgentAndKeepsAKeysName(t *testing.T) {
	t.Parallel()
	steps := []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer"},
		{Task: "t", Position: 4, Role: "acceptance", AgentKey: "owner"},
	}
	got := NameAgents(nil, steps, nil)
	want := []claim.Agent{"implementer", "implementer", "reviewer", ""}
	for i := range want {
		if got[i].Agent != want[i] {
			t.Errorf("step %d: name %q, want %q", i+1, got[i].Agent, want[i])
		}
	}
	if steps[0].Agent != "" {
		t.Errorf("NameAgents named the steps it was given (%q), want a copy named", steps[0].Agent)
	}
	later := []PlanStep{{Task: "u", Position: 1, Role: "tester", AgentKey: "a"}, {Task: "u", Position: 2, Role: "implementer"}}
	again := NameAgents(got, later, nil)
	if again[0].Agent != "implementer" {
		t.Errorf("key a in a later version: name %q, want implementer, the name it had", again[0].Agent)
	}
	if again[1].Agent != "implementer-2" {
		t.Errorf("a fresh implementer beside key a: name %q, want implementer-2, since key a holds implementer", again[1].Agent)
	}
}

// While no plan names a key but the owner's, every step is named for its role: the project's
// default steps of a first run, the same steps of a later generation over the rows of the first,
// and an owner's version that moves a role to another place.
func TestStepsWithNoKeyAreNamedForTheirRoles(t *testing.T) {
	t.Parallel()
	defaults := []PlanStep{
		{Task: "default", Position: 1, Role: "planner"},
		{Task: "default", Position: 2, Role: "implementer"},
		{Task: "default", Position: 3, Role: "tester"},
		{Task: "default", Position: 4, Role: "reviewer"},
	}
	first := ofGeneration(1, NameAgents(nil, defaults, nil))
	want := []claim.Agent{"planner", "implementer", "tester", "reviewer"}
	if got := agentNames(first); !slices.Equal(got, want) {
		t.Fatalf("the default steps' names = %q, want %q", got, want)
	}
	if got := agentNames(NameAgents(first, ofGeneration(2, defaults), nil)); !slices.Equal(got, want) {
		t.Fatalf("the default steps' names over generation 1 = %q, want %q", got, want)
	}
	moved := NameAgents(first, []PlanStep{
		{Task: "default", Position: 1, Role: "implementer"},
		{Task: "default", Position: 2, Role: "reviewer"},
		{Task: "default", Position: 3, Role: "acceptance", AgentKey: "owner"},
	}, nil)
	if got, want := agentNames(moved), []claim.Agent{"implementer", "reviewer", ""}; !slices.Equal(got, want) {
		t.Fatalf("an owner's version over the default steps = %q, want %q", got, want)
	}
}

// A step whose place's latest row holds no name is named for its role at its next write. A daemon
// of the release before writes plan_steps with no name, so each row it writes takes the column's
// default, the empty string: here generation 2 of the default steps, written so after the named
// rows of generation 1. Generation 3 names each step for its role, and generation 4 keeps those
// names. The fault: pass 3 takes the empty name of the place's row, so pass 4 skips the step, and
// the step stays unnamed in every later generation.
func TestAStepWhosePlaceHeldNoNameIsNamedForItsRole(t *testing.T) {
	t.Parallel()
	defaults := []PlanStep{
		{Task: "default", Position: 1, Role: "implementer"},
		{Task: "default", Position: 2, Role: "tester"},
	}
	earlier := append(ofGeneration(1, NameAgents(nil, defaults, nil)), ofGeneration(2, defaults)...)
	if got := agentNames(earlier[2:]); !slices.Equal(got, []claim.Agent{"", ""}) {
		t.Fatalf("generation 2's rows hold the names %q, want none: the fixture is not a write of the release before", got)
	}
	want := []claim.Agent{"implementer", "tester"}
	third := ofGeneration(3, NameAgents(earlier, defaults, nil))
	if got := agentNames(third); !slices.Equal(got, want) {
		t.Fatalf("generation 3 over generation 2's unnamed rows = %q, want %q, each step named for its role", got, want)
	}
	if got := agentNames(NameAgents(append(earlier, third...), defaults, nil)); !slices.Equal(got, want) {
		t.Fatalf("generation 4 = %q, want %q, the names generation 3 gave", got, want)
	}
}

// A key keeps its name when a later version gives the role it was named for to a fresh step that
// comes before it: every key an earlier row names is named before any new name is given, so the
// fresh step cannot take it, and a step with no key keeps the name its place had.
func TestAKeyKeepsItsNameWhenALaterVersionGivesItsRoleToAFreshStep(t *testing.T) {
	t.Parallel()
	v1 := NameAgents(nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer"},
	}, nil)
	v2 := NameAgents(v1, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer"},
		{Task: "t", Position: 2, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer"},
	}, nil)
	if v2[1].Agent != "implementer" {
		t.Errorf("key a in version 2: name %q, want implementer", v2[1].Agent)
	}
	if v2[0].Agent != "implementer-2" {
		t.Errorf("the fresh step 1 of version 2: name %q, want implementer-2, since key a holds implementer", v2[0].Agent)
	}
	if v2[2].Agent != "reviewer" {
		t.Errorf("step 3 of version 2: name %q, want reviewer", v2[2].Agent)
	}
}

// A step names the agent its row holds, and no other: a row with no name has none. A step of the
// key owner has no name whatever it holds: its agent is the issue's own architect (OwnerClaim).
func TestAStepNamesTheAgentItsRowHolds(t *testing.T) {
	t.Parallel()
	if got := (PlanStep{Role: "reviewer"}).AgentName(); got != "" {
		t.Errorf("AgentName = %q, want none: the row names no agent", got)
	}
	if got := (PlanStep{Role: "acceptance", AgentKey: "owner", Agent: "acceptance"}).AgentName(); got != "" {
		t.Errorf("AgentName = %q, want none: the owner is the issue's own architect", got)
	}
	if got := (PlanStep{Role: "tester", AgentKey: "a", Agent: "implementer"}).AgentName(); got != "implementer" {
		t.Errorf("AgentName = %q, want the name the row holds", got)
	}
}

// ofGeneration is steps as rows of generation gen of an issue's plan.
func ofGeneration(gen uint64, steps []PlanStep) []PlanStep {
	rows := make([]PlanStep, len(steps))
	for i, step := range steps {
		step.Generation = gen
		rows[i] = step
	}
	return rows
}

// agentNames is the name of each step of named, in order.
func agentNames(named []PlanStep) []claim.Agent {
	got := make([]claim.Agent, len(named))
	for i, step := range named {
		got[i] = step.Agent
	}
	return got
}

// A name a key held is that key's alone, in every later version and generation: a key of a later
// generation whose role's name an earlier key held takes the role's first free numbered name
// instead (pass 4), so it never runs in that name's claim and session, and UnnamedAgents answers
// none. When the first key comes back, it keeps the name, and the later key takes the numbered name
// again.
func TestAKeyOfALaterGenerationTakesNoNameAnEarlierKeyHeld(t *testing.T) {
	t.Parallel()
	first := ofGeneration(1, NameAgents(nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "tester"},
		{Task: "t", Position: 3, Role: "reviewer"},
	}, nil))
	second := NameAgents(first, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "b"},
		{Task: "t", Position: 2, Role: "tester"},
		{Task: "t", Position: 3, Role: "reviewer"},
	}, nil)
	if want := []claim.Agent{"implementer-2", "tester", "reviewer"}; !slices.Equal(agentNames(second), want) {
		t.Fatalf("the names of generation 2 = %q, want %q: key b takes no name key a held", agentNames(second), want)
	}
	if unnamed := UnnamedAgents(first, second, nil); len(unnamed) != 0 {
		t.Fatalf("UnnamedAgents = %+v, want none: key b has a numbered name of its own", unnamed)
	}
	back := NameAgents(first, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "b"},
		{Task: "t", Position: 2, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer"},
	}, nil)
	if want := []claim.Agent{"implementer-2", "implementer", "reviewer"}; !slices.Equal(agentNames(back), want) {
		t.Fatalf("the names with key a back = %q, want %q: key a keeps implementer and key b takes the numbered name", agentNames(back), want)
	}
}

// A name the lasting record gives a key (KeyName, plan_key_names, read by KeyNames) is that key's,
// though no row names it any more: a step with no key at that role takes the role's first free
// numbered name, implementer-2, where with no record it takes implementer itself, and UnnamedAgents
// answers none; and the key, when a version names it again, takes that name back.
func TestANameOnlyTheRecordHoldsIsTheKeys(t *testing.T) {
	t.Parallel()
	held := []KeyName{{Name: "implementer", AgentKey: "a", Generation: 1}}
	steps := []PlanStep{{Task: "t", Position: 1, Role: "implementer"}, {Task: "t", Position: 2, Role: "reviewer"}}
	named := NameAgents(nil, steps, held)
	if got, want := agentNames(named), []claim.Agent{"implementer-2", "reviewer"}; !slices.Equal(got, want) {
		t.Fatalf("the names beside the record of key a = %q, want %q: the fresh implementer takes no name key a held", got, want)
	}
	if unnamed := UnnamedAgents(nil, named, held); len(unnamed) != 0 {
		t.Fatalf("UnnamedAgents = %+v, want none", unnamed)
	}
	if got, want := agentNames(NameAgents(nil, steps, nil)), []claim.Agent{"implementer", "reviewer"}; !slices.Equal(got, want) {
		t.Fatalf("the names with no record = %q, want %q: the record is what keeps implementer key a's", got, want)
	}
	keyed := []PlanStep{{Task: "t", Position: 1, Role: "tester", AgentKey: "a"}, {Task: "t", Position: 2, Role: "reviewer"}}
	if got, want := agentNames(NameAgents(nil, keyed, held)), []claim.Agent{"implementer", "reviewer"}; !slices.Equal(got, want) {
		t.Fatalf("the names with key a named again = %q, want %q: the key takes the name the record keeps", got, want)
	}
}

// A key's name is its newest: rows of an earlier generation that named it otherwise do not move it
// within a generation. The project's default steps name key a for its first role, implementer, with
// no earlier rows; the owner's version of that generation keeps that name, and not the name tester
// that key a had in generation 1.
func TestAKeysNameIsItsNewestAcrossGenerations(t *testing.T) {
	t.Parallel()
	first := ofGeneration(1, NameAgents(nil, []PlanStep{
		{Task: "t", Position: 1, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "implementer"},
	}, nil))
	defaults := ofGeneration(2, NameAgents(nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer"},
	}, nil))
	earlier := append(slices.Clone(first), defaults...)
	got := NameAgents(earlier, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer"},
	}, nil)
	if want := []claim.Agent{"implementer", "implementer", "reviewer"}; !slices.Equal(agentNames(got), want) {
		t.Fatalf("the names = %q, want %q: key a keeps the name its generation's default steps gave it", agentNames(got), want)
	}
}

// A key the version drops keeps its name: no step with no key and no other key takes it, whichever
// pass would give it, so no agent but that key resumes the session of that name's claim. An agent
// with no key and an agent of another key that would take it each take their role's first free
// numbered name instead, and UnnamedAgents answers none.
func TestADroppedKeysNameIsTakenByNoOtherAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		first []PlanStep
		later []PlanStep
		want  []claim.Agent
		// unnamed is the place of the step left with no name, the name it would take and the key
		// that holds that name, nil where every agent has a name.
		unnamed *UnnamedAgent
	}{
		{
			name:  "a step with no key at the key's first role",
			first: []PlanStep{{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"}, {Task: "t", Position: 2, Role: "tester", AgentKey: "a"}, {Task: "t", Position: 3, Role: "reviewer"}},
			later: []PlanStep{{Task: "t", Position: 1, Role: "implementer"}, {Task: "t", Position: 2, Role: "tester"}, {Task: "t", Position: 3, Role: "reviewer"}},
			want:  []claim.Agent{"implementer-2", "tester", "reviewer"},
		},
		{
			name:  "a new key at the dropped key's first role",
			first: []PlanStep{{Task: "t", Position: 1, Role: "implementer"}, {Task: "t", Position: 2, Role: "tester", AgentKey: "k"}, {Task: "t", Position: 3, Role: "reviewer", AgentKey: "k"}},
			later: []PlanStep{{Task: "t", Position: 1, Role: "implementer"}, {Task: "t", Position: 2, Role: "tester", AgentKey: "m"}, {Task: "t", Position: 3, Role: "reviewer"}},
			want:  []claim.Agent{"implementer", "tester-2", "reviewer"},
		},
		{
			name:  "a step with no key at the place the key's step had",
			first: []PlanStep{{Task: "t", Position: 1, Role: "implementer"}, {Task: "t", Position: 2, Role: "tester", AgentKey: "k"}, {Task: "t", Position: 3, Role: "reviewer", AgentKey: "k"}},
			later: []PlanStep{{Task: "t", Position: 1, Role: "implementer"}, {Task: "t", Position: 2, Role: "tester"}, {Task: "t", Position: 3, Role: "reviewer"}},
			want:  []claim.Agent{"implementer", "tester-2", "reviewer"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := ofGeneration(1, NameAgents(nil, tc.first, nil))
			got := NameAgents(first, tc.later, nil)
			if !slices.Equal(agentNames(got), tc.want) {
				t.Fatalf("the names = %q, want %q", agentNames(got), tc.want)
			}
			unnamed := UnnamedAgents(first, got, nil)
			if tc.unnamed == nil {
				if len(unnamed) != 0 {
					t.Fatalf("UnnamedAgents = %+v, want none", unnamed)
				}
				return
			}
			if len(unnamed) != 1 || unnamed[0].Step.Position != tc.unnamed.Step.Position || unnamed[0].Name != tc.unnamed.Name || unnamed[0].Holder != tc.unnamed.Holder {
				t.Fatalf("UnnamedAgents = %+v, want step %d's agent, which would take %s, held by key %s", unnamed, tc.unnamed.Step.Position, tc.unnamed.Name, tc.unnamed.Holder)
			}
		})
	}
}

// Rows of the key owner in earlier name no agent: the owner's step of a later version still has no
// name, and no other key or step takes a name from the owner's rows.
func TestTheOwnersEarlierRowsNameNoAgent(t *testing.T) {
	t.Parallel()
	earlier := ofGeneration(1, NameAgents(nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer"},
		{Task: "t", Position: 2, Role: "acceptance", AgentKey: "owner"},
	}, nil))
	earlier[1].Agent = "acceptance"
	got := NameAgents(earlier, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "acceptance", AgentKey: "owner"},
	}, nil)
	if want := []claim.Agent{"implementer", ""}; !slices.Equal(agentNames(got), want) {
		t.Fatalf("the names = %q, want %q: the owner has no name whatever its earlier rows hold", agentNames(got), want)
	}
}

// UnnamedAgents names each agent NameAgents left with no name once, at its first step, with the
// name it would take, a key's newest earlier name or else its role's, and the key that holds that
// name: the key of the agent of the version that holds it, or else the key whose earlier row held it
// last. A named agent and the owner are not named, nor is a later step of an unnamed key.
func TestUnnamedAgentsNamesEachAgentWithNoNameAndTheNameItWouldTake(t *testing.T) {
	t.Parallel()
	earlier := []PlanStep{
		{Generation: 1, Task: "t", Position: 1, Role: "implementer", AgentKey: "a", Agent: "tester"},
		{Generation: 2, Task: "t", Position: 1, Role: "implementer", AgentKey: "a", Agent: "critic"},
	}
	named := []PlanStep{
		{Task: "t", Position: 1, Role: "reviewer", AgentKey: "b", Agent: "reviewer"},
		{Task: "t", Position: 2, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 4, Role: "reviewer"},
		{Task: "t", Position: 5, Role: "acceptance", AgentKey: "owner"},
	}
	got := UnnamedAgents(earlier, named, nil)
	want := []UnnamedAgent{{Step: named[1], Name: "critic", Holder: "a"}, {Step: named[3], Name: "reviewer", Holder: "b"}}
	if !slices.Equal(got, want) {
		t.Fatalf("UnnamedAgents = %+v, want %+v", got, want)
	}
	if none := UnnamedAgents(nil, NameAgents(nil, named[:3], nil), nil); len(none) != 0 {
		t.Fatalf("UnnamedAgents of a version every agent of which has a name = %+v, want none", none)
	}
}

// threeImplementers is a plan of three tasks, each with one implementer step and no key.
var threeImplementers = []PlanStep{
	{Task: "a", Position: 1, Role: "implementer"},
	{Task: "b", Position: 1, Role: "implementer"},
	{Task: "c", Position: 1, Role: "implementer"},
}

// A second agent with no key of a role whose own name an agent with no key holds takes the role's
// first free numbered name (pass 4, claim.NumberedAgentName): of three tasks each with one
// implementer step and no key, the first step's agent is implementer and the next two are
// implementer-2 and implementer-3, in the order of their steps, so no agent of the version is left
// with no name (UnnamedAgents answers none) and the version is taken. A later version that gives
// tasks b and c again keeps their names (pass 3), whatever became of task a. An agent of a key
// takes the role's own name where it is free, and the role's first free numbered name where another
// agent took it: key m, whose role's name the implementer of task a holds, is implementer-2, and of
// keys m and n of one role each, m is implementer and n implementer-2. The fault: pass 4 gives the
// role's name once, and the agents of b and c have none.
//
// Its control for an agent of a key: pass 4's `default: give(agent, numbered(step.Role))` split
// into `case agent.Key == "" && noKey[name]: give(agent, numbered(step.Role))` and
// `default: give(agent, "")`, under which key m of the first row and key n have no name.
func TestEachSecondAgentOfARoleTakesANumberedName(t *testing.T) {
	t.Parallel()
	named := NameAgents(nil, threeImplementers, nil)
	if got, want := agentNames(named), []claim.Agent{"implementer", "implementer-2", "implementer-3"}; !slices.Equal(got, want) {
		t.Fatalf("the names of three tasks of one implementer each = %q, want %q", got, want)
	}
	if unnamed := UnnamedAgents(nil, named, nil); len(unnamed) != 0 {
		t.Fatalf("UnnamedAgents of three tasks of one implementer each = %+v, want none", unnamed)
	}
	later := NameAgents(ofGeneration(1, named), threeImplementers[1:], nil)
	if got, want := agentNames(later), []claim.Agent{"implementer-2", "implementer-3"}; !slices.Equal(got, want) {
		t.Fatalf("the names of tasks b and c given again = %q, want %q, the names they had", got, want)
	}
	for _, tc := range []struct {
		name  string
		steps []PlanStep
		want  []claim.Agent
	}{
		{"an implementer with no key, then key m", []PlanStep{
			{Task: "a", Position: 1, Role: "implementer"},
			{Task: "b", Position: 1, Role: "implementer", AgentKey: "m"},
		}, []claim.Agent{"implementer", "implementer-2"}},
		{"keys m and n of one role", []PlanStep{
			{Task: "a", Position: 1, Role: "implementer", AgentKey: "m"},
			{Task: "b", Position: 1, Role: "implementer", AgentKey: "n"},
		}, []claim.Agent{"implementer", "implementer-2"}},
	} {
		keyed := NameAgents(nil, tc.steps, nil)
		if got := agentNames(keyed); !slices.Equal(got, tc.want) {
			t.Fatalf("%s: the names = %q, want %q: a key takes its role's name where it is free, and the role's first free numbered name where it is taken", tc.name, got, tc.want)
		}
		if unnamed := UnnamedAgents(nil, keyed, nil); len(unnamed) != 0 {
			t.Fatalf("%s: UnnamedAgents = %+v, want none", tc.name, unnamed)
		}
	}
}

// exampleSteps is the steps of the spec's example plan (dispatch://INFRA-3570/spec), in the order of
// its tasks: a and b run `implementer reviewer` with no key, c and d `implementer:cd reviewer:r`,
// and e `tester`.
var exampleSteps = []PlanStep{
	{Task: "a", Position: 1, Role: "implementer"}, {Task: "a", Position: 2, Role: "reviewer"},
	{Task: "b", Position: 1, Role: "implementer"}, {Task: "b", Position: 2, Role: "reviewer"},
	{Task: "c", Position: 1, Role: "implementer", AgentKey: "cd"}, {Task: "c", Position: 2, Role: "reviewer", AgentKey: "r"},
	{Task: "d", Position: 1, Role: "implementer", AgentKey: "cd"}, {Task: "d", Position: 2, Role: "reviewer", AgentKey: "r"},
	{Task: "e", Position: 1, Role: "tester"},
}

// The spec's example plan names an agent for each of its steps (exampleSteps): a's agents are
// implementer and reviewer, b's implementer-2 and reviewer-2, key cd, whose role's name a's
// implementer holds, the next free name of its role, implementer-3, key r reviewer-3, and e's
// tester tester, so UnnamedAgents answers none and register_plan takes the plan. A later version
// that removes task a names them so again from the earlier rows: each key keeps its name (pass 2),
// and b's steps keep theirs (pass 3), though a's names implementer and reviewer are free now.
//
// The fault it catches is an agent of a key given no name where another agent holds its role's name
// (its control: pass 4's `default: give(agent, numbered(step.Role))` split into
// `case agent.Key == "" && noKey[name]: give(agent, numbered(step.Role))` and `default:
// give(agent, "")`, the rule before this test, under which keys cd and r have no name and
// UnnamedAgents answers both, so register_plan refuses the example plan with AGENT_UNNAMED).
func TestTheExamplePlanNamesEachKeyTheNextFreeNameOfItsRole(t *testing.T) {
	t.Parallel()
	named := NameAgents(nil, exampleSteps, nil)
	want := []claim.Agent{"implementer", "reviewer", "implementer-2", "reviewer-2", "implementer-3", "reviewer-3", "implementer-3", "reviewer-3", "tester"}
	if got := agentNames(named); !slices.Equal(got, want) {
		t.Fatalf("the names of the example plan = %q, want %q", got, want)
	}
	if unnamed := UnnamedAgents(nil, named, nil); len(unnamed) != 0 {
		t.Fatalf("UnnamedAgents of the example plan = %+v, want none", unnamed)
	}
	withoutA := NameAgents(ofGeneration(1, named), exampleSteps[2:], nil)
	if got := agentNames(withoutA); !slices.Equal(got, want[2:]) {
		t.Fatalf("the names of a later version that removes task a = %q, want %q, the names they had", got, want[2:])
	}
	if unnamed := UnnamedAgents(ofGeneration(1, named), withoutA, nil); len(unnamed) != 0 {
		t.Fatalf("UnnamedAgents of a later version that removes task a = %+v, want none", unnamed)
	}
}

// The example plan listed with c first (c, a, b, d, e) names an agent for each of its steps as
// well, so its names do not depend on the order the plan lists its tasks in: key cd, whose step
// comes first, takes implementer and key r reviewer, a's agents with no key implementer-2 and
// reviewer-2, b's implementer-3 and reviewer-3, and e's tester tester. No name is empty, no two
// agents share one, and UnnamedAgents answers none, so register_plan takes that order.
//
// The fault it catches is an agent with no key given no name where a key of the same version took
// its role's name (its control: pass 4's `default: give(agent, numbered(step.Role))` split into
// `case agent.Key != "": give(agent, numbered(step.Role))` and `default: give(agent, "")`, under
// which a's and b's agents have no name and UnnamedAgents answers them, so register_plan refuses
// that order with AGENT_UNNAMED).
func TestTheExamplePlanListedCFirstNamesEachAgent(t *testing.T) {
	t.Parallel()
	cFirst := slices.Concat(exampleSteps[4:6], exampleSteps[0:4], exampleSteps[6:])
	named := NameAgents(nil, cFirst, nil)
	got := map[string]claim.Agent{}
	for _, step := range named {
		got[fmt.Sprintf("%s %d", step.Task, step.Position)] = step.Agent
	}
	want := map[string]claim.Agent{"c 1": "implementer", "c 2": "reviewer", "a 1": "implementer-2", "a 2": "reviewer-2",
		"b 1": "implementer-3", "b 2": "reviewer-3", "d 1": "implementer", "d 2": "reviewer", "e 1": "tester"}
	if !maps.Equal(got, want) {
		t.Fatalf("the names of the example plan listed c first, by task and place = %v, want %v", got, want)
	}
	holders := map[claim.Agent]PlanStep{}
	for _, step := range named {
		if step.Agent == "" {
			t.Fatalf("step %d of task %s has no name", step.Position, step.Task)
		}
		if other, ok := holders[step.Agent]; ok && other.PlanAgent() != step.PlanAgent() {
			t.Fatalf("the agents of step %d of task %s and step %d of task %s share the name %s", other.Position, other.Task, step.Position, step.Task, step.Agent)
		}
		holders[step.Agent] = step
	}
	if unnamed := UnnamedAgents(nil, named, nil); len(unnamed) != 0 {
		t.Fatalf("UnnamedAgents of the example plan listed c first = %+v, want none", unnamed)
	}
}

// A numbered name is free only where no agent of the version has it, no key holds it and no step of
// the version is on a role of that name. Here key k holds implementer-2 (the lasting record), so
// the second and third implementers are implementer-3 and implementer-4. A step of the role
// checker-2 takes that name for its own, so the second checker is checker-3; the settings and the
// plan refuse such a role beside checker (claim.NumberedAgentRole), and NameAgents keeps the name
// free all the same.
func TestANumberedNameIsOneNoKeyAgentOrRoleHolds(t *testing.T) {
	t.Parallel()
	held := []KeyName{{Name: "implementer-2", AgentKey: "k", Generation: 1}}
	if got, want := agentNames(NameAgents(nil, threeImplementers, held)), []claim.Agent{"implementer", "implementer-3", "implementer-4"}; !slices.Equal(got, want) {
		t.Fatalf("the names beside key k's implementer-2 = %q, want %q", got, want)
	}
	checkers := []PlanStep{
		{Task: "a", Position: 1, Role: "checker"},
		{Task: "b", Position: 1, Role: "checker"},
		{Task: "c", Position: 1, Role: "checker-2"},
	}
	if got, want := agentNames(NameAgents(nil, checkers, nil)), []claim.Agent{"checker", "checker-3", "checker-2"}; !slices.Equal(got, want) {
		t.Fatalf("the names beside a step of the role checker-2 = %q, want %q", got, want)
	}
}

// A plan of one task names each role once, by the role's own name: each step is named for its
// role and a key keeps its name, and in a later version a fresh step whose role's name a key holds
// takes the role's first free numbered name (TestStepsWithNoKeyAreNamedForTheirRoles holds the
// default steps of a run with no plan to the same names).
func TestAPlanOfOneTaskNamesEachRoleOnce(t *testing.T) {
	t.Parallel()
	steps := []PlanStep{
		{Task: "t", Position: 1, Role: "planner"},
		{Task: "t", Position: 2, Role: "implementer"},
		{Task: "t", Position: 3, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 4, Role: "reviewer"},
		{Task: "t", Position: 5, Role: "acceptance", AgentKey: "owner"},
	}
	first := ofGeneration(1, NameAgents(nil, steps, nil))
	if got, want := agentNames(first), []claim.Agent{"planner", "implementer", "tester", "reviewer", ""}; !slices.Equal(got, want) {
		t.Fatalf("the names of a plan of one task = %q, want %q", got, want)
	}
	later := NameAgents(first, []PlanStep{
		{Task: "t", Position: 1, Role: "tester"},
		{Task: "t", Position: 2, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer", AgentKey: "b"},
	}, nil)
	if got, want := agentNames(later), []claim.Agent{"tester-2", "tester", "reviewer"}; !slices.Equal(got, want) {
		t.Fatalf("the names of a later version of one task = %q, want %q: the fresh tester takes no name key a holds", got, want)
	}
}

// Pass 2 is the one pass that leaves an agent with no name: a key whose earlier name another key
// holds now, as rows an earlier build wrote show when they give two keys one name, key a at
// generation 1 and key b at generation 2 (keyNamesHeld reads the newest row's key as the holder).
// A version that names key a again leaves it with no name, and UnnamedAgents answers it with the
// name and key b, its holder; register_plan refuses such a version with AGENT_UNNAMED.
func TestAKeyWhoseNameAnotherKeyHoldsTakesNoName(t *testing.T) {
	t.Parallel()
	earlier := []PlanStep{
		{Generation: 1, Task: "t", Position: 1, Role: "implementer", AgentKey: "a", Agent: "implementer"},
		{Generation: 2, Task: "t", Position: 1, Role: "implementer", AgentKey: "b", Agent: "implementer"},
	}
	named := NameAgents(earlier, []PlanStep{{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"}, {Task: "t", Position: 2, Role: "reviewer"}}, nil)
	if got, want := agentNames(named), []claim.Agent{"", "reviewer"}; !slices.Equal(got, want) {
		t.Fatalf("the names of key a beside key b's hold of implementer = %q, want %q", got, want)
	}
	if unnamed := UnnamedAgents(earlier, named, nil); len(unnamed) != 1 || unnamed[0].Name != "implementer" || unnamed[0].Holder != "b" {
		t.Fatalf("UnnamedAgents = %+v, want key a's agent, which would take implementer, which key b holds", unnamed)
	}
}
