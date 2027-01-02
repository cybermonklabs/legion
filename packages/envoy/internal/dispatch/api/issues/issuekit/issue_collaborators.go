package issuekit

// IssueCollaboratorsPart is the member collaborators of the read of one issue.
type IssueCollaboratorsPart struct {
	People         []CollaboratorPerson `json:"people"`
	Agents         []CollaboratorAgent  `json:"agents"`
	LegionRegistry string               `json:"legion_registry" enum:"ok,unavailable"`
}

type CollaboratorPerson struct {
	Kind    string   `json:"kind" enum:"user"`
	Login   string   `json:"login"`
	Reasons []string `json:"reasons" enum:"assignee,claimed,posted,answered"`
	LastAt  *string  `json:"last_at"`
}

type CollaboratorAgent struct {
	Kind      string              `json:"kind" enum:"session"`
	SessionID string              `json:"session_id"`
	Title     *string             `json:"title"`
	Reasons   []string            `json:"reasons" enum:"assignee,claimed,posted,answered"`
	LastAt    *string             `json:"last_at"`
	Legion    *CollaboratorLegion `json:"legion"`
}

type CollaboratorLegion struct {
	Role       string  `json:"role"`
	RoleToken  string  `json:"role_token"`
	StartedAt  string  `json:"started_at"`
	ReplacedBy *string `json:"replaced_by"`
	ReplacedAt *string `json:"replaced_at"`
}
