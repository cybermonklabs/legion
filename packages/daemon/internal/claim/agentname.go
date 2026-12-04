package claim

import (
	"strconv"
	"strings"
)

// maxAgentName is the longest name of an agent, in bytes: the bound of roleGrammar, which an
// agent's name takes.
const maxAgentName = 32

// FirstAgentNumber is the number of the first agent of a role that takes a numbered name
// (NumberedAgentName): the first agent of a role takes the role's own name (RoleAgentName), so
// the next is `<role>-2`.
const FirstAgentNumber = 2

// RoleAgentName is the name an agent takes from the role of its first step where no other agent
// holds it (record.NameAgents): the role, cut to maxAgentName bytes.
func RoleAgentName(role Role) Agent {
	name := string(role)
	if len(name) > maxAgentName {
		name = name[:maxAgentName]
	}
	return Agent(name)
}

// NumberedAgentName is the name the n-th agent of role takes, from FirstAgentNumber: the name a
// second or later agent of a role takes where another agent holds the role's own name. It is the
// role, cut so that the name holds at most maxAgentName bytes, a dash and n, so the name is of the
// role grammar an agent's name takes.
func NumberedAgentName(role Role, n int) Agent {
	suffix := "-" + strconv.Itoa(n)
	name := string(role)
	if len(name)+len(suffix) > maxAgentName {
		name = name[:maxAgentName-len(suffix)]
	}
	return Agent(name + suffix)
}

// AgentOfRole says whether agent is a name an agent of role takes: the role's own name
// (RoleAgentName) or a numbered name of it (`<role>-<n>` from FirstAgentNumber, NumberedAgentName).
// A keyed agent that works a step of another role holds a name of that other role, so AgentOfRole
// of the step's role tells a second agent of the step's own role, whose own claim runs the step,
// from a keyed agent of another role, whose role's own claim runs it until its re-role lands.
func AgentOfRole(agent Agent, role Role) bool {
	if agent == RoleAgentName(role) {
		return true
	}
	cut := strings.LastIndexByte(string(agent), '-')
	if cut < 0 {
		return false
	}
	n, err := strconv.Atoi(string(agent)[cut+1:])
	if err != nil || n < FirstAgentNumber {
		return false
	}
	return NumberedAgentName(role, n) == agent
}

// NumberedAgentRole is the role of roles whose numbered agent name is (NumberedAgentName, from
// FirstAgentNumber), and false where it is none's: the rule read back, so a name an agent of an
// issue's plan can take beside its role's own name is told from one no agent can take. Only a
// role a claim of an issue can be on (IsRole) has agents of a plan: the controller's claim names
// no agent of an issue, and no pod's role list holds the sub-owner. A role named so would share
// its name with another role's agent, and an agent of each role would then hold one claim token. A
// role is no numbered agent of itself: a name that is one of roles is read as the numbered agent of
// another of them only.
func NumberedAgentRole(name string, roles []Role) (Role, bool) {
	cut := strings.LastIndexByte(name, '-')
	if cut < 0 {
		return "", false
	}
	n, err := strconv.Atoi(name[cut+1:])
	if err != nil || n < FirstAgentNumber {
		return "", false
	}
	prefix := name[:cut]
	for _, role := range roles {
		if role != Role(name) && strings.HasPrefix(string(role), prefix) && NumberedAgentName(role, n) == Agent(name) && IsRole(role) {
			return role, true
		}
	}
	return "", false
}
