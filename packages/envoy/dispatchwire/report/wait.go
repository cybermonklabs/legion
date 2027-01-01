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

// WaitInput declares a wait, or ends it.
type WaitInput struct {
	State         string         `json:"state,omitempty" enum:"declared,ended" description:"declared, as with no state, or ended."`
	AskID         string         `json:"ask_id,omitempty" format:"uuid"`
	AskRevision   int            `json:"ask_revision,omitempty" minimum:"1"`
	Deadline      *time.Time     `json:"deadline,omitempty"`
	AnswerEvent   int64          `json:"answer_event_id,omitempty" minimum:"1" description:"For ended: the event of the answer."`
	DeadlineEvent int64          `json:"deadline_event_id,omitempty" minimum:"1" description:"For ended: the event of the declaration whose deadline has passed."`
	Disposition   string         `json:"disposition,omitempty" enum:"received,superseded" description:"For ended: what became of the answer."`
	TaskWait      *TaskWaitInput `json:"task_wait,omitempty"`
}

// TaskWaitInput is the wait of a task's launch. A declaration says what it waits on and when to wake.
type TaskWaitInput struct {
	TaskWaitProof
	WaitingOn string     `json:"waiting_on,omitempty"`
	WakeAt    *time.Time `json:"wake_at,omitempty"`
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
