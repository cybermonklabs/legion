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

// ChangeOfLaunch keeps a session on its own backend. Claude Code also keeps the original system
// prompt on resume, so it cannot carry the session to another role. wrongClaudeDir is a runtime
// observation about a valid transcript outside the launch's Claude Code directory.
func ChangeOfLaunch(recorded, next Launch, wrongClaudeDir bool) Change {
	if recorded.Backend != "" && recorded.Backend != next.Backend {
		return BackendChanged
	}
	if next.Backend == "claude" && (wrongClaudeDir || recorded.Role != "" && recorded.Role != next.Role) {
		return ClaudeRoleChanged
	}
	return ""
}
