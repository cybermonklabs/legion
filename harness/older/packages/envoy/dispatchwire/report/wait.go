package report

import "time"

type TaskWaitProof struct {
	Task      string `json:"task_key" required:"true"`
	Attempt   string `json:"attempt" required:"true" format:"uuid"`
	Launch    uint64 `json:"launch" required:"true" minimum:"1"`
	Session   string `json:"session" required:"true"`
	TeamRun   string `json:"team_run" required:"true" format:"uuid"`
	BindingID string `json:"binding_id" required:"true" format:"uuid"`
}

type TaskWaitDeclaration struct {
	TaskWaitProof
	WaitingOn string    `json:"waiting_on" required:"true"`
	WakeAt    time.Time `json:"wake_at" required:"true"`
}

type TaskWait struct {
	ID         string     `json:"id"`
	Task       string     `json:"task_key"`
	Attempt    string     `json:"attempt"`
	Launch     uint64     `json:"launch"`
	Session    string     `json:"session"`
	WaitingOn  string     `json:"waiting_on"`
	WakeAt     time.Time  `json:"wake_at"`
	DeclaredAt time.Time  `json:"declared_at"`
	EndedAt    *time.Time `json:"ended_at,omitempty"`
	Current    bool       `json:"current"`
}
