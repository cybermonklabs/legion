package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *pauseDaemonRig) stopRow() int64 {
	r.t.Helper()
	var row int64
	if err := r.pool.QueryRow(r.ctx, `select nextval('outbox_id_seq')`).Scan(&row); err != nil {
		r.t.Fatalf("take the outbox row of the stop: %v", err)
	}
	return row
}

func (r *pauseDaemonRig) claimStartRows(token claim.Token) (last, stopped int64) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.ctx, `select last_start_row, stopped_start_row from claims where token = $1`,
		string(token)).Scan(&last, &stopped); err != nil {
		r.t.Fatalf("read the start rows of %s: %v", token, err)
	}
	return last, stopped
}

func TestAStoppedClaimWithNoLaterStartLaunchesNothingAtTheBootsRelaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		stopped  bool
		launches int
	}{
		{name: "a stop released the claim", stopped: true},
		{name: "control: no stop", launches: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseScopeRig(t)
			issue := r.issue(1)
			c := r.unfinished(issue, claim.RoleImplementer)
			if tc.stopped {
				c.StoppedStartRow = r.stopRow()
			}
			r.seed(r.root(issue, phase.Implementing), c)

			r.boot()

			if tc.launches > 0 {
				r.awaitLaunch(c.Token, tc.launches)
			}
			r.settled(c.Token)
			r.twoSweeps()
			if got := len(r.rt.launchesOf(c.Token)); got != tc.launches {
				t.Fatalf("the boot launched the unfinished claim %d times, want %d", got, tc.launches)
			}
			if !tc.stopped {
				return
			}
			if got := r.awaitState(c.Token, supervise.StateQueued, "the boot's release of the unfinished launch"); got.Locator != nil {
				t.Fatalf("the stopped claim records the process %+v, want none", *got.Locator)
			}
			if last, stopped := r.claimStartRows(c.Token); last != 0 || stopped != c.StoppedStartRow {
				t.Fatalf("the stopped claim's rows are last start %d and stop %d, want 0 and %d", last, stopped, c.StoppedStartRow)
			}
		})
	}
}

func TestAStartRowQueuedBeforeTheStopNeverRunsAndOneQueuedAfterItRunsOnce(t *testing.T) {
	t.Parallel()
	const (
		startThenStop = "the start was queued before the stop"
		stopThenStart = "the start was queued after the stop"
		noStop        = "control: no stop"
	)
	for _, tc := range []struct {
		order    string
		launches int
	}{
		{order: startThenStop},
		{order: stopThenStart, launches: 1},
		{order: noStop, launches: 1},
	} {
		t.Run(tc.order, func(t *testing.T) {
			t.Parallel()
			r := newPauseScopeRig(t)
			issue := r.issue(1)
			c := r.stopped(issue, claim.RoleImplementer)
			r.seed(r.root(issue, phase.Implementing), c)
			queue := func() int64 {
				return r.enqueue(issue, record.SuperviseRequest{Op: "start", Tree: c.Tree, Role: c.Role, Generation: c.Generation,
					Task: "Carry the phase work on.", WakeKind: pods.WakeRoleMessage})
			}
			var start, stop int64
			switch tc.order {
			case startThenStop:
				start = queue()
				stop = r.stopRow()
			case stopThenStart:
				stop = r.stopRow()
				start = queue()
			case noStop:
				start = queue()
			}
			if _, err := r.pool.Exec(r.ctx, `update claims set stopped_start_row = $2 where token = $1`, string(c.Token), stop); err != nil {
				t.Fatalf("record the stop of %s: %v", c.Token, err)
			}

			r.boot()

			if tc.launches > 0 {
				r.awaitLaunch(c.Token, tc.launches)
			}
			r.settled(c.Token)
			r.twoSweeps()
			if got := len(r.rt.launchesOf(c.Token)); got != tc.launches {
				t.Fatalf("start row %d of the claim the stop at row %d released made %d launches, want %d", start, stop, got, tc.launches)
			}
			if pending := r.count(`select count(*) from outbox where id = $1`, start); pending != 0 {
				t.Fatalf("start row %d is still queued after two sweeps, want it finished", start)
			}
			wantLast := start
			if tc.order == startThenStop {
				wantLast = 0
			}
			if last, stopped := r.claimStartRows(c.Token); last != wantLast || stopped != stop {
				t.Fatalf("the claim's rows are last start %d and stop %d, want %d and %d", last, stopped, wantLast, stop)
			}
		})
	}
}

func (r *pauseDaemonRig) ownThePhase(c supervise.Claim) {
	r.t.Helper()
	records := record.NewStore()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: c.Issue, Role: c.Role, Claim: c.Token}); err != nil {
			return err
		}
		_, err := recordtest.SeedEntry(ctx, tx, records, c.Issue, c.Role,
			record.RunEntry{Entry: 1, Task: "Carry the phase work on."}, r.clock.Now().UTC())
		return err
	}); err != nil {
		r.t.Fatalf("make %s the owner of %s's open step: %v", c.Token, c.Issue, err)
	}
}

func (r *pauseDaemonRig) refusedOrNone(token claim.Token, what string, ev supervise.Event) {
	r.t.Helper()
	if err := r.machine(token).Handle(r.ctx, ev); err != nil && !errors.Is(err, supervise.ErrStopFenced) {
		r.t.Fatalf("%s of %s answered %v, want the stop's refusal or none", what, token, err)
	}
}

func TestAStopMarkedClaimAtItsFirstBootLaunchesNothingUntilAStartQueuedAfterTheStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		equal bool
		owns  bool
		after int
	}{
		{name: "a start queued after the stop launches once", after: 1},
		{name: "a claim that owns an open step, then a start queued after the stop launches once", owns: true, after: 1},
		{name: "control: a start at the stop's own row launches nothing", equal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseScopeRig(t)
			issue := r.issue(1)
			c := r.stopped(issue, claim.RoleImplementer)
			start := func() int64 {
				return r.enqueue(issue, record.SuperviseRequest{Op: "start", Tree: c.Tree, Role: c.Role, Generation: c.Generation,
					Task: "Carry the phase work on.", WakeKind: pods.WakeRoleMessage})
			}
			var equalRow int64
			if tc.equal {
				equalRow = start()
				c.StoppedStartRow = equalRow
			} else {
				c.StoppedStartRow = r.stopRow()
			}
			r.seed(r.root(issue, phase.Implementing), c)
			if tc.owns {
				r.ownThePhase(c)
			}

			r.boot()
			r.settled(c.Token)
			status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(c.Token)+"/deliver",
				api.DeliverRequest{Task: "A role message for the stopped claim."}, true)
			if status != http.StatusOK && status != http.StatusAccepted && status != http.StatusConflict {
				t.Fatalf("the operator's delivery to the stopped claim = %d; body %s", status, body)
			}
			r.refusedOrNone(c.Token, "a wake", supervise.RequestSpawn{Claim: c.Token})
			r.twoSweeps()

			if got := len(r.rt.launchesOf(c.Token)); got != 0 {
				last, stopped := r.claimStartRows(c.Token)
				t.Fatalf("at its first boot, after a role message and a wake, the stopped claim was launched %d times, want none; its last start row is %d and its stop row %d",
					got, last, stopped)
			}
			if tc.equal {
				if pending := r.count(`select count(*) from outbox where id = $1`, equalRow); pending != 0 {
					t.Fatalf("the start at the stop's own row %d is still queued after two sweeps, want it finished unrun", equalRow)
				}
				return
			}

			later := start()
			r.awaitLaunch(c.Token, tc.after)
			r.settled(c.Token)
			r.twoSweeps()

			r.launchedInItsKeptSession(c.Token, fmt.Sprintf("after start row %d, queued after the stop at row %d,", later, c.StoppedStartRow), tc.after)
			if last, _ := r.claimStartRows(c.Token); last != later {
				t.Fatalf("the claim's last start row is %d, want %d, the start queued after the stop", last, later)
			}
		})
	}
}

func TestAHoldConsumedBeforeADaemonDiedLaunchesItsClaimOnceAtTheReboot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		consumed bool
		launches int
	}{
		{name: "the consumption committed and its launch was not made", consumed: true, launches: 1},
		{name: "control: no consumption", launches: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseScopeRig(t)
			issue := r.issue(1)
			c := r.stopped(issue, claim.RoleImplementer)
			r.seed(r.root(issue, phase.Implementing), c)
			r.holdClaim(c)
			r.boot()
			r.settled(c.Token)
			r.d.stop()
			if tc.consumed {
				if _, err := store.ConsumeClaimHold(r.ctx, r.pool, store.ConsumeClaimHoldRequest{Token: c.Token, By: store.HoldByOperator,
					ConsumptionID: "the consumption a dead daemon committed",
					IssueStands:   func(issuePhase, status string) bool { return true }}); err != nil {
					t.Fatalf("consume the hold of %s in the store alone: %v", c.Token, err)
				}
			}

			rebindHeldPorts(r.t, &r.cfg)
			r.boot()
			if tc.launches > 0 {
				r.awaitLaunch(c.Token, tc.launches)
			}
			r.settled(c.Token)
			r.twoSweeps()

			r.launchedInItsKeptSession(c.Token, "after the reboot", tc.launches)
			if got := r.standingHolds(c.Token); got != 1-tc.launches {
				t.Fatalf("%s holds %d standing holds after the reboot, want %d", c.Token, got, 1-tc.launches)
			}
		})
	}
}

const stoppedTaskAgent = "alice"

func (h *heldLaunchRig) take(task string) {
	h.t.Helper()
	saved, err := h.st.ReserveTaskTake(h.t.Context(), custodyTestIssue, task, 5)
	if err != nil {
		h.t.Fatal(err)
	}
	attempt := uuid.NewSHA1(uuid.NameSpaceOID, []byte(task)).String()
	if err := h.st.RecordTaskTake(h.t.Context(), saved, attempt); err != nil {
		h.t.Fatal(err)
	}
	h.team, h.attempts[task] = saved.TeamRun, attempt
}

func (h *heldLaunchRig) launchAgentTask(w *workflowRuntime, task string) {
	h.t.Helper()
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}
	for key, attempt := range h.attempts {
		snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: attempt, TaskKey: key, TeamRun: h.team,
			Definition: dispatch.WorkflowTask{ID: key, Role: "implementer", Agent: stoppedTaskAgent}, Current: true})
	}
	slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: h.team, Attempt: h.attempts[task], LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(h.t.Context(), snapshot, slot); err != nil {
		h.t.Logf("the launch of task %s answered %v", task, err)
	}
}

func (h *heldLaunchRig) stopRow() int64 {
	h.t.Helper()
	var row int64
	if err := h.st.Pool().QueryRow(h.t.Context(), `select nextval('outbox_id_seq')`).Scan(&row); err != nil {
		h.t.Fatalf("take the outbox row of the stop: %v", err)
	}
	return row
}

func (h *heldLaunchRig) agentWorker() claim.Token {
	h.t.Helper()
	token, err := claim.AgentToken("legion", custodyTestIssue, claim.Agent(stoppedTaskAgent))
	if err != nil {
		h.t.Fatal(err)
	}
	return token
}

func (h *heldLaunchRig) startRows(token claim.Token) (last, stopped int64) {
	h.t.Helper()
	if err := h.st.Pool().QueryRow(h.t.Context(), `select last_start_row, stopped_start_row from claims where token = $1`,
		string(token)).Scan(&last, &stopped); err != nil {
		h.t.Fatalf("read the start rows of %s: %v", token, err)
	}
	return last, stopped
}

func TestAStoppedWorkerRefusesATaskTakenBeforeTheStopAndRunsOneTakenAfterItOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stopped bool
		before  int
	}{
		{name: "a stop released the worker", stopped: true},
		{name: "control: no stop", before: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHeldLaunchRig(t)
			worker := h.agentWorker()
			h.take("before")
			var stop int64
			if tc.stopped {
				stop = h.stopRow()
			}
			if err := h.st.AdmitTaskClaim(t.Context(), supervise.Claim{Token: worker, Project: "legion", Issue: custodyTestIssue,
				Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued, StoppedStartRow: stop}); err != nil {
				t.Fatal(err)
			}
			w := h.runtime()

			h.launchAgentTask(w, "before")

			if got, found := h.worker("before"); !found || got != worker {
				t.Fatalf("the task taken before the stop reserved a launch of %q (found %t), want one of the worker %s", got, found, worker)
			}
			if got := h.spawns("before"); got != tc.before {
				t.Fatalf("the task taken before the stop spawned %d processes, want %d", got, tc.before)
			}
			if !tc.stopped {
				return
			}
			if last, stopped := h.startRows(worker); last != 0 || stopped != stop {
				t.Fatalf("after the task taken before the stop, the worker's rows are last start %d and stop %d, want 0 and %d", last, stopped, stop)
			}

			delete(h.attempts, "before")
			h.take("after")
			h.launchAgentTask(w, "after")
			h.launchAgentTask(w, "after")

			if got := h.spawns("after"); got != 1 {
				t.Fatalf("the task taken after the stop spawned %d processes of the worker, want 1", got)
			}
			if last, stopped := h.startRows(worker); last <= stop || stopped != stop {
				t.Fatalf("after the task taken after the stop, the worker's rows are last start %d and stop %d, want a start above %d", last, stopped, stop)
			}
		})
	}
}
