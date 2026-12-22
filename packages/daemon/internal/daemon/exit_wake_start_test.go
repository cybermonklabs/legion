package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A task for a tree root's architect its own exit suspended wakes it.
// The workflow's wake of such a claim (listenerWakeExited) queues a start row in a wake's shape,
// marked as an exit's wake (record.SuperviseRequest.ExitWake), and the outbox's start executor
// resumes the claim's kept session for it, since an exit's suspension is one the daemon's rules may
// lift (supervise.Claim.RuleMayResume). Every other claim the start meets, it finishes without
// acting: the executor passes over a wake start of a claim the daemon itself suspended, and an
// exit's wake start of a claim no longer suspended by its exit. So the same start for a root the
// operator or the controller suspended resumes nothing, since each of their holds waits for its own
// resume, and one for a root another resume already brought back, as a delivery's exitWake does
// when this start is queued after its read, resumes nothing, records no start and hands the running
// session no task that says its own exit stopped it.
//
// A task's start, which no wake queued and which carries a task for the root's architect, resumes
// the root its own exit suspended once too, by the same rule. It names no phase, as main's
// architect starts name none (workflow's childArchitectStart): an architect's only run is the
// owner's acceptance, so a start naming another phase stands on no run and finishes unrun
// (outboxStartStands). For a root the operator
// or the controller suspended it resumes nothing either, records no start and gives no task: it
// waits on its row's backoff, its error the hold's (supervise.Claim.RuleHoldError), until a resume
// lifts that hold.
func TestAStartForARootArchitectItsOwnExitSuspendedResumesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		state  supervise.ClaimState
		source supervise.SuspendSource
		// phaseTask is whether the start is a phase task's start rather than the wake of the
		// architect's own exit.
		phaseTask bool
		// resumed is whether the start resumes the architect's session.
		resumed bool
		// hold is the hold a start that resumes nothing waits on (supervise.Claim.RuleHoldError),
		// nil for a start that finishes without acting.
		hold error
	}{
		{name: "its own exit", state: supervise.StateSuspended, source: supervise.SuspendedByExit, resumed: true},
		{name: "the operator", state: supervise.StateSuspended, source: supervise.SuspendedByOperator},
		{name: "the controller", state: supervise.StateSuspended, source: supervise.SuspendedByController},
		{name: "the daemon", state: supervise.StateSuspended, source: supervise.SuspendedByDaemon},
		{name: "a resume that came first", state: supervise.StateIdle},
		{name: "a phase task's start, its own exit", state: supervise.StateSuspended, source: supervise.SuspendedByExit, phaseTask: true, resumed: true},
		{name: "a phase task's start, the operator", state: supervise.StateSuspended, source: supervise.SuspendedByOperator, phaseTask: true,
			hold: supervise.ErrHeldByOperator},
		{name: "a phase task's start, the controller", state: supervise.StateSuspended, source: supervise.SuspendedByController, phaseTask: true,
			hold: supervise.ErrHeldByController},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			r.member(reconcileRoot, "", phase.Implementing)
			token := r.holder(reconcileRoot, claim.RoleArchitect, tc.state, tc.source, 0)
			machine := r.machine(reconcileRoot, claim.RoleArchitect, tc.state, tc.source, 0)
			start := exitWakeStart(reconcileRoot, claim.RoleArchitect, token)
			if tc.phaseTask {
				start = record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleArchitect, Generation: 1, Task: "review the issue"}
			}
			row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, reconcileRoot, start, time.Now()))

			err := r.runner.execute(r.ctx, row)
			resumes := resumesOf(r.rt, token)
			if tc.resumed {
				if err != nil || len(resumes) != 1 {
					t.Fatalf("the start: error %v, %d resumes of the architect's session; want it resumed once", err, len(resumes))
				}
				return
			}
			testwait.Returns(t, "the architect's machine's decisions in flight to end", machine.Wait)
			held := machine.Claim()
			if tc.hold != nil && (!errors.Is(err, tc.hold) || !strings.HasSuffix(err.Error(), held.RuleHoldError().Error())) {
				t.Fatalf("the start of an architect %s by %q: error %v; want it waiting on the hold: %v", tc.state, tc.source, err, held.RuleHoldError())
			}
			if tc.hold == nil && err != nil {
				t.Fatalf("the start of an architect %s by %q: error %v; want it finished without acting", tc.state, tc.source, err)
			}
			if len(resumes) != 0 || held.State != tc.state || held.LastStartRow != 0 || held.Pending != nil {
				t.Fatalf("the start of an architect %s by %q: %d resumes, claim %s, start row %d, task %+v; "+
					"want no resume, no start and no task", tc.state, tc.source, len(resumes), held.State, held.LastStartRow, held.Pending)
			}
		})
	}
}

// exitWakeStart is the start a wake of a role message queues for the role of tree's root whose
// claim token its own exit suspended (workflow's listenerWakeExited): its task says the exit
// stopped the session and this wake starts it again.
func exitWakeStart(tree string, role claim.Role, token claim.Token) record.SuperviseRequest {
	return record.SuperviseRequest{
		Op: "start", Tree: tree, Role: role, Generation: 1, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token),
		Task: workflow.WakeTask(pods.WakeRoleMessage, string(token), workflow.StoppedByExit), ExitWake: true,
	}
}
