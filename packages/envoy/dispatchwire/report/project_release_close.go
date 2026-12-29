package report

import (
	"fmt"

	"github.com/google/uuid"
)

// TaskExactCloseInput closes one owned grant only if its launch census still matches.
type TaskExactCloseInput struct {
	TeamRun          string                   `json:"team_run" required:"true"`
	Attempt          string                   `json:"attempt" required:"true"`
	ReleaseID        string                   `json:"release_id" required:"true"`
	ExpectedLaunches []TaskExactReleaseLaunch `json:"expected_launches" required:"true" nullable:"false"`
}

type TaskExactReleaseLaunch struct {
	Attempt           string `json:"attempt" required:"true"`
	Number            int64  `json:"number" required:"true" minimum:"1"`
	BindingID         string `json:"binding_id" required:"true"`
	RetiredWithoutEnd bool   `json:"retired_without_end,omitempty"`
}

// ProjectTaskReleaseIdentity names the project operation that owns an exact Close.
type ProjectTaskReleaseIdentity struct {
	Operation int64  `json:"operation" required:"true" minimum:"1"`
	TeamRun   string `json:"team_run" required:"true"`
	Attempt   string `json:"attempt" required:"true"`
}

// ReleaseID returns the release UUID used by the project operation's exact Close.
func (p ProjectTaskReleaseIdentity) ReleaseID(issue, task string) string {
	name := fmt.Appendf(nil, "legion-task-release/project/%d/%s/%s/%s/%s/%s", p.Operation, issue, issue, task, p.TeamRun, p.Attempt)
	return uuid.NewSHA1(uuid.NameSpaceOID, name).String()
}

// ProjectTaskReleaseLaunch identifies one original launch for which no STOP was sent.
type ProjectTaskReleaseLaunch struct {
	Attempt   string `json:"attempt" required:"true"`
	Number    int64  `json:"number" required:"true" minimum:"1"`
	BindingID string `json:"binding_id" required:"true"`
	Session   string `json:"session" required:"true"`
}

// ProjectTaskAbortInput attests that the exact Close's original launches received no STOP.
type ProjectTaskAbortInput struct {
	ProjectTaskReleaseIdentity
	ReleaseID string                     `json:"release_id" required:"true"`
	Launches  []ProjectTaskReleaseLaunch `json:"launches" required:"true" nullable:"false"`
}

// ProjectTaskAbortReceipt acknowledges restoration of the specified attempt.
type ProjectTaskAbortReceipt struct {
	Task            string `json:"task"`
	ReleaseID       string `json:"release_id"`
	RestoredAttempt string `json:"restored_attempt"`
}
