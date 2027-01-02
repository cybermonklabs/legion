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

// WaitEnd ends a wait. A wait for an ask's answer ends by the event of that answer, or by the event of
// the declaration whose deadline is over, each with a disposition. A wait of a task ends by TaskWait alone.
type WaitEnd struct {
	AnswerEvent   int64          `json:"answer_event_id,omitempty"`
	DeadlineEvent int64          `json:"deadline_event_id,omitempty"`
	Disposition   string         `json:"disposition,omitempty" enum:"received,superseded"`
	TaskWait      *TaskWaitClose `json:"task_wait,omitempty"`
}

// TaskWaitClose is TaskWaitEnd for the address that ends each kind of wait. Its LaunchProof states no rule
// of its own, since Dispatch answers a proof that fits no launch as what it is: missing, forbidden or a
// conflict, and not a wrong input.
type TaskWaitClose struct {
	LaunchProof
	EndReason WaitEndReason `json:"end_reason,omitempty" enum:"deadline,matched,interrupted,agent_ended" doc:"How the wait ended: its time was over, what it waited for came, a turn of the agent ended it early, or the agent ended while it waited for a background job of its own. Absent: not known."`
}

// LaunchProof has the members of TaskWaitProof, so that each converts to the other.
type LaunchProof struct {
	Task      string `json:"task_key"`
	Attempt   string `json:"attempt"`
	Launch    uint64 `json:"launch"`
	Session   string `json:"session"`
	TeamRun   string `json:"team_run"`
	BindingID string `json:"binding_id"`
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
