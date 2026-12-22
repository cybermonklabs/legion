package workflow

import (
	"slices"
	"strings"
)

// AuthoredImplementation reports whether this commit disqualifies a session
// from attesting it. The caller supplies roles from that agent's implementation
// runs and messages from the exact history the attester would read.
func AuthoredImplementation(session string, implementationRoles []string, message string) bool {
	if session == "" || len(implementationRoles) == 0 {
		return false
	}
	message = strings.TrimRight(strings.ReplaceAll(message, "\r\n", "\n"), "\n")
	footer := strings.LastIndex(message, "\n\n")
	if footer < 0 {
		return false
	}
	var author, role string
	var field string
	for line := range strings.SplitSeq(message[footer+2:], "\n") {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			switch field {
			case "session":
				author = ""
			case "role":
				role = ""
			}
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok || strings.ContainsAny(key, " \t") {
			return false
		}
		switch {
		case strings.EqualFold(key, "Omp-Session"):
			author = strings.TrimSpace(value)
			field = "session"
		case strings.EqualFold(key, "Legion-Role"):
			role = strings.TrimSpace(value)
			field = "role"
		default:
			field = ""
		}
	}
	return author == session && slices.Contains(implementationRoles, role)
}
