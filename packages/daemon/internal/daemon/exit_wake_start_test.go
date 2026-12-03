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

// A task for a tree root's architect its own exit suspended wakes it.
// The workflow's wake of such a claim (listenerWakeExited) queues a start row in a wake's shape,
// marked as an exit's wake (record.SuperviseRequest.ExitWake), and the outbox's start executor
// resumes the claim's kept session for it, since an exit's suspension is one the daemon's rules may
// lift (supervise.Claim.RuleMayResume). Every other claim the start meets, it finishes without
// acting: the executor passes over a wake start of a claim the daemon itself suspended, and an
// exit's wake start of a claim no longer suspended by its exit. So the same start for a root the
// operator suspended resumes nothing, since the operator's hold waits for its own resume, and one
// for a root another resume already brought back, as a delivery's exitWake does when this start is
// queued after its read, resumes nothing, records no start and hands the running session no task
// that says its own exit stopped it.
func TestAStartForARootArchitectItsOwnExitSuspendedResumesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		state  supervise.ClaimState
		source supervise.SuspendSource
		// resumed is whether the start resumes the architect's session.
		resumed bool
	}{
		{name: "its own exit", state: supervise.StateSuspended, source: supervise.SuspendedByExit, resumed: true},
		{name: "the operator", state: supervise.StateSuspended, source: supervise.SuspendedByOperator},
		{name: "the daemon", state: supervise.StateSuspended, source: supervise.SuspendedByDaemon},
		{name: "a resume that came first", state: supervise.StateIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			r.member(reconcileRoot, "", phase.Implementing)
			token := r.holder(reconcileRoot, claim.RoleArchitect, tc.state, tc.source, 0)
			machine := r.machine(reconcileRoot, claim.RoleArchitect, tc.state, tc.source, 0)
			row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, reconcileRoot, record.SuperviseRequest{
				Op: "start", Tree: reconcileRoot, Role: claim.RoleArchitect, Generation: 1, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token),
				Task: workflow.WakeTask(pods.WakeRoleMessage, string(token), workflow.StoppedByExit), ExitWake: true,
			}, time.Now()))

			err := r.runner.execute(r.ctx, row)
			resumes := resumesOf(r.rt, token)
			if tc.resumed {
				if err != nil || len(resumes) != 1 {
					t.Fatalf("the wake start: error %v, %d resumes of the architect's session; want it resumed once", err, len(resumes))
				}
				return
			}
			machine.Wait()
			held := machine.Claim()
			if err != nil || len(resumes) != 0 || held.State != tc.state || held.LastStartRow != 0 || held.Pending != nil {
				t.Fatalf("the wake start of an architect %s by %q: error %v, %d resumes, claim %s, start row %d, task %+v; "+
					"want it finished without acting: no resume, no start and no task", tc.state, tc.source, err, len(resumes), held.State,
					held.LastStartRow, held.Pending)
			}
		})
	}
}
