package record

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A fresh attester takes the first numbered name absent from every generation's steps, lasting
// key names, stored claims and runs' claims. Same-role names and the replaced step's former name
// are reserved too: unlike ordinary naming, freshness never recycles them.
// One-site control in agents.go:
// old: 		reserved[step.Agent] = true
// new: 		reserved[step.Agent] = false
// The earlier-step assertion fails with "a fresh name must skip every recorded identity".
func TestFreshAgentNameReservesStepsKeysClaimsAndRuns(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleReviewer, claim.Role(strings.Repeat("r", 32))} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			name := func(n int) claim.Agent { return claim.NumberedAgentName(role, n) }
			own := claim.RoleAgentName(role)
			former := PlanStep{Generation: 1, Task: "judged", Position: 2, Role: string(role), Agent: name(2)}
			earliest := []PlanStep{former, {Generation: 0, Task: "old", Position: 1, Role: string(role), Agent: own}}
			held := []KeyName{{Name: name(3), AgentKey: "absent-key", Generation: 2}}
			claims := NameClaims{name(4): {Role: role}}
			token, err := claim.AgentToken("legion", "LEGION-208", name(5))
			if err != nil {
				t.Fatal(err)
			}
			runs := []Run{{Claim: token}}
			for _, tc := range []struct {
				name    string
				earlier []PlanStep
				held    []KeyName
				claims  NameClaims
				runs    []Run
				want    claim.Agent
			}{
				{"no history still uses a numbered name", nil, nil, nil, nil, name(2)},
				{"earlier step including its own former name", earliest, nil, nil, nil, name(3)},
				{"lasting key without a step", nil, []KeyName{{Name: name(2)}}, nil, nil, name(3)},
				{"claim without a step or key", nil, nil, NameClaims{name(2): {Role: role}}, nil, name(3)},
				{"run without a step or claim", nil, nil, nil, []Run{{Claim: claim.Token("legion-legion-legion-208-" + string(name(2)))}}, name(3)},
				{"every source together", earliest, held, claims, runs, name(6)},
				{"first hole rather than highest number", []PlanStep{{Agent: name(3)}}, nil, nil, nil, name(2)},
			} {
				if got := FreshAgentName(role, tc.earlier, tc.held, tc.claims, tc.runs); got != tc.want {
					t.Errorf("a fresh name must skip every recorded identity: %s = %s, want %s", tc.name, got, tc.want)
				}
			}
			if !reflect.DeepEqual(earliest[0], former) || held[0].Name != name(3) || claims[name(4)].Role != role || runs[0].Claim != token {
				t.Fatal("choosing a fresh name must not change its inputs")
			}
		})
	}
}

// Ordinary naming keeps a replaced keyless step's fresh name on a text-only version, without
// assigning that fresh name to the declared key. The declared key keeps its earlier name.
// One-site control in agents.go:
// old: 		if name := earlierPlaceName(earlier, step); name != "" && !taken[name] && !keyHeld(name) {
// new: 		if name := earlierPlaceName(earlier, step); name != "" && step.DeclaredKey == "" && !taken[name] && !keyHeld(name) {
// The naming assertion fails with "ordinary naming must keep the fresh keyless step's name".
func TestNameAgentsKeepsAFreshKeylessStepBesideItsDeclaredKey(t *testing.T) {
	t.Parallel()
	replaced := PlanStep{Generation: 2, Task: "a", Position: 2, Role: "reviewer", Agent: "reviewer-4", DeclaredKey: "judge"}
	earlier := []PlanStep{
		{Generation: 1, Task: "a", Position: 2, Role: "reviewer", AgentKey: "judge", Agent: "reviewer"},
		replaced,
	}
	steps := []PlanStep{replaced, {Generation: 2, Task: "b", Position: 1, Role: "reviewer", AgentKey: "judge"}}
	before := slices.Clone(steps)
	got := NameAgents(earlier, []KeyName{{Name: "reviewer", AgentKey: "judge", Generation: 1}}, nil, steps)
	if got[0].Agent != "reviewer-4" || got[0].AgentKey != "" || got[0].DeclaredKey != "judge" || got[1].Agent != "reviewer" {
		t.Fatalf("ordinary naming must keep the fresh keyless step's name: %+v", got)
	}
	if !slices.Equal(steps, before) {
		t.Fatal("ordinary naming must copy the supplied steps")
	}
}
