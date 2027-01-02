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
	OwnJob    *bool     `json:"own_job,omitempty" description:"Whether the agent waits for a background job of its own in its pod. Absent: not known."`
}

// WaitEndReason says how a task wait ended. The empty reason means that the writer of the end does not know.
type WaitEndReason string

const (
	// WaitEndDeadline is the end of a wait whose time was over.
	WaitEndDeadline WaitEndReason = "deadline"
	// WaitEndMatched is the end of a wait for something that came.
	WaitEndMatched WaitEndReason = "matched"
	// WaitEndInterrupted is the end of a wait that a turn of the agent ended early, where nobody
	// checked that the news of that turn is what the agent waited for.
	WaitEndInterrupted WaitEndReason = "interrupted"
	// WaitEndAgentEnded is the end of a wait for a background job of the agent's own, whose agent has ended.
	WaitEndAgentEnded WaitEndReason = "agent_ended"
)

// Known says whether Dispatch stores the reason.
func (r WaitEndReason) Known() bool {
	return r == "" || r == WaitEndDeadline || r == WaitEndMatched || r == WaitEndInterrupted || r == WaitEndAgentEnded
}

// TaskWaitEnd ends a task wait under the proof of its launch.
type TaskWaitEnd struct {
	TaskWaitProof
	EndReason WaitEndReason `json:"end_reason,omitempty" enum:"deadline,matched,interrupted,agent_ended" description:"How the wait ended: its time was over, what it waited for came, a turn of the agent ended it early, or the agent ended while it waited for a background job of its own. Absent: not known."`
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
	WaitingOn string        `json:"waiting_on,omitempty"`
	WakeAt    *time.Time    `json:"wake_at,omitempty"`
	OwnJob    *bool         `json:"own_job,omitempty" description:"For declared: whether the agent waits for a background job of its own in its pod. Absent: not known."`
	EndReason WaitEndReason `json:"end_reason,omitempty" enum:"deadline,matched,interrupted,agent_ended" description:"For ended: how the wait ended, as the acknowledgement of the wait names it. Absent: not known."`
}

type TaskWait struct {
	ID         string        `json:"id"`
	Task       string        `json:"task_key"`
	Attempt    string        `json:"attempt"`
	Launch     uint64        `json:"launch"`
	Session    string        `json:"session"`
	WaitingOn  string        `json:"waiting_on"`
	WakeAt     time.Time     `json:"wake_at"`
	OwnJob     *bool         `json:"own_job,omitempty"`
	DeclaredAt time.Time     `json:"declared_at"`
	EndedAt    *time.Time    `json:"ended_at,omitempty"`
	EndReason  WaitEndReason `json:"end_reason,omitempty" enum:"deadline,matched,interrupted,agent_ended"`
	Current    bool          `json:"current"`
}
