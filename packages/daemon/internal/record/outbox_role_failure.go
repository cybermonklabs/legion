package record

import (
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const (
	RoleFailureStartFailed = "start_failed"
	RoleFailureProcessLost = "process_lost"
)

// RoleFailure is one failed start or one lost process of a launch of a role of the row's issue, for the
// issue's record in Dispatch. Dispatch keeps one event for each role, task, launch and kind, so a row that
// runs again adds nothing.
type RoleFailure struct {
	Kind      string     `json:"kind"`
	Role      claim.Role `json:"role"`
	Task      string     `json:"task,omitempty"`
	TaskIssue string     `json:"task_issue,omitempty"`
	Session   string     `json:"session,omitempty"`
	Cause     string     `json:"cause"`
	Detail    string     `json:"detail,omitempty"`
	Launch    uint64     `json:"launch"`
	At        time.Time  `json:"at"`
}

func (RoleFailure) OutboxKind() OutboxKind { return OutboxKindRoleFailure }

func (f RoleFailure) validate() error {
	if f.Kind != RoleFailureStartFailed && f.Kind != RoleFailureProcessLost {
		return fmt.Errorf("a role failure is a %s or a %s, not %q", RoleFailureStartFailed, RoleFailureProcessLost, f.Kind)
	}
	if f.Role == "" || f.Cause == "" || f.Launch == 0 || f.At.IsZero() {
		return fmt.Errorf("a role failure requires its role, cause, launch and time")
	}
	return nil
}
