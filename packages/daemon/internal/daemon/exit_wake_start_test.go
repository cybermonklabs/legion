package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// R2 of dispatch://INFRA-6630: a task for a tree root's architect its own exit suspended wakes it.
// The workflow's wake of such a claim (listenerWakeExited) queues a start row in a wake's shape,
// and the outbox's start executor resumes the claim's kept session for it, since an exit's
// suspension is one the daemon's rules may lift (supervise.Claim.RuleMayResume) and the executor
// finishes without acting only on a wake start of a claim the daemon itself suspended. The same
// start for a root the operator suspended resumes nothing: the operator's hold waits for its own
// resume. A start for a root the daemon suspended finishes without acting.
func TestAStartForARootArchitectItsOwnExitSuspendedResumesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		source supervise.SuspendSource
		// resumed is whether the start resumes the architect's session.
		resumed bool
	}{
		{name: "its own exit", source: supervise.SuspendedByExit, resumed: true},
		{name: "the operator", source: supervise.SuspendedByOperator},
		{name: "the daemon", source: supervise.SuspendedByDaemon},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			r.member(reconcileRoot, "", phase.Implementing)
			token := r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateSuspended, tc.source, 0)
			machine := r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateSuspended, tc.source, 0)
			row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, reconcileRoot, record.SuperviseRequest{
				Op: "start", Tree: reconcileRoot, Role: claim.RoleArchitect, Generation: 1, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token),
				Task: workflow.WakeTask(pods.WakeRoleMessage, string(token), workflow.StoppedByExit),
			}, time.Now()))

			err := r.runner.execute(r.ctx, row)
			resumes := resumesOf(r.rt, token)
			if tc.resumed {
				if err != nil || len(resumes) != 1 {
					t.Fatalf("the wake start: error %v, %d resumes of the architect's session; want it resumed once", err, len(resumes))
				}
				return
			}
			if len(resumes) != 0 || machine.View().State != supervise.StateSuspended {
				t.Fatalf("the wake start of an architect %s suspended: error %v, %d resumes, claim %s; want no resume and the claim suspended",
					tc.source, err, len(resumes), machine.View().State)
			}
		})
	}
}
