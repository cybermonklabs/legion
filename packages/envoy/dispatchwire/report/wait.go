package report

import (
	"strings"
	"time"
)

type TaskWaitProof struct {
	Task      string `json:"task_key" required:"true"`
	Attempt   string `json:"attempt" required:"true" format:"uuid"`
	Launch    uint64 `json:"launch" required:"true" minimum:"1"`
	Session   string `json:"session" required:"true"`
	TeamRun   string `json:"team_run" required:"true" format:"uuid"`
	BindingID string `json:"binding_id" required:"true" format:"uuid"`
}

type TaskWaitSignal struct {
	Topic      string `json:"topic" required:"true"`
	RunID      int64  `json:"run_id,omitempty"`
	RunAttempt int64  `json:"run_attempt,omitempty"`
	SHA        string `json:"sha,omitempty"`
}

func (s TaskWaitSignal) Valid() bool {
	if !strings.HasPrefix(s.Topic, "notifications.") ||
		strings.ContainsAny(s.Topic, " \t\r\n*>") {
		return false
	}
	switch {
	case strings.HasPrefix(s.Topic, "notifications.github.") && strings.Contains(s.Topic, ".workflow."):
		return s.RunID > 0 && s.RunAttempt > 0
	case strings.HasPrefix(s.Topic, "notifications.github.") && strings.HasSuffix(s.Topic, ".checks"):
		return s.SHA != ""
	default:
		return s.RunID >= 0 && s.RunAttempt >= 0 && (s.RunID == 0) == (s.RunAttempt == 0)
	}
}

func (s TaskWaitSignal) Matches(event TaskWaitSignal) bool {
	return s.Topic == event.Topic &&
		(s.RunID == 0 || s.RunID == event.RunID) &&
		(s.RunAttempt == 0 || s.RunAttempt == event.RunAttempt) &&
		(s.SHA == "" || s.SHA == event.SHA)
}

type TaskWaitDeclaration struct {
	TaskWaitProof
	WaitingOn string          `json:"waiting_on" required:"true"`
	WakeAt    time.Time       `json:"wake_at" required:"true"`
	WakeOn    *TaskWaitSignal `json:"wake_on,omitempty"`
}

type TaskWait struct {
	ID         string          `json:"id"`
	Task       string          `json:"task_key"`
	Attempt    string          `json:"attempt"`
	Launch     uint64          `json:"launch"`
	Session    string          `json:"session"`
	WaitingOn  string          `json:"waiting_on"`
	WakeAt     time.Time       `json:"wake_at"`
	WakeOn     *TaskWaitSignal `json:"wake_on,omitempty"`
	DeclaredAt time.Time       `json:"declared_at"`
	EndedAt    *time.Time      `json:"ended_at,omitempty"`
	Current    bool            `json:"current"`
}

type IssueCheckWaitHolder struct {
	Session    string `json:"session" required:"true"`
	Claim      string `json:"claim" required:"true"`
	Generation uint64 `json:"generation" required:"true" minimum:"1"`
}

type IssueCheckWaitDeclaration struct {
	IssueCheckWaitHolder
	WaitingOn string    `json:"waiting_on" required:"true"`
	WakeAt    time.Time `json:"wake_at" required:"true"`
	Check     string    `json:"check,omitempty"`
	Merge     string    `json:"merge,omitempty"`
}

type IssueCheckWaitWake struct {
	IssueCheckWaitHolder
	DeclarationEvent int64 `json:"declaration_event" required:"true" minimum:"1"`
	DeadlineEvent    int64 `json:"deadline_event,omitempty" minimum:"1"`
	ResultEvent      int64 `json:"result_event,omitempty" minimum:"1"`
}

type IssueCheckWait struct {
	IssueCheckWaitDeclaration
	ID               string     `json:"id"`
	Issue            string     `json:"issue"`
	CheckArtifact    string     `json:"check_artifact"`
	CheckVersion     int        `json:"check_version"`
	Repository       string     `json:"repository"`
	PullRequest      int        `json:"pull_request"`
	DeclaredAt       time.Time  `json:"declared_at"`
	DeclarationEvent int64      `json:"declaration_event"`
	Current          bool       `json:"current"`
	CurrentSession   string     `json:"current_session,omitempty"`
	CurrentClaim     string     `json:"current_claim,omitempty"`
	ResultEvent      int64      `json:"result_event,omitempty"`
	ResultAt         *time.Time `json:"result_at,omitempty"`
	DeadlineReceipt  int64      `json:"deadline_receipt,omitempty"`
	ResultReceipt    int64      `json:"result_receipt,omitempty"`
	EndedAt          *time.Time `json:"ended_at,omitempty"`
}
