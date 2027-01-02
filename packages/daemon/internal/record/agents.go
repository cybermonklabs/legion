package record

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
)

type NameClaims map[claim.Agent]NameClaim

type NameClaim struct {
	Role claim.Role
	Key  string
}

func NameClaimsOf(claims []IssueClaim) NameClaims {
	named := NameClaims{}
	for _, c := range claims {
		_, name, ok := c.Token.Cut()
		if !ok {
			continue
		}
		held := NameClaim{Role: c.Role}
		if key, keyed := c.SessionAgent.Key(); keyed && !(plan.Agent{Key: key}).Owner() {
			held.Key = key
		}
		named[name] = held
	}
	return named
}

type KeyName struct {
	Name       claim.Agent
	AgentKey   string
	Generation uint64
}

func NameAgents(earlier []PlanStep, held []KeyName, claims NameClaims, steps []PlanStep) []PlanStep {
	named := slices.Clone(steps)
	inOrder := named
	if !slices.IsSortedFunc(named, stepOrder) {
		inOrder = slices.SortedStableFunc(slices.Values(named), stepOrder)
	}
	keyNames := map[string]claim.Agent{}
	lastHolder := map[claim.Agent]string{}
	keyHeld := func(name claim.Agent) bool {
		_, ok := lastHolder[name]
		return ok
	}
	keepFor := func(key string, name claim.Agent) {
		if _, ok := keyNames[key]; !ok {
			keyNames[key] = name
		}
		if _, ok := lastHolder[name]; !ok {
			lastHolder[name] = key
		}
	}
	heldOn := map[claim.Agent]map[string]bool{}
	holdOn := func(name claim.Agent, role string) {
		if heldOn[name] == nil {
			heldOn[name] = map[string]bool{}
		}
		heldOn[name][role] = true
	}
	for _, row := range earlier {
		name := row.AgentName()
		if name == "" {
			continue
		}
		if agent := row.PlanAgent(); agent.Key != "" {
			keyNames[agent.Key] = name
			lastHolder[name] = agent.Key
		}
		holdOn(name, row.Role)
	}
	heldOnAnotherRole := func(name claim.Agent, role string) bool {
		for held := range heldOn[name] {
			if held != role {
				return true
			}
		}
		return false
	}
	for _, h := range held {
		if h.AgentKey == "" || h.Name == "" || (plan.Agent{Key: h.AgentKey}).Owner() {
			continue
		}
		keepFor(h.AgentKey, h.Name)
	}
	for _, name := range slices.Sorted(maps.Keys(claims)) {
		held := claims[name]
		holdOn(name, string(held.Role))
		if held.Key == "" {
			continue
		}
		keepFor(held.Key, name)
	}
	names := map[plan.Agent]claim.Agent{}
	taken := map[claim.Agent]bool{}
	give := func(agent plan.Agent, name claim.Agent) {
		names[agent] = name
		if name != "" {
			taken[name] = true
		}
	}
	for _, step := range inOrder {
		agent := step.PlanAgent()
		if _, done := names[agent]; done {
			continue
		}
		if agent.Owner() {
			give(agent, "")
		} else if name, ok := keyNames[agent.Key]; ok && lastHolder[name] == agent.Key {
			give(agent, name)
		}
	}
	for _, step := range inOrder {
		agent := step.PlanAgent()
		if agent.Key != "" {
			continue
		}
		if name := earlierPlaceName(earlier, step); name != "" && !taken[name] && !keyHeld(name) {
			give(agent, name)
		}
	}
	for _, step := range inOrder {
		agent := step.PlanAgent()
		if _, ok := names[agent]; ok {
			continue
		}
		name := claim.RoleAgentName(claim.Role(step.Role))
		for n := claim.FirstAgentNumber; taken[name] || keyHeld(name) ||
			heldOnAnotherRole(name, step.Role); n++ {
			name = claim.NumberedAgentName(claim.Role(step.Role), n)
		}
		give(agent, name)
	}
	for i := range named {
		named[i].Agent = names[named[i].PlanAgent()]
	}
	return named
}

func stepOrder(a, b PlanStep) int {
	return cmp.Or(strings.Compare(a.Task, b.Task), cmp.Compare(a.Position, b.Position))
}

func earlierPlaceName(earlier []PlanStep, step PlanStep) claim.Agent {
	for i := len(earlier) - 1; i >= 0; i-- {
		row := earlier[i]
		if row.AgentKey == "" && row.Task == step.Task && row.Position == step.Position && row.Role == step.Role {
			return row.AgentName()
		}
	}
	return ""
}
