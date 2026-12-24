// Package session judges whether a worker's recorded session can follow its next launch.
package session

// Launch names the backend and role of a session. Empty fields are unknown, not mismatches.
type Launch struct {
	Backend string
	Role    string
}

// Change is why a launch needs a fresh session. The empty value allows the normal resume checks.
type Change string

const (
	BackendChanged    Change = "backend-changed"
	ClaudeRoleChanged Change = "claude-role-changed"
)

// ChangeOfLaunch keeps a session on its own backend. If a resume keeps the original system
// prompt, it cannot carry the session to another role.
func ChangeOfLaunch(recorded, next Launch, keepsSystemPrompt bool) Change {
	if recorded.Backend != "" && recorded.Backend != next.Backend {
		return BackendChanged
	}
	if keepsSystemPrompt && recorded.Role != "" && recorded.Role != next.Role {
		return ClaudeRoleChanged
	}
	return ""
}
