package gcp

import "fmt"

// roleSet holds the role words envoy-dispatch reads from DISPATCH_ROLES. gcp keeps its own copy,
// as it keeps dispatchPoolTable, since infra imports no package of Dispatch; the pool tests hold
// both to the server's connections program.
type roleSet uint8

const (
	roleAPI roleSet = 1 << iota
	roleRooms
	roleWorker

	roleAll = roleAPI | roleRooms | roleWorker
)

const (
	roleAPIWord    = "api"
	roleRoomsWord  = "rooms"
	roleWorkerWord = "worker"
	roleAllWord    = "all"
)

// parseRoleWords also returns the index of the word it refuses, or -1 when the refusal names no
// word.
func parseRoleWords(words []string) (roleSet, int, error) {
	var set roleSet
	for index, word := range words {
		if index > 0 && words[0] == roleAllWord {
			return 0, 0, fmt.Errorf("role %q must appear alone", roleAllWord)
		}
		var role roleSet
		switch word {
		case roleAPIWord:
			role = roleAPI
		case roleRoomsWord:
			role = roleRooms
		case roleWorkerWord:
			role = roleWorker
		case roleAllWord:
			if index != 0 {
				return 0, index, fmt.Errorf("role %q must appear alone", word)
			}
			set = roleAll
			continue
		case "":
			return 0, index, fmt.Errorf("empty role %q", word)
		default:
			return 0, index, fmt.Errorf("unknown role %q", word)
		}
		if set.Has(role) {
			return 0, index, fmt.Errorf("repeated role %q", word)
		}
		set |= role
	}
	if len(words) == 0 {
		return 0, -1, fmt.Errorf("roles must contain at least one role word")
	}
	return set, -1, nil
}

func (s roleSet) Has(role roleSet) bool { return s&role != 0 }

func (s roleSet) String() string {
	switch s {
	case roleAll:
		return roleAllWord
	case roleAPI:
		return roleAPIWord
	case roleRooms:
		return roleRoomsWord
	case roleWorker:
		return roleWorkerWord
	case roleAPI | roleRooms:
		return roleAPIWord + "," + roleRoomsWord
	case roleAPI | roleWorker:
		return roleAPIWord + "," + roleWorkerWord
	case roleRooms | roleWorker:
		return roleRoomsWord + "," + roleWorkerWord
	default:
		return ""
	}
}
