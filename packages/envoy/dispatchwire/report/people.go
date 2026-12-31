package report

import "time"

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

// WorkflowWaitRequest declares a wait: of the architect for an ask, or of a worker for its task.
type WorkflowWaitRequest struct {
	AskID       string               `json:"ask_id,omitempty" format:"uuid"`
	AskRevision int                  `json:"ask_revision,omitempty" minimum:"1"`
	Deadline    *time.Time           `json:"deadline,omitempty"`
	TaskWait    *TaskWaitDeclaration `json:"task_wait,omitempty"`
}

// WorkflowWaitAcknowledgement ends a wait: with the event of its answer or of its deadline, or with
// the proof of the worker that waited.
type WorkflowWaitAcknowledgement struct {
	AnswerEvent   int64          `json:"answer_event_id,omitempty" minimum:"1"`
	DeadlineEvent int64          `json:"deadline_event_id,omitempty" minimum:"1"`
	Disposition   string         `json:"disposition,omitempty" enum:"received,superseded"`
	TaskWait      *TaskWaitProof `json:"task_wait,omitempty"`
}
