package actors

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// TestExec runs request's command in the issue's actor, or in the project controller's actor when
// issue is empty, as a child of the actor's PID 1, its launcher, over the actor's launcher link.
// Only the testhooks build's route calls it, and only a launcher built with testhooks runs it
// (launcherconn.ErrNoTestExec otherwise). It wakes no actor and takes no lock of its owner: an
// actor with no live record answers runtime.ErrNoActor, and one whose launcher is not connected
// answers an error that says so.
func (r *Runtime) TestExec(ctx context.Context, issue string, request shimwire.LauncherTestExec) (shimwire.LauncherTestExecResult, error) {
	kind, key := OwnerIssue, issue
	if issue == "" {
		kind, key = OwnerController, r.project
	}
	owner, ok, err := r.owners.Live(ctx, kind, key)
	switch {
	case err != nil:
		return shimwire.LauncherTestExecResult{}, fmt.Errorf("read the actor of %s: %w", key, err)
	case !ok || owner.UID == "":
		return shimwire.LauncherTestExecResult{}, fmt.Errorf("%s %s of project %s: %w", kind, key, r.project, runtime.ErrNoActor)
	}
	link := r.links.Link(owner.UID, owner.UID)
	if link == nil || link.Closed() {
		return shimwire.LauncherTestExecResult{}, fmt.Errorf("actor %s of %s: its launcher is not connected, and a test exec wakes no actor", owner.Name, key)
	}
	result, err := link.TestExec(ctx, request)
	if err != nil {
		return shimwire.LauncherTestExecResult{}, fmt.Errorf("actor %s of %s: %w", owner.Name, key, err)
	}
	return result, nil
}
