package record

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Each agent of a version gets one name, the last part of its claim token: the steps of one key
// share it, a step with no key gets the role it is on, and the owner gets none, since its claim is
// an architect's, the issue's own (OwnerClaim). A later version keeps the name a key already has,
// and an agent beside it that would take the same name gets a name of its own, `implementer-2`.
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
		t.Errorf("the fresh step 1 of version 2: name %q, want implementer-2, a name of its own", v2[0].Agent)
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
// the owner's. The start's claim rule (StepRunClaim) must still name a valid token. The control:
// rows that hold names still give them to the steps at their places. The fault: pass 3 gave each
// step at the place of such a row the empty name.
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

// A name a key held is that key's alone, in every later version and generation: generation 1 names
// key a implementer, and generation 2's version gives the implementer's step to key b, which takes a
// name of its own, implementer-2, so it runs in no claim and no session of key a's. The steps of
// generation 2 are named from the rows of generation 1, so the name is kept across the generation.
// When key a comes back in generation 2 beside key b, key a keeps implementer and key b again takes
// implementer-2. The fault: key b, a key of the later generation, takes implementer, the name key a
// held in the earlier one.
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

// The claim a start runs a planned step on is the token of the name PlaceAgents gives its claim
// (StepRunClaim): the agent's own name where it is of the step's role — the role's own
// name or a numbered name of it — and the step's role's own name where the agent is of another role
// (a keyed agent's step of another role) or a name outside the agent grammar, so a keyed agent's
// steps of two roles are two claims and a second agent of a role is one of its own. The key owner's
// step names no agent, so it runs on the role's own token, which for the accepting place is the
// issue's own architect's (record.OwnerClaim).
func TestTheClaimAStartRunsAPlannedStepOnIsTheTokenOfTheNameItsClaimRunsOn(t *testing.T) {
	for _, tc := range []struct {
		role claim.Role
		step PlanStep
		want claim.Token
	}{
		{claim.RoleImplementer, PlanStep{Task: "t", Position: 1, Role: "implementer", AgentKey: "a", Agent: "implementer"}, "legion-legion-legion-209-implementer"},
		{claim.RoleTester, PlanStep{Task: "t", Position: 2, Role: "tester", AgentKey: "a", Agent: "implementer"}, "legion-legion-legion-209-tester"},
		{claim.RoleImplementer, PlanStep{Task: "t", Position: 3, Role: "implementer", Agent: "implementer-2"}, "legion-legion-legion-209-implementer-2"},
		{claim.RoleReviewer, PlanStep{Task: "t", Position: 4, Role: "reviewer", Agent: "reviewer"}, "legion-legion-legion-209-reviewer"},
		{claim.RoleArchitect, PlanStep{Task: "t", Position: 5, Role: "acceptance", AgentKey: "owner"}, "legion-legion-legion-209-architect"},
	} {
		got, err := StepRunClaim("legion", "LEGION-209", tc.role, tc.step, true)
		if err != nil || got != tc.want {
			t.Errorf("the start's claim of step %d = %q, %v; want %q", tc.step.Position, got, err, tc.want)
		}
	}
	// A name outside the agent grammar is of no role (claim.AgentOfRole), so the step runs on its
	// role's own claim, as a keyed agent of another role does, and the step's token is well-formed.
	if got, err := StepRunClaim("legion", "LEGION-209", claim.RoleImplementer, PlanStep{Task: "t", Position: 1, Role: "implementer", Agent: "Implementer"}, true); err != nil || got != "legion-legion-legion-209-implementer" {
		t.Errorf("the start's claim of a step named outside the agent grammar = %q, %v; want the role's own token, as an agent of no role", got, err)
	}
}

// A step's claim is the issue's own architect's for a step of the key owner, the owner by rule
// (OwnerClaim), whatever role the step's work is and whatever role the start names for it, since
// its agent has no name on the issue; and the token of its agent's name on the issue otherwise.
// The start of `tester:owner` names the tester as the role it enters and that of `acceptance:owner`
// the acceptance, and each runs on LEGION-209's architect, as the start of the owner's step named
// by the architect does.
//
// The control: StepRunClaim reading the owner's key only where the role named is the architect
// gives `tester:owner` the tester's own token.
func TestStepTokenIsTheOwnersForTheOwnerAndItsAgentsOtherwise(t *testing.T) {
	for _, tc := range []struct {
		role claim.Role
		step PlanStep
		want claim.Token
	}{
		{claim.RoleImplementer, PlanStep{Task: "t", Position: 1, Role: "implementer", AgentKey: "a", Agent: "implementer"}, "legion-legion-legion-209-implementer"},
		{claim.RoleReviewer, PlanStep{Task: "t", Position: 2, Role: "reviewer", Agent: "reviewer"}, "legion-legion-legion-209-reviewer"},
		{claim.RoleTester, PlanStep{Task: "t", Position: 3, Role: "tester", AgentKey: "owner"}, "legion-legion-legion-209-architect"},
		{claim.RoleAcceptance, PlanStep{Task: "t", Position: 4, Role: "acceptance", AgentKey: "owner"}, "legion-legion-legion-209-architect"},
		{claim.RoleArchitect, PlanStep{Task: "t", Position: 4, Role: "acceptance", AgentKey: "owner"}, "legion-legion-legion-209-architect"},
	} {
		got, err := StepRunClaim("legion", "LEGION-209", tc.role, tc.step, true)
		if err != nil || got != tc.want {
			t.Errorf("the claim of step %d, %s, entered as %s = %q, %v; want %q", tc.step.Position, tc.step.Role, tc.role, got, err, tc.want)
		}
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

// PlaceAgents names the agent whose claim runs each step (its claimAgent), which the design news
// record and its holders key by (RunningStep.RunsAsAgent). Under the plan `implementer reviewer
// implementer`, step 1 runs in the implementer role's own claim and names implementer, and step 3
// runs in a second agent's claim and names implementer-2, so their design news is recorded apart,
// each on its own claim's session. A keyed agent that works a step of another role runs it on that
// role's own claim until its re-role lands: the tester step of `implementer:a tester:a reviewer`,
// worked by key a's agent implementer, names tester, its role's own, not implementer, which stays
// the plan's name of that step's agent (PlaceAgents' agent, RunningStep.Agent). The key owner's
// step names none. Every place no plan step works — the merge, and the accepting place of a run
// with no plan rows — names the role of that place (PlaceRole). The control: a claim name that
// read the stored name on every step would name the tester step implementer, another role's claim,
// so its news would be kept with the implementer's, and would give both implementer steps one name.
func TestPlaceAgentsNamesTheClaimThatRunsTheStep(t *testing.T) {
	claimOf := func(step PlanStep, planned bool, role claim.Role) claim.Agent {
		_, claimAgent := PlaceAgents(step, planned, role)
		return claimAgent
	}
	named := NameAgents(nil, nil, nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer"},
		{Task: "t", Position: 2, Role: "reviewer"},
		{Task: "t", Position: 3, Role: "implementer"},
	})
	want := []claim.Agent{"implementer", "reviewer", "implementer-2"}
	for i, step := range named {
		if got := claimOf(step, true, claim.Role(step.Role)); got != want[i] {
			t.Errorf("step %d (%s) names %q, want %q: the agent whose claim runs it", step.Position, step.Role, got, want[i])
		}
	}
	keyed := NameAgents(nil, nil, nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer", AgentKey: "a"},
		{Task: "t", Position: 2, Role: "tester", AgentKey: "a"},
		{Task: "t", Position: 3, Role: "reviewer"},
	})
	if agent, claimAgent := PlaceAgents(keyed[1], true, claim.RoleTester); claimAgent != claim.Agent(claim.RoleTester) || agent != claim.Agent(claim.RoleImplementer) {
		t.Errorf("the tester step of key a (named implementer, of another role) names the claim %q and the plan's agent %q, want tester, its role's own, and implementer: a keyed agent of another role runs on its role's own claim, and the plan names it as its key's agent", claimAgent, agent)
	}
	if got := claimOf(PlanStep{Task: "t", Position: 1, Role: "architect", AgentKey: "owner"}, true, claim.RoleArchitect); got != "" {
		t.Errorf("the key owner's step names %q, want none", got)
	}
	// A planned step stored with no name, as a release before the agent column wrote and as a default
	// step a key held the name of is stored, runs on its role's own claim, named for its role: its
	// worker's design news is kept on the record of its role, never on the issue's own.
	if got := claimOf(PlanStep{Task: "t", Position: 1, Role: "implementer"}, true, claim.RoleImplementer); got != claim.Agent(claim.RoleImplementer) {
		t.Errorf("a planned step stored with no name names %q, want implementer, its role's own", got)
	}
	// Every place no plan step works names the role of that place, as that role's own claim token
	// names it: the merge names the merger, and the accepting place of a run with no plan rows names
	// the issue's own architect.
	if got := claimOf(PlanStep{}, false, claim.RoleMerger); got != claim.Agent(claim.RoleMerger) {
		t.Errorf("the merge of a run names %q, want the merger, the role of merging", got)
	}
	if got := claimOf(PlanStep{}, false, claim.RoleArchitect); got != claim.Agent(claim.RoleArchitect) {
		t.Errorf("the accepting place of a run with no plan rows names %q, want the architect", got)
	}
}
