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

// CheckAgentName is the name of a check-only claim. A later generation can open
// a check in the same slot number without inheriting the earlier worker's session.
func CheckAgentName(generation uint64, slot int) Agent {
	return Agent("chk-" + strconv.FormatUint(generation, 36) + "-" + strconv.FormatInt(int64(slot), 36))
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

// NumberedAgentRole is the role of roles whose numbered agent name is (NumberedAgentName, from
// FirstAgentNumber), and false where it is none's: the rule read back, so a name an agent of an
// issue's plan can take beside its role's own name is told from one no agent can take. Only a
// role a claim of an issue can be on (IsRole) has agents of a plan: the controller's claim names
// no agent of an issue, and no pod's role list holds the sub-owner. A role named so would share
// its name with another role's agent, and an agent of each role would then hold one claim token. A
// role is no numbered agent of itself: a name that is one of roles is read as the numbered agent of
// another of them only. It is NumberedAgentRoles asked of one name, the one decider of the rule.
func NumberedAgentRole(name string, roles []Role) (Role, bool) {
	role, ok := NumberedAgentRoles([]string{name}, roles)[name]
	return role, ok
}

// NumberedAgentRoles is NumberedAgentRole of each of names over roles, in time linear in names and
// roles: the role each name is the numbered agent name of, for each name that is one. A numbered
// name `<prefix>-<n>` is the agent of a role that is prefix itself, or, where the name fills
// maxAgentName, of a role longer than prefix that starts with it (NumberedAgentName cuts such a role
// to fit). A name NumberedAgentName writes for no role is no one's and is not asked: one longer
// than maxAgentName, or whose number is not written as strconv.Itoa writes it (`r-007`), so every
// name asked is answered by the first role it is of. One pass over roles, in their order, reads
// each role's prefixes once and answers every name asked of each, so the first role a name is of
// answers it.
func NumberedAgentRoles(names []string, roles []Role) map[string]Role {
	type asked struct {
		name string
		n    int
	}
	exact := map[string][]asked{}
	cut := map[string][]asked{}
	for _, name := range names {
		prefix, n, ok := agentNumber(name)
		if !ok || len(name) > maxAgentName || name[len(prefix)+1:] != strconv.Itoa(n) {
			continue
		}
		exact[prefix] = append(exact[prefix], asked{name, n})
		if len(name) == maxAgentName {
			cut[prefix] = append(cut[prefix], asked{name, n})
		}
	}
	found := map[string]Role{}
	// answer answers each name of byPrefix[prefix] that role is the numbered agent of and keeps
	// the others, which a later role may answer.
	answer := func(byPrefix map[string][]asked, prefix string, role Role) {
		left := byPrefix[prefix][:0]
		for _, a := range byPrefix[prefix] {
			if _, done := found[a.name]; done {
				continue
			}
			if role != Role(a.name) && NumberedAgentName(role, a.n) == Agent(a.name) {
				found[a.name] = role
				continue
			}
			left = append(left, a)
		}
		if len(left) == 0 {
			delete(byPrefix, prefix)
			return
		}
		byPrefix[prefix] = left
	}
	for _, role := range roles {
		if !IsRole(role) && role != RoleSubOwner {
			continue
		}
		name := string(role)
		if _, ok := exact[name]; ok {
			answer(exact, name, role)
		}
		for k := 1; k < len(name) && len(cut) > 0; k++ {
			if _, ok := cut[name[:k]]; ok {
				answer(cut, name[:k], role)
			}
		}
	}
	return found
}

func IsSubOwnerAgent(name Agent) bool {
	if name == Agent(RoleSubOwner) {
		return true
	}
	prefix, n, ok := agentNumber(string(name))
	return ok && prefix == string(RoleSubOwner) && NumberedAgentName(RoleSubOwner, n) == name
}
