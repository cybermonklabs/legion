package report

import "time"

// TaskCloseWait displays a selected task result held by an open pull request.
// Dispatch decides whether an issue can close.
type TaskCloseWait struct {
	InFlight []TaskCloseWaitHead `json:"inFlight" nullable:"false"`
}

type TaskCloseWaitHead struct {
	Task  string    `json:"task"`
	Head  string    `json:"head"`
	Since time.Time `json:"since"`
}
