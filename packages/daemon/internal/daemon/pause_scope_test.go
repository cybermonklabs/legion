package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const inheritedPauseReason = "a pause an earlier release opened while it ran the controller under every pause"

func newPauseScopeRig(t *testing.T) *pauseDaemonRig {
	t.Helper()
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.WorkerWakesPerMinute = 0
		cfg.AdmissionCap = 8
	})
	r.o.orphanSweep = 200 * time.Millisecond
	return r
}

func (r *pauseDaemonRig) openInheritedPause() int64 {
	r.t.Helper()
	var id int64
	if err := r.pool.QueryRow(r.ctx, `insert into project_pauses (project, began_at, by_kind, reason, holds_controller)
		values ($1, $2, 'operator', $3, false) returning id`, r.cfg.Project, r.clock.Now().UTC(), inheritedPauseReason).Scan(&id); err != nil {
		r.t.Fatalf("open the pause an earlier release opened: %v", err)
	}
	return id
}

func (r *pauseDaemonRig) holdClaim(c supervise.Claim) {
	r.t.Helper()
	held, err := r.pool.Exec(r.ctx, `insert into claim_holds (conversion_id, token, class, project, tree, issue, role, tree_epoch,
			claim_generation, issue_generation, session, held_at)
		select conversion_id, $1, 'operator', $2, $3, $4, $5, 1, $6, 1, $7, $8 from upgrade_cutover where state <> 'reversed'`,
		string(c.Token), r.cfg.Project, c.Tree, c.Issue, string(c.Role), int64(c.Generation), c.Session, r.clock.Now().UTC())
	if err != nil || held.RowsAffected() != 1 {
		r.t.Fatalf("hold %s under the standing cutover = %d rows, %v; want one hold", c.Token, held.RowsAffected(), err)
	}
}

func (r *pauseDaemonRig) standingHolds(token claim.Token) int {
	r.t.Helper()
	return r.count(`select count(*) from claim_holds where token = $1 and consumed_at is null`, string(token))
}

func (r *pauseDaemonRig) controllerGrant() string {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: "ses_controller", Secret: r.controllerSecret}, false)
	if status != http.StatusOK {
		r.t.Fatalf("mint the controller's grant = %d %s, want 200", status, body)
	}
	var minted api.GrantResponse
	if err := json.Unmarshal(body, &minted); err != nil {
		r.t.Fatalf("decode the controller's grant %s: %v", body, err)
	}
	return minted.GrantID
}

func (r *pauseDaemonRig) rebooted(boots int, tokens ...claim.Token) {
	r.t.Helper()
	r.restart()
	r.eventually(fmt.Sprintf("boot %d to start", boots), func() bool {
		for _, line := range r.lines("legion daemon started") {
			if line["boot"] == float64(boots) {
				return true
			}
		}
		return false
	})
	for _, token := range tokens {
		r.settled(token)
	}
}

func (r *pauseDaemonRig) twoSweeps() {
	r.t.Helper()
	for range 2 {
		r.clock.advance(pauseRigOutboxSweep)
		r.awaitFullSweep()
	}
}

func (r *pauseDaemonRig) gates() (paused, controller int64) {
	r.t.Helper()
	deps := r.supervisor().deps
	if id, open := deps.Paused(); open {
		paused = id
	}
	if id, open := deps.PausedController(); open {
		controller = id
	}
	return paused, controller
}

func (r *pauseDaemonRig) storedScope(pause int64) bool {
	r.t.Helper()
	var holds bool
	if err := r.pool.QueryRow(r.ctx, `select holds_controller from project_pauses where id = $1`, pause).Scan(&holds); err != nil {
		r.t.Fatalf("read the scope of pause %d: %v", pause, err)
	}
	return holds
}

func (r *pauseDaemonRig) controllerStops() int {
	r.t.Helper()
	return r.count(`select count(*) from project_pause_stops where issue = '' and role = 'controller'`) +
		r.count(`select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'pause_stop' and payload->>'role' = 'controller'`)
}

func TestAPauseOpenedBeforeTheControllerCouldBeStoppedKeepsTheControllerRunning(t *testing.T) {
	t.Parallel()
	r := newPauseScopeRig(t)
	issue := r.issue(1)
	worker, controller := r.token(issue, claim.RoleImplementer), r.controller()
	r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateIdle))
	inherited := r.openInheritedPause()
	r.boot()

	r.awaitState(worker, supervise.StateQueued, "the boot stops the worker for the inherited pause")
	sh := r.controllerUp()
	r.deliver(controller, "Read the state and report.")
	r.takeTurn(sh, "Read the state and report.")
	r.awaitState(controller, supervise.StateIdle, "the controller's turn under the inherited pause has ended")
	r.twoSweeps()

	held := func(when string) {
		t.Helper()
		if paused, gate := r.gates(); paused != inherited || gate != 0 {
			t.Fatalf("%s the gates read pause %d and controller pause %d, want pause %d and no controller pause: it began with the controller out of its scope",
				when, paused, gate, inherited)
		}
		if launched := len(r.rt.launchesOf(controller)); launched != 1 {
			t.Fatalf("%s the controller was launched %d times, want once", when, launched)
		}
		if stopped := r.rt.suspendedOf(controller); stopped != 0 {
			t.Fatalf("%s the controller's process was stopped %d times, want never", when, stopped)
		}
		if stops := r.controllerStops(); stops != 0 {
			t.Fatalf("%s the store holds %d stops of the controller, want none", when, stops)
		}
		if launched := len(r.rt.launchesOf(worker)); launched != 0 {
			t.Fatalf("%s the worker was launched %d times, want none while the pause stands", when, launched)
		}
		if c := r.claim(worker); c.State != supervise.StateQueued {
			t.Fatalf("%s the worker is %s, want it queued for the pause", when, c.State)
		}
	}
	held("under the inherited pause")

	r.rebooted(2, controller, worker)
	r.twoSweeps()
	held("after the reboot")
	if c := r.claim(controller); c.Locator == nil {
		t.Fatalf("after the reboot the controller is %s with no process, want its process kept", c.State)
	}
	if r.storedScope(inherited) {
		t.Fatalf("pause %d holds the controller after the reboot, want the scope it began with", inherited)
	}
}

func TestAnOperatorsPauseKeepsTheControllerStoppedUntilItsAuthorizedResume(t *testing.T) {
	t.Parallel()
	r := newPauseScopeRig(t)
	worked, kept := r.issue(1), r.issue(2)
	worker, heldWorker, controller := r.token(worked, claim.RoleImplementer), r.token(kept, claim.RoleImplementer), r.controller()
	r.seed(r.root(worked, phase.Implementing), r.running(worked, claim.RoleImplementer, supervise.StateIdle))
	held := r.stopped(kept, claim.RoleImplementer)
	r.seed(r.root(kept, phase.Implementing), held)
	r.holdClaim(held)
	r.boot()
	r.controllerUp()

	stillHeld := func(when string) {
		t.Helper()
		if launched := len(r.rt.launchesOf(heldWorker)); launched != 0 {
			t.Errorf("%s the held claim %s was launched %d times, want none while its hold stands", when, heldWorker, launched)
		}
		if standing := r.standingHolds(heldWorker); standing != 1 {
			t.Errorf("%s %s has %d standing holds, want its one hold unconsumed", when, heldWorker, standing)
		}
	}
	launches := func(when string, controllerWant, workerWant int) {
		t.Helper()
		if got := len(r.rt.launchesOf(controller)); got != controllerWant {
			t.Fatalf("%s the controller was launched %d times, want %d", when, got, controllerWant)
		}
		if got := len(r.rt.launchesOf(worker)); got != workerWant {
			t.Fatalf("%s the worker was launched %d times, want %d", when, got, workerWant)
		}
		stillHeld(when)
	}
	workerBefore := len(r.rt.launchesOf(worker))
	launches("at the boot", 1, workerBefore)

	paused := r.pauseProject()
	r.awaitState(controller, supervise.StateQueued, "the operator's pause stops the idle controller")
	r.awaitState(worker, supervise.StateQueued, "the operator's pause stops the idle worker")
	if !r.storedScope(paused.ID) {
		t.Fatalf("the operator's new pause %d does not hold the controller", paused.ID)
	}
	for _, owed := range []supervise.Claim{r.claim(worker), held} {
		r.enqueue(owed.Issue, record.SuperviseRequest{Op: "start", Tree: owed.Tree, Role: owed.Role, Generation: owed.Generation,
			Task: "Resume the existing phase work.", WakeKind: pods.WakeRoleMessage})
	}
	r.eventually("the pause to hold the owed start of each claim", func() bool {
		pausedNow := r.state().Paused
		return pausedNow != nil && len(heldIn(pausedNow.Held, string(record.OutboxKindSupervise), worked)) == 1 &&
			len(heldIn(pausedNow.Held, string(record.OutboxKindSupervise), kept)) == 1
	})
	r.twoSweeps()
	launches("through two sweeps under the pause", 1, workerBefore)

	r.rebooted(2, controller, worker)
	r.twoSweeps()
	launches("through the reboot and two sweeps under the pause", 1, workerBefore)
	if pausedID, gate := r.gates(); pausedID != paused.ID || gate != paused.ID {
		t.Fatalf("after the reboot the gates read pause %d and controller pause %d, want pause %d for both", pausedID, gate, paused.ID)
	}
	if c := r.claim(controller); c.Locator != nil {
		t.Fatalf("after the reboot the controller is %s with the process %+v, want no process while the pause holds it", c.State, *c.Locator)
	}

	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, false)
	if status != http.StatusForbidden {
		t.Fatalf("a resume without the operator's token = %d %s, want 403", status, body)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/project/resume", api.ProjectResumeRequest{GrantID: "grant-of-nobody"}, false)
	if status != http.StatusForbidden {
		t.Fatalf("a resume with no controller grant = %d %s, want 403", status, body)
	}
	if p := r.state().Paused; p == nil || p.ID != paused.ID {
		t.Fatalf("after two refused resumes the state's pause = %+v, want pause %d still open", p, paused.ID)
	}
	r.twoSweeps()
	launches("after two refused resumes", 1, workerBefore)

	r.resumeProject()
	r.awaitLaunch(controller, 2)
	r.awaitLaunch(worker, workerBefore+1)
	r.twoSweeps()
	launches("after the authorized resume", 2, workerBefore+1)
	if starts := r.startRows(kept, claim.RoleImplementer); len(starts) != 1 {
		t.Errorf("after the authorized resume the held claim's starts are %v, want its one owed start left pending while its hold stands", starts)
	}

	status, body = r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
	if status != http.StatusConflict || !strings.Contains(string(body), pause.CodeNotPaused) {
		t.Fatalf("a repeated resume = %d %s, want 409 %s", status, body, pause.CodeNotPaused)
	}
	r.twoSweeps()
	launches("after a repeated resume", 2, workerBefore+1)

	r.rebooted(3, controller, worker)
	r.twoSweeps()
	launches("after a reboot past the resume", 2, workerBefore+1)
}

func TestTheControllersOwnPauseLeavesTheControllerRunning(t *testing.T) {
	t.Parallel()
	r := newPauseScopeRig(t)
	issue := r.issue(1)
	worker, controller := r.token(issue, claim.RoleImplementer), r.controller()
	r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateIdle))
	r.boot()
	sh := r.controllerUp()

	status, body := r.d.request(http.MethodPost, "/legion/v1/project/pause",
		api.ProjectPauseRequest{GrantID: r.controllerGrant(), Reason: "the model provider is down"}, false)
	if status != http.StatusOK {
		t.Fatalf("the controller's pause = %d %s, want 200", status, body)
	}
	var answer api.ProjectPauseResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode the controller's pause %s: %v", body, err)
	}
	if answer.Pause.By.Kind != string(store.PauseByController) || r.storedScope(answer.Pause.ID) {
		t.Fatalf("the controller's pause %+v holds the controller %t, want a pause by the controller that does not",
			answer.Pause, r.storedScope(answer.Pause.ID))
	}
	r.awaitState(worker, supervise.StateQueued, "the controller's pause stops the idle worker")
	r.deliver(controller, "Read the state and report.")
	r.takeTurn(sh, "Read the state and report.")
	r.awaitState(controller, supervise.StateIdle, "the controller's turn under its own pause has ended")
	r.twoSweeps()

	running := func(when string) {
		t.Helper()
		if paused, gate := r.gates(); paused != answer.Pause.ID || gate != 0 {
			t.Fatalf("%s the gates read pause %d and controller pause %d, want pause %d and no controller pause",
				when, paused, gate, answer.Pause.ID)
		}
		if launched := len(r.rt.launchesOf(controller)); launched != 1 {
			t.Fatalf("%s the controller was launched %d times, want once", when, launched)
		}
		if stopped := r.rt.suspendedOf(controller); stopped != 0 {
			t.Fatalf("%s the controller's process was stopped %d times, want never", when, stopped)
		}
		if stops := r.controllerStops(); stops != 0 {
			t.Fatalf("%s the store holds %d stops of the controller, want none", when, stops)
		}
		if c := r.claim(controller); c.Locator == nil {
			t.Fatalf("%s the controller is %s with no process, want its process kept", when, c.State)
		}
	}
	running("under its own pause")
	r.rebooted(2, controller, worker)
	r.twoSweeps()
	running("after a reboot under its own pause")
}

func TestAControllerStopOwedByAPauseThatExcludesTheControllerIsDropped(t *testing.T) {
	t.Parallel()
	controller := claim.ControllerToken("legion")
	for _, tc := range []struct {
		name  string
		holds bool
	}{
		{name: "a pause that excludes the controller", holds: false},
		{name: "a pause that holds the controller", holds: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseRig(t)
			sup, rt := r.supervisor()
			r.pauses.supervisor = sup
			machine := launchedClaimAs(t, sup, "", "", claim.RoleController, "ses-controller", controller)
			if _, err := r.st.PutClaim(r.ctx, machine.Claim()); err != nil {
				t.Fatalf("store the controller's claim: %v", err)
			}
			before := machine.Claim().State
			var id int64
			if err := r.pool.QueryRow(r.ctx, `insert into project_pauses (project, began_at, by_kind, reason, holds_controller)
				values ('LEGION', now(), 'operator', $1, $2) returning id`, inheritedPauseReason, tc.holds).Scan(&id); err != nil {
				t.Fatalf("open the pause: %v", err)
			}
			held, err := r.st.PauseByID(r.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			stop := store.PauseStopClaim{Claim: controller, Role: claim.RoleController, Generation: machine.Claim().Generation}
			built, err := pause.StopRow(held, stop)
			if err != nil {
				t.Fatalf("build the controller's stop row: %v", err)
			}
			row := record.OutboxRow{Kind: record.OutboxKind(built.Kind), Issue: built.Issue, Payload: built.Payload, NextAt: time.Now()}
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				if tc.holds {
					if _, err := store.OpenPauseStopTx(ctx, tx, held, stop, time.Now()); err != nil {
						return err
					}
				}
				var err error
				row.ID, err = record.NewStore().EnqueueID(ctx, tx, row)
				return err
			}); err != nil {
				t.Fatalf("queue the controller's stop row of pause %d: %v", id, err)
			}
			if err := r.pauses.service.Refresh(r.ctx); err != nil {
				t.Fatalf("set the pause's flags: %v", err)
			}

			runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
				dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
			if err := runner.execute(r.ctx, row); err != nil {
				t.Fatalf("run the controller's stop row of pause %d: %v", id, err)
			}
			want, stops := before, 0
			if tc.holds {
				want, stops = supervise.StateQueued, 1
			}
			if c := machine.Claim(); c.State != want || len(rt.CallsOf("Stop")) != stops {
				t.Fatalf("after the stop row the controller is %s after %d stops, want %s after %d", c.State, len(rt.CallsOf("Stop")), want, stops)
			}
			var ending string
			err = r.pool.QueryRow(r.ctx, `select coalesce(ended_as, '') from project_pause_stops where pause_id = $1 and claim = $2`,
				id, string(controller)).Scan(&ending)
			if tc.holds && (err != nil || ending != string(store.PauseStopStopped)) {
				t.Fatalf("the pause's stop of the controller ended %q (%v), want %s", ending, err, store.PauseStopStopped)
			}
			if !tc.holds && err == nil {
				t.Fatalf("pause %d records a stop of the controller ending %q, want none: it does not hold the controller", id, ending)
			}
		})
	}
}
