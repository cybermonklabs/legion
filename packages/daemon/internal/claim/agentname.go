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
// holds it (record.NameAgents): the role itself, which IsRoleName bounds to maxAgentName bytes.
func RoleAgentName(role Role) Agent {
	return Agent(role)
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

// agentNumber is the role prefix before name's last dash and the number after it, read from
// FirstAgentNumber, and ok false where name is no numbered agent name (NumberedAgentName): no
// dash, a tail that is no number, or a number below FirstAgentNumber. NumberedAgentRole parses a
// numbered name through it.
func agentNumber(name string) (prefix string, n int, ok bool) {
	cut := strings.LastIndexByte(name, '-')
	if cut < 0 {
		return "", 0, false
	}
	n, err := strconv.Atoi(name[cut+1:])
	if err != nil || n < FirstAgentNumber {
		return "", 0, false
	}
	return name[:cut], n, true
}

// NumberedAgentRole identifies the role whose numbered agent has name.
// It includes the reserved sub-owner namespace.
func NumberedAgentRole(name string, roles []Role) (Role, bool) {
	prefix, n, ok := agentNumber(name)
	if !ok {
		return "", false
	}
	for _, role := range roles {
		if role != Role(name) && strings.HasPrefix(string(role), prefix) && NumberedAgentName(role, n) == Agent(name) && (IsRole(role) || role == RoleSubOwner) {
			return role, true
		}
	}
	return "", false
}
