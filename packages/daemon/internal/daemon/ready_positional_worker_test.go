package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// R72: a missed update cannot strand eligible work. An earlier release left W's implementer D ready in
// its pod at the implementing phase, with no task launch. The task-synchronized daemon gives a ready
// phase worker no phase task (workflow/catch_up.go claimReady): the issue's task reconcile binds or
// replaces it. Dispatch shows W's work as the upgrade's import leaves it, a selected task plan whose
// implementer task is launch-ready, and the boot binds D's own session to that task's launch.
func TestABootGivesItsTaskToAReadyPositionalWorkerAnEarlierReleaseLeft(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	W := r.issue(1)
	D := r.token(W, claim.RoleImplementer)
	r.seed(r.root(W, phase.Implementing), r.readyInIssueWorkspace(W, claim.RoleImplementer))
	work := r.taskWork()
	work.give(W, claim.RoleImplementer)
	r.boot()

	if !testwait.Holds(2*time.Minute, testwait.Poll, func() bool {
		return work.bound(W, "ses-"+string(D)) && r.count(`select count(*) from task_agent_launches where issue = $1 and claim_token = $2`, W, string(D)) == 1
	}) {
		var about []string
		for line := range strings.Lines(r.logs.String()) {
			if strings.Contains(line, W) || strings.Contains(line, string(D)) {
				about = append(about, strings.TrimSpace(line))
			}
		}
		t.Fatalf("the boot left W's ready implementer %s unbound while Dispatch shows its launch-ready task (R72): "+
			"%d bindings asked of Dispatch. The daemon's lines about W:\n%s", D, work.boundTo(W), strings.Join(about, "\n"))
	}
}
