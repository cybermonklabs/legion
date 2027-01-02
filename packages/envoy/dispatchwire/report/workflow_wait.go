package report

import "time"

// WorkflowWaitRequest declares either a wait for an ask or a wait of a task launch.
type WorkflowWaitRequest struct {
	AskID       string               `json:"ask_id,omitempty" format:"uuid"`
	AskRevision int                  `json:"ask_revision,omitempty" minimum:"1"`
	Deadline    *time.Time           `json:"deadline,omitempty"`
	TaskWait    *TaskWaitDeclaration `json:"task_wait,omitempty"`
}
