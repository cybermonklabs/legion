package claim

import (
	"strconv"
	"strings"
)

const maxAgentName = 32

const FirstAgentNumber = 2

func RoleAgentName(role Role) Agent {
	return Agent(role)
}

func NumberedAgentName(role Role, n int) Agent {
	suffix := "-" + strconv.Itoa(n)
	name := string(role)
	if len(name)+len(suffix) > maxAgentName {
		name = name[:maxAgentName-len(suffix)]
	}
	return Agent(name + suffix)
}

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

func NumberedAgentRole(name string, roles []Role) (Role, bool) {
	role, ok := NumberedAgentRoles([]string{name}, roles)[name]
	return role, ok
}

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
		if !IsRole(role) {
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
