package report

import "time"

type TaskWorkflowImport struct {
	TeamRun                string                `json:"team_run,omitempty"`
	ID                     string                `json:"import_id" required:"true"`
	Plan                   TaskImportPlan        `json:"plan"`
	Attempts               []TaskImportAttempt   `json:"attempts" required:"true"`
	Stopped                []string              `json:"stopped_tasks,omitempty"`
	CompletedWithoutCommit []string              `json:"completed_without_commit,omitempty"`
	PersonWait             *TaskImportPersonWait `json:"person_wait,omitempty"`
	Waits                  []TaskImportWait      `json:"waits,omitempty"`
	Notices                []WorkflowNotice      `json:"notices,omitempty"`
}

type TaskImportPlan struct {
	PlanRecord
}

type TaskImportAttempt struct {
	ID      string `json:"id" required:"true"`
	Task    string `json:"task" required:"true"`
	TeamRun string `json:"team_run" required:"true"`
	Current bool   `json:"current"`
	// Result names the attempt whose accepted result the slot keeps while another attempt holds
	// custody. The daemon selects it where an earlier generation delivered the task and the open
	// generation's attempt has built nothing: the open attempt stays the slot's current attempt, so
	// its history is retained, and only when it really ends does the reader fall back to this result.
	Result            bool               `json:"result,omitempty"`
	StartedAt         *time.Time         `json:"started_at,omitempty"`
	Previous          string             `json:"previous_attempt,omitempty"`
	Inputs            []AttemptInput     `json:"inputs,omitempty"`
	Launches          []TaskImportLaunch `json:"launches,omitempty"`
	PreparedPlacement *Placement         `json:"prepared_placement,omitempty"`
	Report            *Receipt           `json:"report,omitempty"`
	Decision          string             `json:"decision,omitempty"`
	CheckSerial       int64              `json:"check_serial,omitempty"`
	PlanVersion       *int               `json:"plan_version,omitempty"`
	Role              string             `json:"role,omitempty"`
	Type              string             `json:"type,omitempty"`
	Model             string             `json:"model,omitempty"`
	LegacyTask        string             `json:"legacy_task,omitempty"`
	LegacyPlace       int                `json:"legacy_place,omitempty"`
	LegacyReviewID    int64              `json:"legacy_review_id,omitempty"`
}

type TaskImportLaunch struct {
	Number            int64      `json:"number"`
	Session           string     `json:"session,omitempty"`
	Retired           bool       `json:"retired"`
	Agent             string     `json:"agent_key,omitempty"`
	Placement         *Placement `json:"placement,omitempty"`
	EndResult         string     `json:"result,omitempty" enum:"checkout_mismatch"`
	ReadinessRevision int64      `json:"readiness_revision,omitempty"`
	BindingID         string     `json:"binding_id" required:"true"`
}

type TaskImportWait struct {
	ID          string    `json:"id" required:"true"`
	Attempt     string    `json:"attempt" required:"true"`
	Session     string    `json:"session" required:"true"`
	WaitingOn   string    `json:"waiting_on" required:"true"`
	WakeAt      time.Time `json:"wake_at" required:"true"`
	SourceEvent *int64    `json:"source_event_id,omitempty"`
}

type TaskImportPersonWait struct {
	ID string `json:"id" required:"true"`
	WorkflowWaitDeclaration
}

type TaskWorkflowImportReceipt struct {
	ID   string `json:"import_id"`
	Plan string `json:"plan_id"`
}

type TaskImportContinuation struct {
	ID         string            `json:"import_id" required:"true"`
	Plan       string            `json:"plan_id" required:"true"`
	Generation int64             `json:"generation" required:"true"`
	Start      int64             `json:"start" required:"true"`
	Attempt    TaskImportAttempt `json:"attempt" required:"true"`
}

type TaskContinuationReceipt struct {
	ID   string `json:"import_id"`
	Plan string `json:"plan_id"`
	Run  string `json:"run"`
}

// WorkflowNotice names an outstanding delivery attempt, Inbox thread or wait answer.
type WorkflowNotice struct {
	ID              string    `json:"id"`
	Kind            string    `json:"kind" enum:"message,comment,thread,wait_answer"`
	Recipient       string    `json:"recipient"`
	Session         string    `json:"session,omitempty"`
	OriginalSession string    `json:"original_session,omitempty"`
	Attempt         int       `json:"attempt,omitempty"`
	SourceID        string    `json:"source_id"`
	SourceEvent     *int64    `json:"source_event_id,omitempty"`
	Sequence        *int64    `json:"sequence,omitempty"`
	OwedAt          time.Time `json:"owed_at"`
	State           string    `json:"state" enum:"pending,queued,sent,unread"`
	ThreadVersion   *int64    `json:"thread_version,omitempty"`
}

// WorkflowWaitDeclaration names the exact revision of the issue ask that the architect read.
type WorkflowWaitDeclaration struct {
	AskID       string `json:"ask_id" required:"true" format:"uuid"`
	AskRevision int    `json:"ask_revision" required:"true" minimum:"1"`
}
