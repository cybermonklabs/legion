package legion

import "time"

type IssueRoleHolderSetEntry struct {
	Role      string `json:"role" required:"true" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session   string `json:"session" required:"true"`
	Claim     string `json:"claim,omitempty"`
	WorksStep bool   `json:"works_step,omitempty"`
}

type IssueRoleHolderSetRecord struct {
	Role         string    `json:"role" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session      string    `json:"session"`
	Claim        string    `json:"claim"`
	WorksStep    bool      `json:"works_step"`
	RecordedAt   time.Time `json:"recorded_at"`
	DaemonProven bool      `json:"-" dispatch:"private"`
}

type IssueRoleHolderSet struct {
	Issue   string                     `json:"issue"`
	Holders []IssueRoleHolderSetRecord `json:"holders"`
}
