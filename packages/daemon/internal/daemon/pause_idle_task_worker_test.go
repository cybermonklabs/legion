package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// seedIdleTaskWorker seeds the issue's role idle in its issue workspace and shows the issue's work as one
// launch-ready task of the role. The task-synchronized daemon gives a phase worker its work by task launch
// only: it gives a ready phase worker no phase task (workflow/catch_up.go claimReady), and its boot and
// resume start no positional step by rule (workflow/resume.go). Call it before the rig boots.
func (r *pauseDaemonRig) seedIdleTaskWorker(work *pauseTaskWork, issue string, role claim.Role) {
	r.t.Helper()
	r.seed(r.root(issue, phase.Implementing), inIssueWorkspace(r.running(issue, role, supervise.StateIdle)))
	work.give(issue, role)
}

// awaitTaskLaunchHeld waits for the boot to bind the role's session to its issue's task launch.
func (r *pauseDaemonRig) awaitTaskLaunchHeld(work *pauseTaskWork, issue string, token claim.Token) {
	r.t.Helper()
	testwait.Eventually(r.t, "the boot to bind "+string(token)+"'s session to its task's launch", func() bool {
		c := r.claim(token)
		return work.bound(issue, "ses-"+string(token)) && c.Pending != nil && c.Pending.TaskLaunch != nil
	})
}
