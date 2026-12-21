package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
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
			start := record.SuperviseRequest{
				Op: "start", Tree: reconcileRoot, Role: claim.RoleArchitect, Generation: 1, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token),
				Task: workflow.WakeTask(pods.WakeRoleMessage, string(token), workflow.StoppedByExit), ExitWake: true,
			}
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
			machine.Wait()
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

func lateA28HoldPreserved(claim supervise.Claim, source supervise.SuspendSource, starts int) bool {
	return starts == 0 && claim.State == supervise.StateSuspended && claim.SuspendedBy == source &&
		claim.LastStartRow == 0 && claim.Pending == nil
}

func lateA28CheckLaunchDelivery(launches []map[string]any, token claim.Token, deliveryID string) error {
	if deliveryID == "" || len(launches) != 1 || launches[0]["claim"] != string(token) ||
		launches[0]["keptDeliveryId"] != deliveryID {
		return fmt.Errorf("launches = %v; want one worker launch for %s carrying kept delivery %q", launches, token, deliveryID)
	}
	return nil
}

func TestA28ExitWakeLaunchRetainsTheKeptRoleEventID(t *testing.T) {
	const keptDeliveryID = "listener-kept-event-a28"
	for _, id := range []string{"", keptDeliveryID} {
		name := "same worker start without the kept event ID"
		if id != "" {
			name = "worker start carries the kept event ID"
		}
		t.Run(name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			var logs testlog.Buffer
			r.sup.deps.Log = slog.New(slog.NewJSONHandler(&logs, nil))
			r.member(reconcileRoot, "", phase.Implementing)
			token := r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByExit, 0)
			machine := r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByExit, 0)
			start := record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleArchitect, Generation: 1,
				WakeKind: pods.WakeRoleMessage, WakeDetail: string(token), ExitWake: true, KeptDeliveryID: id,
				Task: workflow.WakeTask(pods.WakeRoleMessage, string(token), workflow.StoppedByExit)}
			row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, reconcileRoot, start, time.Now()))
			if err := r.runner.execute(r.ctx, row); err != nil {
				t.Fatal(err)
			}
			machine.Wait()
			if err := r.runner.execute(r.ctx, row); err != nil {
				t.Fatal(err)
			}
			machine.Wait()
			launches := loggedMessages(t, logs.String(), "supervise: launched")
			if len(resumesOf(r.rt, token)) != 1 || len(launches) != 1 || launches[0]["claim"] != string(token) {
				t.Fatalf("want exactly one worker launch of %s: %v", token, launches)
			}
			if id == "" {
				if got, present := launches[0]["keptDeliveryId"]; present {
					t.Fatalf("control launch must omit the kept delivery ID, got %v", got)
				}
			}
			if err := lateA28CheckLaunchDelivery(launches, token, keptDeliveryID); (err == nil) != (id != "") {
				t.Fatalf("kept delivery check for %s: %v", name, err)
			}
		})
	}
}

func TestA28TaskKeepMatchesTheArchitectStartAndBothHoldsBlockIt(t *testing.T) {
	for _, tc := range []struct {
		name       string
		source     supervise.SuspendSource
		bypassKeep bool
		bypassHold bool
	}{
		{"bypass kept task", supervise.SuspendedByExit, true, false},
		{"kept task", supervise.SuspendedByExit, false, false},
		{"bypass operator hold", supervise.SuspendedByOperator, false, true},
		{"operator hold", supervise.SuspendedByOperator, false, false},
		{"bypass controller hold", supervise.SuspendedByController, false, true},
		{"controller hold", supervise.SuspendedByController, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			var logs testlog.Buffer
			r.sup.deps.Log = slog.New(slog.NewJSONHandler(&logs, nil))
			r.member(reconcileRoot, "", phase.Implementing)
			seenByStart := tc.source
			if tc.bypassHold {
				seenByStart = supervise.SuspendedByExit
			}
			token := r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateSuspended, seenByStart, 0)
			machine := r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateSuspended, seenByStart, 0)
			const task = "Review the A28 fixture case: cobalt."
			start := record.SuperviseRequest{
				Op: "start", Tree: reconcileRoot, Role: claim.RoleArchitect, Generation: 1, Task: task,
			}
			if tc.bypassKeep {
				// Use the exit-wake route without a source delivery. This starts the same
				// architect for the same task without deriving provenance from a kept task row.
				start.ExitWake, start.WakeKind, start.WakeDetail = true, pods.WakeRoleMessage, string(token)
			}
			row := mustOutboxRow(t, reconcileRoot, start, time.Now())
			if tc.bypassKeep {
				// Deliver directly to the executor without committing a kept task.
				if err := r.pool.QueryRow(r.ctx, "select nextval(pg_get_serial_sequence('outbox', 'id'))").Scan(&row.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				row = leasedOutboxRow(t, r.pool, r.records, row)
			}
			var kept bool
			if err := r.pool.QueryRow(r.ctx, `select exists(select 1 from outbox where id=$1 and issue=$2
				and kind=$3 and payload->>'task'=$4 and payload->>'role'='architect')`,
				row.ID, reconcileRoot, string(record.OutboxKindSupervise), task).Scan(&kept); err != nil {
				t.Fatal(err)
			}
			err := r.runner.execute(r.ctx, row)
			machine.Wait()
			claimAfter := machine.Claim()
			starts := len(resumesOf(r.rt, token))
			if tc.source != supervise.SuspendedByExit && !tc.bypassHold {
				if !kept || err == nil || !lateA28HoldPreserved(claimAfter, tc.source, starts) {
					t.Fatalf("held task %d: kept %t, err %v, starts %d, claim %+v", row.ID, kept, err, starts, claimAfter)
				}
				return
			}
			if err != nil || starts != 1 || claimAfter.LastStartRow != row.ID || claimAfter.Pending == nil ||
				claimAfter.Pending.ID != fmt.Sprintf("outbox:%d", row.ID) || claimAfter.Pending.Task != task {
				t.Fatalf("task %d did not produce its exact single architect start: err %v, starts %d, claim %+v", row.ID, err, starts, claimAfter)
			}
			if tc.bypassHold && lateA28HoldPreserved(claimAfter, tc.source, starts) {
				t.Fatal("the hold-bypass control did not break the no-start assertion")
			}
			if kept == tc.bypassKeep {
				t.Fatalf("the durable task read = %t during %s; the start alone cannot prove a keep", kept, tc.name)
			}
			if tc.bypassKeep {
				launches := loggedMessages(t, logs.String(), "supervise: launched")
				if len(launches) != 1 || launches[0]["claim"] != string(token) {
					t.Fatalf("control must record exactly one real launch of %s: %v", token, launches)
				}
				if id, present := launches[0]["keptDeliveryId"]; present {
					t.Fatalf("control launch must omit the kept delivery ID, got %v", id)
				}
				if err := lateA28CheckLaunchDelivery(launches, token, claimAfter.Pending.ID); err == nil {
					t.Fatal("the launch reader accepted a worker start without the kept task's delivery ID")
				}
				return
			}
			if !tc.bypassHold {
				if err := r.runner.execute(r.ctx, row); err != nil {
					t.Fatalf("retry the kept task's start: %v", err)
				}
				machine.Wait()
				if err := lateA28CheckLaunchDelivery(loggedMessages(t, logs.String(), "supervise: launched"), token, claimAfter.Pending.ID); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
