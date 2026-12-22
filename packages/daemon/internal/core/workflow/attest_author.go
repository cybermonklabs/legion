package workflow

import "slices"

// AuthoredImplementation matches the attribution Git read from the commit
// against the named session and the roles it held on implementation runs.
func AuthoredImplementation(session string, implementationRoles []string, author, role string) bool {
	return session != "" && author == session && slices.Contains(implementationRoles, role)
}
