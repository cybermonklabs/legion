package api

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// taskWaitAuthority is the Dispatch side of the native wait gate. It shows the attempts the test
// sets beside the rest of the issue's workflow, and keeps each declaration that reaches it.
type taskWaitAuthority struct {
	*taskDeliveryAuthority
	mu       sync.Mutex
	attempts []dispatch.WorkflowAttempt
	rest     dispatch.WorkflowSnapshot
	declared []report.TaskWaitDeclaration
}

func (a *taskWaitAuthority) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	snapshot := a.rest
	snapshot.Issue, snapshot.Attempts = issue, append(slices.Clone(a.attempts), a.rest.Attempts...)
	return snapshot, nil
}

func (a *taskWaitAuthority) DeclareTaskWait(_ context.Context, _, id string, in report.TaskWaitDeclaration) (report.TaskWait, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.declared = append(a.declared, in)
	return report.TaskWait{ID: id, Task: in.Task, Attempt: in.Attempt, Launch: in.Launch, Session: in.Session,
		WaitingOn: in.WaitingOn, WakeAt: in.WakeAt, DeclaredAt: time.Now().UTC().Truncate(time.Microsecond), Current: true}, nil
}

func (a *taskWaitAuthority) EndTaskWait(context.Context, string, string, report.TaskWaitEnd) (report.TaskWait, error) {
	return report.TaskWait{}, errors.New("no test in this file ends a task wait")
}

func (a *taskWaitAuthority) show(attempts ...dispatch.WorkflowAttempt) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.attempts = attempts
}

func (a *taskWaitAuthority) declarations() []report.TaskWaitDeclaration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.declared)
}
