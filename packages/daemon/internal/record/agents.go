package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// NameAgents is steps, copied, with the name of each step's agent (PlanStep.Agent) given: the one
// rule of a name a plan's write gives, which reads no store of its own. earlier is every plan_steps
// row of the issue, of every generation (PlanStepsOf), read before the version's steps are
// written, since the write deletes the steps of each task it gives; held is the lasting record of
// every name a key held on the issue (KeyNames), which outlives the rows. Both are required, and a
// caller with no history passes nil for each: a writer that could leave held out would reserve the
// names by the rows alone, and a name whose rows went would be given to another agent. Every
// writer of steps names them so: an owner's version (workflow's versionRefusal) and the project's
// default steps a run with no plan takes (workflow's defaultRows). It names in four passes, in
// this order, so that a key the version names never changes its name and no two agents of the
// version share one.
//
// A name a key held is that key's alone, in every later version and generation, whatever release
// wrote the rows (keyNamesHeld, from earlier and held by one rule): no step with no key and no other
// key takes it, so no agent but that key ever runs in the name's claim and resumes its session. A
// key the version no longer names keeps its name for its return; an agent with no key that would
// have taken it is left with no name, and an agent of another key takes a numbered name (pass 4).
//
//  1. A step of the key owner has no name: its agent is the issue's own architect, the owner of its
//     acceptance (OwnerClaim), whose token ends in the architect's role and no name of the plan.
//  2. Each other key that an earlier row names takes the name of its newest such row, where it is
//     the key that holds that name (keyNamesHeld answers both) and no agent named
//     before it in this pass took it; otherwise it keeps no name. Every such key is named before
//     any other pass gives a name.
//  3. Each step with no key takes the name of the latest earlier row of its task, place and role
//     with no key, where that row holds a name, unless pass 2 or an earlier step of this pass gave
//     that name, or a key holds it. A row with no name, such as one a daemon of the release before
//     wrote beside this release's on one database, gives none, and pass 4 names the step.
//  4. Each agent still with no name, in the order of its first step, takes the role of that first
//     step (RoleName), where no agent of steps has that name and no other key holds it. Otherwise
//     it takes instead the role's first free numbered name (claim.NumberedAgentName: `<role>-2`,
//     `<role>-3`, …), the name of the second agent of a role, such as the implementer of each of
//     three tasks, where it is an agent of a key, or an agent with no key whose role's name another
//     agent of steps took and no key held in an earlier version: free where no agent of steps has
//     it, no key holds it and no step of steps is on a role of that name. So the names do not
//     depend on the order a plan lists its tasks in. In the spec's example plan, where tasks a and
//     b run `implementer reviewer` with no key and c and d `implementer:cd reviewer:r`, key cd is
//     implementer-3 beside a's implementer and b's implementer-2, and key r is reviewer-3; listed
//     c first, key cd is implementer and key r reviewer, a's agents implementer-2 and reviewer-2,
//     and b's implementer-3 and reviewer-3. A numbered name a key takes is that key's as any name
//     a key held is (keyNamesHeld), so pass 2 gives it back in each later version.
//     NumberedAgentName cuts a long role so that the name stays of the role grammar and within its
//     32 bytes, as claim.AgentToken takes it, and two roles it cuts to one name give that name to
//     one agent, since a name an agent took is not free.
//
// An agent left with no name would take a name a key holds: a key whose earlier name another key
// holds now (pass 2), or an agent with no key whose role's name a key held in an earlier version,
// since this release gives an agent with no key a numbered name only beside an agent of this
// version that took its role's name (pass 4). So the caller refuses, before it writes anything, an
// owner's version in which such an agent has a step in a task the version writes anew
// (UnnamedAgents, workflow's versionRefusal); a task the version keeps keeps its stored steps and
// their names, one stored with no name among them. The project's default steps cannot be refused,
// so their write stores such an agent with no name (workflow's defaultRows), as a row a daemon of
// the release before wrote is stored, and pass 3 gives no step the empty name of such a row.
//
// On an issue whose plans name no key but the owner's, every step with no key is named for its
// role, by the role's own name or a numbered name of it: pass 3 finds the name its place had, which
// pass 4 gave it for its role, and pass 4 names the rest, a step whose place's latest row holds no
// name among them.
//
// The steps of one key are one agent (PlanStep.PlanAgent), so they share one name in every task.
func NameAgents(earlier, steps []PlanStep, held []KeyName) []PlanStep {
	named := slices.Clone(steps)
	keyNames, holders := keyNamesHeld(earlier, held)
	names := map[plan.Agent]claim.Agent{}
	taken := map[claim.Agent]bool{}
	// noKey is each name given to an agent with no key.
	noKey := map[claim.Agent]bool{}
	give := func(agent plan.Agent, name claim.Agent) {
		names[agent] = name
		if name != "" {
			taken[name] = true
			noKey[name] = agent.Key == ""
		}
	}
	// heldByAnother is whether a key other than key holds name.
	heldByAnother := func(name claim.Agent, key string) bool {
		holder, held := holders[name]
		return held && holder != key
	}
	// roles is the name of each role a step is on (RoleName), which no numbered name takes.
	roles := map[claim.Agent]bool{}
	for _, step := range named {
		roles[RoleName(step.Role)] = true
	}
	// numbered is the first numbered name of role (claim.NumberedAgentName, from
	// claim.FirstAgentNumber) that no agent took, no key holds and no step's role is.
	numbered := func(role string) claim.Agent {
		for n := claim.FirstAgentNumber; ; n++ {
			if name := claim.NumberedAgentName(claim.Role(role), n); !taken[name] && !heldByAnother(name, "") && !roles[name] {
				return name
			}
		}
	}
	for _, step := range named {
		agent := step.PlanAgent()
		if _, done := names[agent]; done {
			continue
		}
		if agent.Owner() {
			give(agent, "")
			continue
		}
		name, ok := keyNames[agent.Key]
		switch {
		case agent.Key == "" || !ok:
		case taken[name] || heldByAnother(name, agent.Key):
			give(agent, "")
		default:
			give(agent, name)
		}
	}
	for _, step := range named {
		agent := step.PlanAgent()
		if agent.Key != "" {
			continue
		}
		if name, ok := earlierPlaceName(earlier, step); ok && name != "" && !taken[name] && !heldByAnother(name, "") {
			give(agent, name)
		}
	}
	for _, step := range named {
		agent := step.PlanAgent()
		if _, ok := names[agent]; ok {
			continue
		}
		name := RoleName(step.Role)
		switch {
		case !taken[name] && !heldByAnother(name, agent.Key):
			give(agent, name)
		case agent.Key != "" || noKey[name] || !heldByAnother(name, ""):
			give(agent, numbered(step.Role))
		default:
			give(agent, "")
		}
	}
	for i := range named {
		named[i].Agent = names[named[i].PlanAgent()]
	}
	return named
}

// RoleName is the name an agent takes from the role of its first step (NameAgents' pass 4): the
// role itself, where a later agent of that role takes a numbered name of it
// (claim.NumberedAgentName). A step's role is a role of the deployment's or one of Legion's
// (plan.Supported refuses a plan's own role block), and config reads a role of the deployment's
// with roleWordShape (config/roles.go), which takes a name of the role grammar (claim.IsRoleName),
// at most 32 characters, the grammar of an agent's name, so a role needs no cut to be a name.
func RoleName(role string) claim.Agent { return claim.Agent(role) }

// UnnamedAgent is an agent of a version that NameAgents gave no name: the agent's first step, the
// name it would have taken, and Holder, the key that holds that name ("" where the agent of the
// version that holds it has no key).
type UnnamedAgent struct {
	Step   PlanStep
	Name   claim.Agent
	Holder string
}

// UnnamedAgents is each agent of named, steps NameAgents gave from earlier and held, but the owner,
// that has no name, with the name it would have taken — a key's newest earlier name, and
// otherwise its role's (RoleName) — and the key that holds that name: the key of the agent of
// named that holds it, and otherwise the key whose earlier row, or the lasting record, holds it
// (keyNamesHeld). A name a key held is that key's alone, and this release gives an agent with no
// key a numbered name only beside an agent of the version that took its role's name, never where a
// key held that name in an earlier version (NameAgents' pass 4), so a version with such an agent
// that has a step in a task it writes anew is refused before any write
// (workflow's versionRefusal, which takes a task the version keeps with its stored names). held is
// required, as it is of NameAgents: a caller with no history passes none of its own, and one that
// forgets it would read the names from the rows alone.
func UnnamedAgents(earlier, named []PlanStep, held []KeyName) []UnnamedAgent {
	keyNames, holders := keyNamesHeld(earlier, held)
	var unnamed []UnnamedAgent
	seen := map[plan.Agent]bool{}
	for _, step := range named {
		agent := step.PlanAgent()
		if seen[agent] || agent.Owner() {
			continue
		}
		seen[agent] = true
		if step.Agent != "" {
			continue
		}
		name, ok := keyNames[agent.Key]
		if agent.Key == "" || !ok {
			name = RoleName(step.Role)
		}
		holder := holders[name]
		if at := slices.IndexFunc(named, func(other PlanStep) bool { return other.Agent == name }); at >= 0 {
			holder = named[at].AgentKey
		}
		unnamed = append(unnamed, UnnamedAgent{Step: step, Name: name, Holder: holder})
	}
	return unnamed
}

// KeyName is one name a key held on an issue (KeyNames): the lasting record of every name a key's
// agent held, which no later plan's write or deletion removes, since the name's claim would record
// that key's session in every later generation. Generation is the latest generation whose steps
// gave the key that name, which says whether a row with no key that shows the name came before the
// key held it or after.
type KeyName struct {
	Name       claim.Agent
	AgentKey   string
	Generation uint64
}

// keyNamesHeld is, read newest first, the name each key but the owner's held and, by each such
// name, the key that holds it: one walk of the rows and the record, since the two are the same
// pairs with the keys and the values swapped. The name of a key is the name of its row of the
// latest generation of earlier that names it, and for a key no row of earlier names, the name the
// lasting record holds for it (held); the holder of a name is the key of the latest row of earlier
// of that name that names a key, and for a name no such row holds, the key the record holds it
// for. earlier is ordered by generation, as PlanStepsOf reads it, and the steps of one key in one
// generation share one name, so a key named again since an earlier generation keeps the name it
// holds now and not its oldest.
//
// A plan's rows go when a later version gives the task again or the plan of an earlier owner is
// passed over, and the record stays, so the record is what keeps a name a key held that key's
// after its rows went. A name a key held is that key's alone (NameAgents), so in rows NameAgents
// wrote only that key's rows hold it; rows an earlier build wrote may show another key at it
// later, and then the later key holds it, since the name's claim ran that key's agent last.
func keyNamesHeld(earlier []PlanStep, held []KeyName) (names map[string]claim.Agent, holders map[claim.Agent]string) {
	names, holders = map[string]claim.Agent{}, map[claim.Agent]string{}
	take := func(key string, name claim.Agent) {
		if key == "" || name == "" {
			return
		}
		if _, ok := names[key]; !ok {
			names[key] = name
		}
		if _, ok := holders[name]; !ok {
			holders[name] = key
		}
	}
	for i := len(earlier) - 1; i >= 0; i-- {
		// AgentName is "" for a step of the key owner, as for a row that holds no name.
		take(earlier[i].AgentKey, earlier[i].AgentName())
	}
	for _, h := range held {
		take(h.AgentKey, h.Name)
	}
	return names, holders
}

// earlierPlaceName is the name of the latest row of earlier at step's task and place, on step's
// role and with no key: the agent that place had, which a step with no key keeps (pass 3). It is
// "" with ok true where that row holds no name, which pass 3 gives no step.
func earlierPlaceName(earlier []PlanStep, step PlanStep) (claim.Agent, bool) {
	for i := len(earlier) - 1; i >= 0; i-- {
		row := earlier[i]
		if row.AgentKey == "" && row.Task == step.Task && row.Position == step.Position && row.Role == step.Role {
			return row.AgentName(), true
		}
	}
	return "", false
}
