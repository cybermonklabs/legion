package record

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Each agent of a version gets one name, the last part of its claim token: the steps of one key
// share it, a step with no key gets the role it is on, and the owner gets none, since its claim is
// the tree's architect. A later version keeps the name a key already has, and an agent beside it
// that would take the same name gets a name of its own, `implementer-2`.
func TestNameAgentsGivesOneNameToEachAgentAndKeepsAKeysName(t *testing.T) {
	steps := []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer"},
		{Task: "t", Position: 4, Role: "acceptance", AgentKey: "owner"},
	}
	got := NameAgents(nil, nil, nil, steps)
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
	again := NameAgents(got, nil, nil, later)
	if again[0].Agent != "implementer" {
		t.Errorf("key a in a later version: name %q, want implementer, the name it had", again[0].Agent)
	}
	if again[1].Agent != "implementer-2" {
		t.Errorf("a fresh implementer beside key a: name %q, want implementer-2, a name of its own", again[1].Agent)
	}
}

// Default steps keep their role names across generations and when a later version moves a role.
func TestStepsWithNoKeyAreNamedForTheirRoles(t *testing.T) {
	t.Parallel()
	defaults := []PlanStep{
		{Task: "default", Position: 1, Role: "planner"},
		{Task: "default", Position: 2, Role: "implementer"},
		{Task: "default", Position: 3, Role: "tester"},
		{Task: "default", Position: 4, Role: "reviewer"},
	}
	first := ofGeneration(1, NameAgents(nil, nil, nil, defaults))
	want := []claim.Agent{"planner", "implementer", "tester", "reviewer"}
	if got := agentNames(first); !slices.Equal(got, want) {
		t.Fatalf("the default steps' names = %q, want %q", got, want)
	}
	if got := agentNames(NameAgents(first, nil, nil, ofGeneration(2, defaults))); !slices.Equal(got, want) {
		t.Fatalf("the default steps' names over generation 1 = %q, want %q", got, want)
	}
	moved := NameAgents(first, nil, nil, []PlanStep{
		{Task: "default", Position: 1, Role: "implementer"},
		{Task: "default", Position: 2, Role: "reviewer"},
		{Task: "default", Position: 3, Role: "acceptance", AgentKey: "owner"},
	})
	if got, want := agentNames(moved), []claim.Agent{"implementer", "reviewer", ""}; !slices.Equal(got, want) {
		t.Fatalf("an owner's version over the default steps = %q, want %q", got, want)
	}
}

// The latest unnamed rows of a release before agent names do not erase names in later writes.
// Control: pass 3 accepting an empty earlier name leaves generations 3 and 4 unnamed.
func TestAStepWhosePlaceHeldNoNameIsNamedForItsRole(t *testing.T) {
	t.Parallel()
	defaults := []PlanStep{
		{Task: "default", Position: 1, Role: "implementer"},
		{Task: "default", Position: 2, Role: "tester"},
	}
	earlier := append(ofGeneration(1, NameAgents(nil, nil, nil, defaults)), ofGeneration(2, defaults)...)
	if got := agentNames(earlier[2:]); !slices.Equal(got, []claim.Agent{"", ""}) {
		t.Fatalf("generation 2's rows hold the names %q, want none: the fixture is not a write of the release before", got)
	}
	want := []claim.Agent{"implementer", "tester"}
	third := ofGeneration(3, NameAgents(earlier, nil, nil, defaults))
	if got := agentNames(third); !slices.Equal(got, want) {
		t.Fatalf("generation 3 over generation 2's unnamed rows = %q, want %q, each step named for its role", got, want)
	}
	if got := agentNames(NameAgents(append(earlier, third...), nil, nil, defaults)); !slices.Equal(got, want) {
		t.Fatalf("generation 4 = %q, want %q, the names generation 3 gave", got, want)
	}
}

// A key keeps its name when a later version gives the role it was named for to a fresh step that
// comes before it: every key an earlier row names is named before any new name is given, so the
// fresh step cannot take it, and a step with no key keeps the name its place had.
func TestAKeyKeepsItsNameWhenALaterVersionGivesItsRoleToAFreshStep(t *testing.T) {
	v1 := NameAgents(nil, nil, nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer"},
	})
	v2 := NameAgents(v1, nil, nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer"},
		{Task: "t", Position: 2, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer"},
	})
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

// A second agent of one role gets a name of its own: the role and the first number from 2 that no
// agent of the version and no key holds, here an earlier row's key b, so two agents never share a
// name, and so a session. The role is cut so that the name has at most 32 bytes, the agent
// grammar's bound. The fault: step 3 of `implementer reviewer implementer` shares step 1's name, or
// gets none.
func TestASecondAgentOfOneRoleGetsANameOfItsOwn(t *testing.T) {
	steps := []PlanStep{
		{Task: "t", Position: 1, Role: "implementer"},
		{Task: "t", Position: 2, Role: "reviewer"},
		{Task: "t", Position: 3, Role: "implementer"},
	}
	if got := NameAgents(nil, nil, nil, steps); got[0].Agent != "implementer" || got[2].Agent != "implementer-2" {
		t.Errorf("implementer reviewer implementer: names %q and %q, want implementer and implementer-2", got[0].Agent, got[2].Agent)
	}
	earlier := []PlanStep{{Task: "old", Position: 1, Role: "tester", AgentKey: "b", Agent: "implementer-2"}}
	if got := NameAgents(earlier, nil, nil, steps); got[2].Agent != "implementer-3" {
		t.Errorf("step 3 beside an earlier row of key b named implementer-2: name %q, want implementer-3", got[2].Agent)
	}
	long := strings.Repeat("r", 32)
	twice := NameAgents(nil, nil, nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer"},
		{Task: "t", Position: 2, Role: long},
		{Task: "t", Position: 3, Role: long},
	})
	if want := claim.Agent(strings.Repeat("r", 30) + "-2"); twice[2].Agent != want || len(twice[2].Agent) != 32 {
		t.Errorf("a second agent of a role of 32 bytes: name %q, want %q, 32 bytes", twice[2].Agent, want)
	}
	for _, step := range twice {
		if _, err := claim.AgentToken("legion", "LEGION-208", step.Agent); err != nil {
			t.Errorf("the name %q makes no claim token: %v", step.Agent, err)
		}
	}
}

// Rows written before a name a key held was kept for it can show two keys that held one name
// across generations: generation 1 names key a implementer, and in generation 2, where no step
// names key a, key b took implementer by pass 4. A later version that
// names both keys gives the name to one key alone, the one whose row held it last, key b, whose
// agent ran on that name's claim last; key a gets a name of its own, implementer-2. So one name is
// one claim and one session for one agent. The fault: pass 2 gave each key the name its first row
// had, both implementer, two agents on one claim and one session.
func TestTwoKeysThatHeldOneNameInTurnGetTwoNames(t *testing.T) {
	earlier := []PlanStep{
		{Generation: 1, Task: "t", Position: 1, Role: "implementer", AgentKey: "a", Agent: "implementer"},
		{Generation: 1, Task: "t", Position: 2, Role: "reviewer", Agent: "reviewer"},
		{Generation: 2, Task: "u", Position: 1, Role: "implementer", AgentKey: "b", Agent: "implementer"},
		{Generation: 2, Task: "u", Position: 2, Role: "reviewer", Agent: "reviewer"},
	}
	got := NameAgents(earlier, nil, nil, []PlanStep{
		{Generation: 3, Task: "v", Position: 1, Role: "implementer", AgentKey: "a"},
		{Generation: 3, Task: "v", Position: 2, Role: "reviewer"},
		{Generation: 3, Task: "v", Position: 3, Role: "implementer", AgentKey: "b"},
	})
	if got[0].Agent == got[2].Agent {
		t.Fatalf("keys a and b both named %q, want two names", got[0].Agent)
	}
	if got[2].Agent != "implementer" || got[0].Agent != "implementer-2" {
		t.Errorf("key a named %q and key b %q, want key b implementer, the key that held it last, and key a implementer-2", got[0].Agent, got[2].Agent)
	}
	if again := NameAgents(append(earlier, got...), nil, nil, []PlanStep{
		{Generation: 3, Task: "w", Position: 1, Role: "implementer", AgentKey: "a"},
		{Generation: 3, Task: "w", Position: 2, Role: "implementer", AgentKey: "b"},
	}); again[0].Agent != got[0].Agent || again[1].Agent != got[2].Agent {
		t.Errorf("a later version names key a %q and key b %q, want each the name it had, %q and %q", again[0].Agent, again[1].Agent, got[0].Agent, got[2].Agent)
	}
}

// A name an earlier row of a key held is that key's: no agent of a later version takes it but that
// key, so the claim of the name, and the session it holds, wait for the key across a version that
// leaves the key out. v1 `implementer:k reviewer` names key k implementer; v2 `implementer
// reviewer` gives step 1, which has no key, implementer-2, a name of its own, at the cost of a slot
// of its own; v3 `implementer:k reviewer` gives key k implementer again. Another key is held to the
// same rule, and so is a step with no key whose place had the name before the key took it. A name
// only steps with no key held stays free: a new task's step with no key takes the name of a
// stopped task's step of its role. The fault: the step with no key of v2 took implementer, so key
// k's return in v3 found that name's claim holding another agent's session, and started fresh.
func TestANameAKeyHeldIsKeptForThatKey(t *testing.T) {
	v1 := NameAgents(nil, nil, nil, []PlanStep{
		{Generation: 1, Task: "a", Position: 1, Role: "implementer", AgentKey: "k"},
		{Generation: 1, Task: "a", Position: 2, Role: "reviewer"},
	})
	if v1[0].Agent != "implementer" {
		t.Fatalf("key k in version 1: name %q, want implementer", v1[0].Agent)
	}
	v2 := NameAgents(v1, nil, nil, []PlanStep{
		{Generation: 1, Task: "a", Position: 1, Role: "implementer"},
		{Generation: 1, Task: "a", Position: 2, Role: "reviewer"},
	})
	if v2[0].Agent != "implementer-2" || v2[1].Agent != "reviewer" {
		t.Fatalf("version 2, which leaves key k out: names %q and %q, want implementer-2, a name of its own beside key k's, and reviewer",
			v2[0].Agent, v2[1].Agent)
	}
	// The version written replaces the steps of the task it gives, so the rows version 3 is named
	// from are version 2's.
	v3 := NameAgents(v2, nil, nil, []PlanStep{
		{Generation: 1, Task: "a", Position: 1, Role: "implementer", AgentKey: "k"},
		{Generation: 1, Task: "a", Position: 2, Role: "reviewer"},
	})
	if v3[0].Agent != "implementer" {
		t.Errorf("key k back in version 3: name %q, want implementer, the name whose claim holds its session", v3[0].Agent)
	}
	if other := NameAgents(v1, nil, nil, []PlanStep{
		{Generation: 1, Task: "a", Position: 1, Role: "implementer", AgentKey: "j"},
		{Generation: 1, Task: "a", Position: 2, Role: "reviewer"},
	}); other[0].Agent != "implementer-2" {
		t.Errorf("key j in the place of key k: name %q, want implementer-2, since key k held implementer", other[0].Agent)
	}
	// Generation 1 ran task a with a step with no key named implementer, and generation 2 gave
	// that place to key k, which took the name. A later version of generation 2 that takes the key
	// off again finds the place's name of generation 1, which key k holds now.
	keyed := []PlanStep{
		{Generation: 1, Task: "a", Position: 1, Role: "implementer", Agent: "implementer"},
		{Generation: 1, Task: "a", Position: 2, Role: "reviewer", Agent: "reviewer"},
		{Generation: 2, Task: "a", Position: 1, Role: "implementer", AgentKey: "k", Agent: "implementer"},
		{Generation: 2, Task: "a", Position: 2, Role: "reviewer", Agent: "reviewer"},
	}
	if place := NameAgents(keyed, nil, nil, []PlanStep{
		{Generation: 2, Task: "a", Position: 1, Role: "implementer"},
		{Generation: 2, Task: "a", Position: 2, Role: "reviewer"},
	}); place[0].Agent != "implementer-2" {
		t.Errorf("a step with no key at a place whose name key k took: name %q, want implementer-2", place[0].Agent)
	}
	if free := NameAgents(v2, nil, nil, []PlanStep{
		{Generation: 1, Task: "p", Position: 1, Role: "reviewer"},
	}); free[0].Agent != "reviewer" {
		t.Errorf("control: a new task's reviewer, where only a step with no key held reviewer: name %q, want reviewer", free[0].Agent)
	}
}

// A name whose claim holds the session of a key's agent is that key's, after the versions that
// left the key out have replaced every row that named it: version 2, `implementer reviewer`,
// replaced key k's rows, so version 3, `planner implementer reviewer`, is named from rows that name
// no key, and the claim implementer, whose session is key k's (NameClaimsOf), keeps implementer
// for key k. Version 3's implementer takes implementer-2, which only version 2's step with no key
// held, and version 4, `implementer:k reviewer`, gives key k implementer, the name whose claim
// holds its session; another key is given a name of its own. Each claim is kept by its name with
// its role; a claim whose session is a step's agent with no key, or the key owner's, or that
// records none, holds no key. The fault: the rows alone named version 3's implementer implementer,
// the claim of key k's session.
func TestANameWhoseClaimHoldsAKeysSessionIsKeptForThatKey(t *testing.T) {
	token := func(name claim.Agent) claim.Token {
		got, err := claim.AgentToken("legion", "LEGION-208", name)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	claims := NameClaimsOf([]IssueClaim{
		{Token: token("implementer"), Role: "implementer", SessionAgent: "key:k"},
		{Token: token("implementer-2"), Role: "implementer", SessionAgent: "step:1:a"},
		{Token: token("reviewer"), Role: "reviewer"},
		{Token: token("tester"), Role: "tester", SessionAgent: "key:owner"},
	})
	want := NameClaims{"implementer": {Role: "implementer", Key: "k"}, "implementer-2": {Role: "implementer"},
		"reviewer": {Role: "reviewer"}, "tester": {Role: "tester"}}
	if !maps.Equal(claims, want) {
		t.Fatalf("the claims by name = %v, want %v", claims, want)
	}
	v2 := []PlanStep{
		{Generation: 1, Task: "a", Position: 1, Role: "implementer", Agent: "implementer-2"},
		{Generation: 1, Task: "a", Position: 2, Role: "reviewer", Agent: "reviewer"},
	}
	v3 := NameAgents(v2, nil, claims, []PlanStep{
		{Generation: 1, Task: "a", Position: 1, Role: "planner"},
		{Generation: 1, Task: "a", Position: 2, Role: "implementer"},
		{Generation: 1, Task: "a", Position: 3, Role: "reviewer"},
	})
	if got := []claim.Agent{v3[0].Agent, v3[1].Agent, v3[2].Agent}; !slices.Equal(got, []claim.Agent{"planner", "implementer-2", "reviewer"}) {
		t.Fatalf("version 3, beside the claim implementer of key k's session: names %q, want planner, implementer-2 and reviewer", got)
	}
	if v4 := NameAgents(v3, nil, claims, []PlanStep{
		{Generation: 1, Task: "a", Position: 1, Role: "implementer", AgentKey: "k"},
		{Generation: 1, Task: "a", Position: 2, Role: "reviewer"},
	}); v4[0].Agent != "implementer" {
		t.Errorf("key k in version 4: name %q, want implementer, the name whose claim holds its session", v4[0].Agent)
	}
	if other := NameAgents(v3, nil, claims, []PlanStep{
		{Generation: 1, Task: "a", Position: 1, Role: "implementer", AgentKey: "j"},
	}); other[0].Agent == "implementer" {
		t.Errorf("key j beside the claim implementer of key k's session: name %q, want a name of its own", other[0].Agent)
	}
}

// Rows a release before the claim recorded its session's agent wrote can show a name held by one
// key and then by another: generation 1 names key a implementer, and generation 2, where no step
// named key a, gave implementer to key b. No claim records a key's session (that release records
// none), so the rows alone say whose the name is: key b's, which held it last, and whose agent ran
// on its claim last. A version that names key a and not key b gives key a a name of its own,
// implementer-2, so key b's name, and the session its claim holds, pass to no other key. The
// control: a version that names key b alone gives it implementer. The fault: key a, the one key of
// the version that ever held implementer, took it by its older row, and with it key b's session.
func TestAKeyDoesNotTakeANameAnotherKeyHeldAfterItInRowsOfTheReleaseBefore(t *testing.T) {
	earlier := []PlanStep{
		{Generation: 1, Task: "t", Position: 1, Role: "implementer", AgentKey: "a", Agent: "implementer"},
		{Generation: 1, Task: "t", Position: 2, Role: "reviewer", Agent: "reviewer"},
		{Generation: 2, Task: "u", Position: 1, Role: "implementer", AgentKey: "b", Agent: "implementer"},
		{Generation: 2, Task: "u", Position: 2, Role: "reviewer", Agent: "reviewer"},
	}
	for _, tc := range []struct {
		name string
		key  string
		want claim.Agent
	}{
		{name: "key a, whose name key b held after it", key: "a", want: "implementer-2"},
		{name: "control: key b, which held the name last", key: "b", want: "implementer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := NameAgents(earlier, nil, NameClaims{}, []PlanStep{
				{Generation: 3, Task: "v", Position: 1, Role: "implementer", AgentKey: tc.key},
				{Generation: 3, Task: "v", Position: 2, Role: "reviewer"},
			})
			if got[0].Agent != tc.want {
				t.Errorf("key %s named %q, want %q", tc.key, got[0].Agent, tc.want)
			}
		})
	}
}

// A numbered name that only agents with no key held is given again: generation 1's task a ran
// `implementer reviewer implementer`, its step 3 on implementer-2, and a later version's new task
// b with the same steps names its step 3 implementer-2 too, rather than implementer-3, so the run
// needs no new slot and its pod no new round; the claim implementer-2 starts that agent in a
// session of its own (supervise.Claim.SessionAgent). A numbered name a key held is not: where key
// c held implementer-2, task b's step 3 takes implementer-3, and the name waits for key c. The
// fault: every numbered name an earlier row held was never given again, so each later agent with
// no key of the role took a new number.
func TestANumberedNameOnlyAgentsWithNoKeyHeldIsGivenAgain(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  string
		want claim.Agent
	}{
		{name: "implementer-2 held by a step with no key", want: "implementer-2"},
		{name: "control: implementer-2 held by key c", key: "c", want: "implementer-3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			earlier := []PlanStep{
				{Generation: 1, Task: "a", Position: 1, Role: "implementer", Agent: "implementer"},
				{Generation: 1, Task: "a", Position: 2, Role: "reviewer", Agent: "reviewer"},
				{Generation: 1, Task: "a", Position: 3, Role: "implementer", AgentKey: tc.key, Agent: "implementer-2"},
			}
			got := NameAgents(earlier, nil, nil, []PlanStep{
				{Generation: 1, Task: "b", Position: 1, Role: "implementer"},
				{Generation: 1, Task: "b", Position: 2, Role: "reviewer"},
				{Generation: 1, Task: "b", Position: 3, Role: "implementer"},
			})
			if names := []claim.Agent{got[0].Agent, got[1].Agent, got[2].Agent}; !slices.Equal(names, []claim.Agent{"implementer", "reviewer", tc.want}) {
				t.Errorf("task b beside task a's rows: names %q, want implementer, reviewer and %s", names, tc.want)
			}
		})
	}
}

// An agent named by pass 4 passes over a name that any earlier row of the issue held on another
// role, at its own place or at any other, so the name of a second agent of a role never equals the
// name of an agent of another role. At its own place, that name's claim would also resume the
// session of the place's agent of the other role, since the agent of a step with no key is
// `step:<place>:<task>` whatever its role. Two roles give one name where a role is named as a
// numbered agent of another, as `planner-2` is of the planner, and where two roles of 30 bytes or
// more agree in their first 30, which claim.NumberedAgentName cuts to one name. The controls: the
// same role at the place keeps its name (pass 3); a name held only on the agent's own role is given
// in another task, as a stopped task's agent's name is; and a key that holds a name keeps it,
// whatever roles its rows were on. The faults: version 2's second planner took planner-2, which
// the role planner-2's agent held, at that agent's place or at another.
func TestAnAgentPassesOverANameAnotherRoleHeld(t *testing.T) {
	steps := func(task string, words ...string) []PlanStep {
		named := make([]PlanStep, len(words))
		for i, word := range words {
			role, key, _ := strings.Cut(word, ":")
			named[i] = PlanStep{Generation: 1, Task: task, Position: i + 1, Role: role, AgentKey: key}
		}
		return named
	}
	long := strings.Repeat("r", 30)
	for _, tc := range []struct {
		name          string
		first, second []PlanStep
		want          []claim.Agent
	}{
		{name: "a role named as the planner's second agent, at its place",
			first: steps("t", "implementer", "planner-2"), second: steps("t", "planner", "planner", "implementer"),
			want: []claim.Agent{"planner", "planner-3", "implementer"}},
		{name: "a role named as the planner's second agent, at another place",
			first: steps("t", "implementer", "planner-2"), second: steps("t", "planner", "reviewer", "planner"),
			want: []claim.Agent{"planner", "reviewer", "planner-3"}},
		{name: "two roles that a cut of 30 bytes makes one, at the place",
			first: steps("t", long+"-a", long+"-a"), second: steps("t", long+"-b", long+"-b"),
			want: []claim.Agent{claim.Agent(long + "-b"), claim.Agent(long + "-3")}},
		{name: "two roles that a cut of 30 bytes makes one, in another task",
			first: steps("t", long+"-a", long+"-a"), second: steps("u", long+"-b", long+"-b"),
			want: []claim.Agent{claim.Agent(long + "-b"), claim.Agent(long + "-3")}},
		{name: "a new key whose first step is the planner's",
			first: steps("t", "implementer", "planner-2"), second: steps("t", "planner", "planner:j", "implementer"),
			want: []claim.Agent{"planner", "planner-3", "implementer"}},
		{name: "control: the same role at the place",
			first: steps("t", "implementer", "reviewer", "implementer"), second: steps("t", "implementer", "reviewer", "implementer"),
			want: []claim.Agent{"implementer", "reviewer", "implementer-2"}},
		{name: "control: the agent's own role in another task",
			first: steps("t", "implementer", "reviewer", "implementer"), second: steps("u", "implementer", "reviewer", "implementer"),
			want: []claim.Agent{"implementer", "reviewer", "implementer-2"}},
		{name: "control: a key that holds a name its rows held on two roles",
			first: steps("t", "implementer", "planner:k", "reviewer:k"), second: steps("t", "implementer", "reviewer:k", "planner"),
			want: []claim.Agent{"implementer", "planner", "planner-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := NameAgents(nil, nil, nil, tc.first)
			if got := agentNames(NameAgents(first, nil, nil, tc.second)); !slices.Equal(got, tc.want) {
				t.Errorf("version 2 after version 1 named %q: names %q, want %q", agentNames(first), got, tc.want)
			}
		})
	}
}

// A step with no key takes a name even where the latest earlier row of its task, place and role
// holds none: its role, or a name of its own where another agent of the version holds the role.
// The first form of the migration that added plan_steps.agent, 20261128145833, left every row it
// found at the empty string, and a row that holds no name now reads as no name
// (PlanStep.AgentName), so a database that ran that form holds such rows of steps that are not
// the owner's. Such a step starts on its role's own claim (StepRunClaim), as the release that wrote it
// ran it. The control: rows that hold names still give them to the steps at their places. The
// fault: pass 3 gave each step at the place of such a row the empty name.
func TestAStepWithNoKeyTakesANameWhereItsPlacesRowHoldsNone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		earlier [2]claim.Agent
		want    []claim.Agent
	}{
		{name: "rows the first form of the migration left with no name", want: []claim.Agent{"implementer", "reviewer", "implementer-2", ""}},
		{name: "control: rows that hold names", earlier: [2]claim.Agent{"implementer-2", "reviewer"}, want: []claim.Agent{"implementer-2", "reviewer", "implementer", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			earlier := []PlanStep{
				{Generation: 1, Task: "t", Position: 1, Role: "implementer", Agent: tc.earlier[0]},
				{Generation: 1, Task: "t", Position: 2, Role: "reviewer", Agent: tc.earlier[1]},
				{Generation: 1, Task: "t", Position: 3, Role: "acceptance", AgentKey: "owner"},
			}
			got := NameAgents(earlier, nil, nil, []PlanStep{
				{Generation: 1, Task: "t", Position: 1, Role: "implementer"},
				{Generation: 1, Task: "t", Position: 2, Role: "reviewer"},
				{Generation: 1, Task: "t", Position: 3, Role: "implementer"},
				{Generation: 1, Task: "t", Position: 4, Role: "acceptance", AgentKey: "owner"},
			})
			if !slices.Equal(agentNames(got), tc.want) {
				t.Fatalf("the names = %q, want %q", agentNames(got), tc.want)
			}
			for _, step := range got {
				if _, err := StepRunClaim("legion", "LEGION-209", PlaceRole(PlaceStep, step), step, true); err != nil {
					t.Errorf("step %d, %s, has no claim token: %v", step.Position, step.Role, err)
				}
			}
		})
	}
}

// A step names the agent its row holds, and no other: a row with no name has none. A step of the
// key owner has no name whatever it holds: its agent is the tree's architect, whose token names
// the tree, not the issue.
func TestAStepNamesTheAgentItsRowHolds(t *testing.T) {
	if got := (PlanStep{Role: "reviewer"}).AgentName(); got != "" {
		t.Errorf("AgentName = %q, want none: the row names no agent", got)
	}
	if got := (PlanStep{Role: "acceptance", AgentKey: "owner", Agent: "acceptance"}).AgentName(); got != "" {
		t.Errorf("AgentName = %q, want none: the owner is the tree's architect", got)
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

// A name a key held stays that key's across generations. Another key takes a numbered name,
// and the first key keeps its name when it returns beside the second.
func TestAKeyOfALaterGenerationTakesNoNameAnEarlierKeyHeld(t *testing.T) {
	first := ofGeneration(1, NameAgents(nil, nil, nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "tester"},
		{Task: "t", Position: 3, Role: "reviewer"},
	}))
	second := NameAgents(first, nil, nil, ofGeneration(2, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "b"},
		{Task: "t", Position: 2, Role: "tester"},
		{Task: "t", Position: 3, Role: "reviewer"},
	}))
	if want := []claim.Agent{"implementer-2", "tester", "reviewer"}; !slices.Equal(agentNames(second), want) {
		t.Fatalf("the names of generation 2 = %q, want %q: key b takes a name of its own, not implementer, which key a held", agentNames(second), want)
	}
	back := NameAgents(first, nil, nil, ofGeneration(2, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "b"},
		{Task: "t", Position: 2, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer"},
	}))
	if want := []claim.Agent{"implementer-2", "implementer", "reviewer"}; !slices.Equal(agentNames(back), want) {
		t.Fatalf("the names with key a back = %q, want %q: key a keeps implementer and key b takes a name of its own", agentNames(back), want)
	}
}

// A held key's name stays reserved without plan rows. Without that record the role name is free;
// with it a fresh agent takes a number and the returning key gets its name back.
func TestANameOnlyTheRecordHoldsIsTheKeys(t *testing.T) {
	t.Parallel()
	held := []KeyName{{Name: "implementer", AgentKey: "a", Generation: 1}}
	steps := []PlanStep{{Task: "t", Position: 1, Role: "implementer"}, {Task: "t", Position: 2, Role: "reviewer"}}
	named := NameAgents(nil, held, nil, steps)
	if got, want := agentNames(named), []claim.Agent{"implementer-2", "reviewer"}; !slices.Equal(got, want) {
		t.Fatalf("the names beside the record of key a = %q, want %q: the fresh implementer takes no name key a held", got, want)
	}
	if got, want := agentNames(NameAgents(nil, nil, nil, steps)), []claim.Agent{"implementer", "reviewer"}; !slices.Equal(got, want) {
		t.Fatalf("the names with no record = %q, want %q: the record is what keeps implementer key a's", got, want)
	}
	keyed := []PlanStep{{Task: "t", Position: 1, Role: "tester", AgentKey: "a"}, {Task: "t", Position: 2, Role: "reviewer"}}
	if got, want := agentNames(NameAgents(nil, held, nil, keyed)), []claim.Agent{"implementer", "reviewer"}; !slices.Equal(got, want) {
		t.Fatalf("the names with key a named again = %q, want %q: the key takes the name the record keeps", got, want)
	}
}

// A key's name is its newest: rows of an earlier generation that named it otherwise do not move it
// within a generation. Generation 2's default steps are named here from no earlier rows, so key a
// takes its first role, implementer; the owner's version of that generation keeps that name, and
// not the name tester that key a had in generation 1.
func TestAKeysNameIsItsNewestAcrossGenerations(t *testing.T) {
	first := ofGeneration(1, NameAgents(nil, nil, nil, []PlanStep{
		{Task: "t", Position: 1, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "implementer"},
	}))
	defaults := ofGeneration(2, NameAgents(nil, nil, nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer"},
	}))
	earlier := append(slices.Clone(first), defaults...)
	got := NameAgents(earlier, nil, nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer"},
	})
	if want := []claim.Agent{"implementer", "implementer", "reviewer"}; !slices.Equal(agentNames(got), want) {
		t.Fatalf("the names = %q, want %q: key a keeps the name its generation's default steps gave it", agentNames(got), want)
	}
}

// A dropped key's name is given to no other agent, whether pass 3 or pass 4 would give it.
// Control: ignoring key-held names gives the fresh agent the dropped key's role name.
func TestADroppedKeysNameIsTakenByNoOtherAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		first []PlanStep
		later []PlanStep
		want  []claim.Agent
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
			first := ofGeneration(1, NameAgents(nil, nil, nil, tc.first))
			got := NameAgents(first, nil, nil, tc.later)
			if !slices.Equal(agentNames(got), tc.want) {
				t.Fatalf("the names = %q, want %q", agentNames(got), tc.want)
			}
		})
	}
}

// Rows of the key owner in earlier name no agent: the owner's step of a later version still has no
// name, and no other key or step takes a name from the owner's rows.
func TestTheOwnersEarlierRowsNameNoAgent(t *testing.T) {
	earlier := ofGeneration(1, NameAgents(nil, nil, nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer"},
		{Task: "t", Position: 2, Role: "acceptance", AgentKey: "owner"},
	}))
	earlier[1].Agent = "acceptance"
	got := NameAgents(earlier, nil, nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "acceptance", AgentKey: "owner"},
	})
	if want := []claim.Agent{"implementer", ""}; !slices.Equal(agentNames(got), want) {
		t.Fatalf("the names = %q, want %q: the owner has no name whatever its earlier rows hold", agentNames(got), want)
	}
}

// A new run uses its agent's stored name across roles. Missing names use the step role's claim,
// an owner step uses the architect's claim, and an invalid stored name is refused.
func TestTheClaimAStartRunsAPlannedStepOnIsTheTokenOfTheNameItsClaimRunsOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		role claim.Role
		step PlanStep
		want claim.Token
	}{
		{"role-owned", claim.RoleImplementer, PlanStep{Task: "t", Position: 1, Role: "implementer", AgentKey: "a", Agent: "implementer"}, "legion-legion-legion-209-implementer"},
		{"keyed step of another role", claim.RoleTester, PlanStep{Task: "t", Position: 2, Role: "tester", AgentKey: "a", Agent: "implementer"}, "legion-legion-legion-209-implementer"},
		{"numbered", claim.RoleImplementer, PlanStep{Task: "t", Position: 3, Role: "implementer", Agent: "implementer-2"}, "legion-legion-legion-209-implementer-2"},
		{"reviewer", claim.RoleReviewer, PlanStep{Task: "t", Position: 4, Role: "reviewer", Agent: "reviewer"}, "legion-legion-legion-209-reviewer"},
		{"owner", claim.RoleArchitect, PlanStep{Task: "t", Position: 5, Role: "acceptance", AgentKey: "owner"}, "legion-legion-legion-209-architect"},
		{"unnamed legacy", claim.RoleTester, PlanStep{Task: "t", Position: 6, Role: "tester"}, "legion-legion-legion-209-tester"},
		{"another role's numbered name on a step of its agent's own role", claim.RoleTester, PlanStep{Task: "t", Position: 7, Role: "tester", Agent: "implementer-2"}, "legion-legion-legion-209-implementer-2"},
		{"key r's tester", claim.RoleTester, PlanStep{Task: "t", Position: 8, Role: "tester", AgentKey: "r", Agent: "tester"}, "legion-legion-legion-209-tester"},
		{"key r's reviewer named tester", claim.RoleReviewer, PlanStep{Task: "t", Position: 9, Role: "reviewer", AgentKey: "r", Agent: "tester"}, "legion-legion-legion-209-tester"},
		{"arbitrary name keeps its claim", claim.RoleImplementer, PlanStep{Task: "t", Position: 11, Role: "implementer", AgentKey: "b", Agent: "impl-b"}, "legion-legion-legion-209-impl-b"},
		{"arbitrary reviewer name keeps its claim", claim.RoleReviewer, PlanStep{Task: "t", Position: 16, Role: "reviewer", AgentKey: "ar", Agent: "rev-x"}, "legion-legion-legion-209-rev-x"},
		{"invalid stored name is refused", claim.RoleImplementer, PlanStep{Task: "t", Position: 10, Role: "implementer", Agent: "Implementer"}, ""},
<<<<<<< HEAD
		{"deployment role-owned", "checker", PlanStep{Task: "t", Position: 12, Role: "checker", AgentKey: "c", Agent: "checker"}, "legion-legion-legion-209-checker"},
		{"deployment numbered same-role", "checker", PlanStep{Task: "t", Position: 13, Role: "checker", AgentKey: "c", Agent: "checker-2"}, "legion-legion-legion-209-checker-2"},
		{"deployment cross-role", "critic", PlanStep{Task: "t", Position: 14, Role: "critic", AgentKey: "c", Agent: "checker"}, "legion-legion-legion-209-checker"},
		{"deployment cross-role numbered", "critic", PlanStep{Task: "t", Position: 15, Role: "critic", AgentKey: "c", Agent: "checker-2"}, "legion-legion-legion-209-checker-2"},
||||||| merged common ancestors
		{"deployment role-owned", "checker", PlanStep{Task: "t", Position: 12, Role: "checker", AgentKey: "c", Agent: "checker"}, "legion-legion-legion-209-checker"},
		{"deployment numbered same-role", "checker", PlanStep{Task: "t", Position: 13, Role: "checker", AgentKey: "c", Agent: "checker-2"}, "legion-legion-legion-209-checker-2"},
		{"deployment cross-role", "critic", PlanStep{Task: "t", Position: 14, Role: "critic", AgentKey: "c", Agent: "checker", OfAnotherRole: true}, "legion-legion-legion-209-critic"},
		{"deployment cross-role numbered", "critic", PlanStep{Task: "t", Position: 15, Role: "critic", AgentKey: "c", Agent: "checker-2", OfAnotherRole: true}, "legion-legion-legion-209-critic"},
=======
		{"plan role-owned", "checker", PlanStep{Task: "t", Position: 12, Role: "checker", AgentKey: "c", Agent: "checker"}, "legion-legion-legion-209-checker"},
		{"plan numbered same-role", "checker", PlanStep{Task: "t", Position: 13, Role: "checker", AgentKey: "c", Agent: "checker-2"}, "legion-legion-legion-209-checker-2"},
		{"plan cross-role", "critic", PlanStep{Task: "t", Position: 14, Role: "critic", AgentKey: "c", Agent: "checker", OfAnotherRole: true}, "legion-legion-legion-209-critic"},
		{"plan cross-role numbered", "critic", PlanStep{Task: "t", Position: 15, Role: "critic", AgentKey: "c", Agent: "checker-2", OfAnotherRole: true}, "legion-legion-legion-209-critic"},
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := StepRunClaim("legion", "LEGION-209", tc.role, tc.step, true)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Errorf("the claim of step %d = %q, %v; want %q", tc.step.Position, got, err, tc.want)
			}
		})
	}
}

// Two roles of 30 bytes or more that agree in their first 30 cut to one numbered name
// (claim.NumberedAgentName), and a version replaces the rows that showed the name held on the
// other role. A name whose stored claim holds another role is passed over all the same, since that
// claim's session is the other role's agent's. With role A, 30 r's and -a, and role B, 30 r's and
// -b: version 1 gives task t `A A`, so step 2 runs as rrr…r-2 and its claim holds A; version 2,
// `B reviewer`, replaces version 1's rows; version 3, `B B`, must not give step 2 rrr…r-2, whose
// claim would resume A's agent's session in a step of B. The control: where the claim of that name
// holds B itself, the name is free for B's agent. The fault: pass 4 read only the earlier rows, found
// rrr…r-2 held on no other role, and gave it to B's step 2.
func TestANameWhoseClaimHoldsAnotherRoleIsNotGivenToAnAgentOfALongRole(t *testing.T) {
	a, b := strings.Repeat("r", 30)+"-a", strings.Repeat("r", 30)+"-b"
	cut := claim.Agent(strings.Repeat("r", 30) + "-2")
	if claim.NumberedAgentName(claim.Role(a), 2) != cut || claim.NumberedAgentName(claim.Role(b), 2) != cut {
		t.Fatalf("the second agents of %s and %s are named %q and %q, want both %q: the case's premise", a, b,
			claim.NumberedAgentName(claim.Role(a), 2), claim.NumberedAgentName(claim.Role(b), 2), cut)
	}
	token, err := claim.AgentToken("legion", "LEGION-208", cut)
	if err != nil {
		t.Fatal(err)
	}
	v2 := NameAgents(nil, nil, nil, []PlanStep{
		{Generation: 1, Task: "t", Position: 1, Role: b},
		{Generation: 1, Task: "t", Position: 2, Role: "reviewer"},
	})
	v3 := []PlanStep{
		{Generation: 1, Task: "t", Position: 1, Role: b},
		{Generation: 1, Task: "t", Position: 2, Role: b},
	}
	for _, tc := range []struct {
		name  string
		holds string
		taken bool
	}{
		{name: "the claim holds the other role", holds: a},
		{name: "control: the claim holds the step's own role", holds: b, taken: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := NameClaimsOf([]IssueClaim{{Token: token, Role: claim.Role(tc.holds), SessionAgent: "step:2:t"}})
			got := NameAgents(v2, nil, claims, v3)
			if taken := got[1].Agent == cut; taken != tc.taken {
				t.Errorf("version 3's step 2, of %s, beside the claim %s of %s: name %q, want %s taken = %v", b, cut, tc.holds,
					got[1].Agent, cut, tc.taken)
			}
		})
	}
}

// A name the lasting record (plan_key_names, KeyNames) holds for a key stays that key's even when
// no earlier row names the key and no claim records its session yet: a step with no key or another
// key takes a numbered name of its own, and the key takes its held name when it returns.
func TestANameTheLastingRecordHoldsForAKeyIsKeptForThatKey(t *testing.T) {
	held := []KeyName{{Name: "implementer", AgentKey: "k", Generation: 1}}
	v2 := NameAgents(nil, held, nil, []PlanStep{
		{Generation: 1, Task: "a", Position: 1, Role: "implementer"},
		{Generation: 1, Task: "a", Position: 2, Role: "reviewer"},
	})
	if want := []claim.Agent{"implementer-2", "reviewer"}; !slices.Equal(agentNames(v2), want) {
		t.Fatalf("version 2 beside held key k: names %q, want %q", agentNames(v2), want)
	}
	v3 := NameAgents(v2, held, nil, []PlanStep{
		{Generation: 1, Task: "a", Position: 1, Role: "implementer", AgentKey: "k"},
		{Generation: 1, Task: "a", Position: 2, Role: "reviewer"},
	})
	if want := []claim.Agent{"implementer", "reviewer"}; !slices.Equal(agentNames(v3), want) {
		t.Fatalf("key k back beside held record: names %q, want %q", agentNames(v3), want)
	}
}

// A planned step's claim is named by its stored name, however it is spelled, where the step is of
// its key's claim across roles. The owner has no plan agent name; an unplanned place names its role.
func TestPlaceAgentsNamesTheClaimThatRunsTheStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		step      PlanStep
		planned   bool
		role      claim.Role
		want      claim.Agent
		wantClaim claim.Agent
	}{
		{"role-owned", PlanStep{Task: "t", Position: 1, Role: "implementer", Agent: "implementer"}, true, claim.RoleImplementer, "implementer", "implementer"},
		{"reviewer", PlanStep{Task: "t", Position: 2, Role: "reviewer", Agent: "reviewer"}, true, claim.RoleReviewer, "reviewer", "reviewer"},
		{"numbered", PlanStep{Task: "t", Position: 3, Role: "implementer", Agent: "implementer-2"}, true, claim.RoleImplementer, "implementer-2", "implementer-2"},
		{"keyed step of another role", PlanStep{Task: "t", Position: 4, Role: "tester", AgentKey: "a", Agent: "implementer"}, true, claim.RoleTester, "implementer", "implementer"},
		{"another role's numbered name on a step of its agent's own role", PlanStep{Task: "t", Position: 5, Role: "tester", Agent: "implementer-2"}, true, claim.RoleTester, "implementer-2", "implementer-2"},
		{"owner", PlanStep{Task: "t", Position: 6, Role: "acceptance", AgentKey: "owner"}, true, claim.RoleArchitect, "", ""},
		{"unnamed legacy", PlanStep{Task: "t", Position: 7, Role: "implementer"}, true, claim.RoleImplementer, "", ""},
		{"key r's reviewer named tester", PlanStep{Task: "t", Position: 8, Role: "reviewer", AgentKey: "r", Agent: "tester"}, true, claim.RoleReviewer, "tester", "tester"},
		{"arbitrary name keeps its claim", PlanStep{Task: "t", Position: 9, Role: "implementer", AgentKey: "b", Agent: "impl-b"}, true, claim.RoleImplementer, "impl-b", "impl-b"},
<<<<<<< HEAD
		{"deployment role-owned", PlanStep{Task: "t", Position: 10, Role: "checker", AgentKey: "c", Agent: "checker"}, true, "checker", "checker", "checker"},
		{"deployment numbered same-role", PlanStep{Task: "t", Position: 11, Role: "checker", AgentKey: "c", Agent: "checker-2"}, true, "checker", "checker-2", "checker-2"},
		{"deployment cross-role", PlanStep{Task: "t", Position: 12, Role: "critic", AgentKey: "c", Agent: "checker"}, true, "critic", "checker", "checker"},
		{"deployment cross-role numbered", PlanStep{Task: "t", Position: 13, Role: "critic", AgentKey: "c", Agent: "checker-2"}, true, "critic", "checker-2", "checker-2"},
||||||| merged common ancestors
		{"deployment role-owned", PlanStep{Task: "t", Position: 10, Role: "checker", AgentKey: "c", Agent: "checker"}, true, "checker", "checker", "checker"},
		{"deployment numbered same-role", PlanStep{Task: "t", Position: 11, Role: "checker", AgentKey: "c", Agent: "checker-2"}, true, "checker", "checker-2", "checker-2"},
		{"deployment cross-role", PlanStep{Task: "t", Position: 12, Role: "critic", AgentKey: "c", Agent: "checker", OfAnotherRole: true}, true, "critic", "checker", "critic"},
		{"deployment cross-role numbered", PlanStep{Task: "t", Position: 13, Role: "critic", AgentKey: "c", Agent: "checker-2", OfAnotherRole: true}, true, "critic", "checker-2", "critic"},
=======
		{"plan role-owned", PlanStep{Task: "t", Position: 10, Role: "checker", AgentKey: "c", Agent: "checker"}, true, "checker", "checker", "checker"},
		{"plan numbered same-role", PlanStep{Task: "t", Position: 11, Role: "checker", AgentKey: "c", Agent: "checker-2"}, true, "checker", "checker-2", "checker-2"},
		{"plan cross-role", PlanStep{Task: "t", Position: 12, Role: "critic", AgentKey: "c", Agent: "checker", OfAnotherRole: true}, true, "critic", "checker", "critic"},
		{"plan cross-role numbered", PlanStep{Task: "t", Position: 13, Role: "critic", AgentKey: "c", Agent: "checker-2", OfAnotherRole: true}, true, "critic", "checker-2", "critic"},
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
		{"merge", PlanStep{}, false, claim.RoleMerger, "merger", "merger"},
		{"unplanned acceptance", PlanStep{}, false, claim.RoleArchitect, "architect", "architect"},
		{"unplanned implementation", PlanStep{}, false, claim.RoleImplementer, "implementer", "implementer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent, claimAgent := PlaceAgents(tc.step, tc.planned, tc.role)
			if agent != tc.want || claimAgent != tc.wantClaim {
				t.Errorf("the place's agents = (%q, %q), want (%q, %q)", agent, claimAgent, tc.want, tc.wantClaim)
			}
			if got := PlaceAgent(tc.step, tc.planned, tc.role); got != agent {
				t.Errorf("the plan agent = %q, want %q", got, agent)
			}
		})
	}
}

// threeImplementers is a plan of three tasks, each with one implementer step and no key.
var threeImplementers = []PlanStep{
	{Task: "a", Position: 1, Role: "implementer"},
	{Task: "b", Position: 1, Role: "implementer"},
	{Task: "c", Position: 1, Role: "implementer"},
}

// Three tasks with no keys take implementer, implementer-2 and implementer-3. A later version
// keeps b's and c's names after removing a. Keys also take the first free numbered name.
//
// Its control for an agent of a key: pass 4's `default: give(agent, numbered(step.Role))` split
// into `case agent.Key == "" && noKey[name]: give(agent, numbered(step.Role))` and
// `default: give(agent, "")`, under which key m of the first row and key n have no name.
func TestEachSecondAgentOfARoleTakesANumberedName(t *testing.T) {
	t.Parallel()
	named := NameAgents(nil, nil, nil, threeImplementers)
	if got, want := agentNames(named), []claim.Agent{"implementer", "implementer-2", "implementer-3"}; !slices.Equal(got, want) {
		t.Fatalf("the names of three tasks of one implementer each = %q, want %q", got, want)
	}
	later := NameAgents(ofGeneration(1, named), nil, nil, threeImplementers[1:])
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
		keyed := NameAgents(nil, nil, nil, tc.steps)
		if got := agentNames(keyed); !slices.Equal(got, tc.want) {
			t.Fatalf("%s: the names = %q, want %q: a key takes its role's name where it is free, and the role's first free numbered name where it is taken", tc.name, got, tc.want)
		}
	}
}

// exampleSteps is the steps of the spec's example plan, in the order of
// its tasks: a and b run `implementer reviewer` with no key, c and d `implementer:cd reviewer:r`,
// and e `tester`.
var exampleSteps = []PlanStep{
	{Task: "a", Position: 1, Role: "implementer"}, {Task: "a", Position: 2, Role: "reviewer"},
	{Task: "b", Position: 1, Role: "implementer"}, {Task: "b", Position: 2, Role: "reviewer"},
	{Task: "c", Position: 1, Role: "implementer", AgentKey: "cd"}, {Task: "c", Position: 2, Role: "reviewer", AgentKey: "r"},
	{Task: "d", Position: 1, Role: "implementer", AgentKey: "cd"}, {Task: "d", Position: 2, Role: "reviewer", AgentKey: "r"},
	{Task: "e", Position: 1, Role: "tester"},
}

// The example's unkeyed agents and keys each take the next free name, and a later version keeps
// the names after removing a. Control: naming only unkeyed agents leaves cd and r unnamed.
func TestTheExamplePlanNamesEachKeyTheNextFreeNameOfItsRole(t *testing.T) {
	t.Parallel()
	named := NameAgents(nil, nil, nil, exampleSteps)
	want := []claim.Agent{"implementer", "reviewer", "implementer-2", "reviewer-2", "implementer-3", "reviewer-3", "implementer-3", "reviewer-3", "tester"}
	if got := agentNames(named); !slices.Equal(got, want) {
		t.Fatalf("the names of the example plan = %q, want %q", got, want)
	}
	withoutA := NameAgents(ofGeneration(1, named), nil, nil, exampleSteps[2:])
	if got := agentNames(withoutA); !slices.Equal(got, want[2:]) {
		t.Fatalf("the names of a later version that removes task a = %q, want %q, the names they had", got, want[2:])
	}
}

// A numbered name a key's lasting record holds is not free for another agent: key k holds
// implementer-2, so three unkeyed implementers take implementer, implementer-3 and implementer-4.
// Control: ignoring the held names gives the second implementer the key's implementer-2.
func TestANumberedNameIsOneNoKeyAgentOrRoleHolds(t *testing.T) {
	t.Parallel()
	held := []KeyName{{Name: "implementer-2", AgentKey: "k", Generation: 1}}
	if got, want := agentNames(NameAgents(nil, held, nil, threeImplementers)), []claim.Agent{"implementer", "implementer-3", "implementer-4"}; !slices.Equal(got, want) {
		t.Fatalf("the names beside key k's implementer-2 = %q, want %q", got, want)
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
	first := ofGeneration(1, NameAgents(nil, nil, nil, steps))
	if got, want := agentNames(first), []claim.Agent{"planner", "implementer", "tester", "reviewer", ""}; !slices.Equal(got, want) {
		t.Fatalf("the names of a plan of one task = %q, want %q", got, want)
	}
	later := NameAgents(first, nil, nil, []PlanStep{
		{Task: "t", Position: 1, Role: "tester"},
		{Task: "t", Position: 2, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer", AgentKey: "b"},
	})
	if got, want := agentNames(later), []claim.Agent{"tester-2", "tester", "reviewer"}; !slices.Equal(got, want) {
		t.Fatalf("the names of a later version of one task = %q, want %q: the fresh tester takes no name key a holds", got, want)
	}
}

// Each unkeyed implementer of three tasks runs on the claim of the name NameAgents gives it.
// Control: using the role's own claim for a numbered agent collapses the second and third claims.
func TestEachSecondAgentOfARoleRunsInItsNamesClaim(t *testing.T) {
	t.Parallel()
	const project, key = "legion", "LEGION-208"
	// The named steps are the rows of version 1 of key's plan at generation 1 (PutPlan refuses a
	// step of another issue or generation).
	named := NameAgents(nil, nil, nil, threeImplementers)
	for i := range named {
		named[i].Issue, named[i].Generation = key, 1
	}
	records := NewStore()
	st := migratedStore(t)
	ctx := t.Context()
	want := []claim.Token{
		"legion-legion-legion-208-implementer",
		"legion-legion-legion-208-implementer-2",
		"legion-legion-legion-208-implementer-3",
	}
	inTx(t, st, func(tx pgx.Tx) {
		var tasks []PlanTask
		for _, step := range named {
			tasks = append(tasks, PlanTask{Issue: key, Generation: 1, Task: step.Task, PlanVersion: 1, BlockText: "Implement " + step.Task + ".", State: TaskWaiting})
		}
		putPlan(t, tx, PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: planAuthor,
			Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}, tasks, named)
		for i, step := range named {
			got, err := StepRunClaim(project, key, claim.RoleImplementer, step, true)
			must(t, err)
			if got != want[i] {
				t.Fatalf("the start claim of task %s = %q; want %q", step.Task, got, want[i])
			}
			agent, claimAgent := PlaceAgents(step, true, claim.RoleImplementer)
			if _, name, _ := got.Cut(); name != agent || name != claimAgent {
				t.Errorf("claim %q has name %q; the place names (%q, %q)", got, name, agent, claimAgent)
			}
			place := StepPlace{Task: step.Task, Kind: PlaceStep, Place: step.Position}
			run, err := records.StartRun(ctx, tx, taskOf(t, tx, key, 1, step.Task).ID, place.TaskPlace(), runStart(place, got, planGivenAt))
			must(t, err)
			worker, found, err := records.RunOfClaim(ctx, tx, key, 1, got)
			must(t, err)
			if !found || worker.Ref != run.Ref || worker.Claim != got {
				t.Errorf("the stored worker of task %s = %+v, found %t; want its own run %+v", step.Task, worker, found, run.Ref)
			}
		}
	})
}
