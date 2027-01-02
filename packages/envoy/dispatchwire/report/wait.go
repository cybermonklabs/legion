package report

import "time"

const (
	RetainedWaitsView = "retained-waits"
	StateViewHeader   = "Legion-State-View"
)

// WaitReasonWithheld stands in place of a wait's reason that its reader may not show.
const WaitReasonWithheld = "Wait reason withheld"

type TaskWaitCandidates struct {
	Issues []string `json:"issues" nullable:"false"`
}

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
	// WaitEndOperatorRetry is the end of a wait on the launch the operator asked to retry.
	WaitEndOperatorRetry WaitEndReason = "operator_retry"
)

// Known says whether Dispatch stores the reason.
func (r WaitEndReason) Known() bool {
	return r == "" || r == WaitEndDeadline || r == WaitEndMatched || r == WaitEndInterrupted || r == WaitEndAgentEnded || r == WaitEndOperatorRetry
}

// TaskWaitEnd ends a task wait under the proof of its launch.
type TaskWaitEnd struct {
	TaskWaitProof
	EndReason WaitEndReason `json:"end_reason,omitempty" enum:"deadline,matched,interrupted,agent_ended,operator_retry" description:"How the wait ended: its time was over, what it waited for came, a turn of the agent ended it early, the agent ended while it waited for a background job of its own, or the operator retried the launch. Absent: not known."`
}

type TaskWait struct {
	ID             string        `json:"id"`
	Task           string        `json:"task_key"`
	Attempt        string        `json:"attempt"`
	Launch         uint64        `json:"launch"`
	Session        string        `json:"session"`
	WaitingOn      string        `json:"waiting_on"`
	ShownWaitingOn string        `json:"shown_waiting_on,omitempty" description:"The reason as this reader may show it to anyone who reads its answers: waiting_on, held for the daemon that runs the wait to what a limited member of that daemon's project may see. Absent: show Wait reason withheld in its place."`
	WakeAt         time.Time     `json:"wake_at"`
	OwnJob         *bool         `json:"own_job,omitempty"`
	DeclaredAt     time.Time     `json:"declared_at"`
	EndedAt        *time.Time    `json:"ended_at,omitempty"`
	EndReason      WaitEndReason `json:"end_reason,omitempty" enum:"deadline,matched,interrupted,agent_ended,operator_retry"`
	Current        bool          `json:"current"`
}
