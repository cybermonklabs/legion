package session

type Launch struct {
	Backend string
	Role    string
}

type Change string

const (
	BackendChanged    Change = "backend-changed"
	ClaudeRoleChanged Change = "claude-role-changed"
)

func ChangeOfLaunch(recorded, next Launch, keepsSystemPrompt bool) Change {
	if recorded.Backend != "" && recorded.Backend != next.Backend {
		return BackendChanged
	}
	if keepsSystemPrompt && recorded.Role != "" && recorded.Role != next.Role {
		return ClaudeRoleChanged
	}
	return ""
}
