package daemon

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The retro is work of its recorded agent, not every claim of a verifying issue and not
// necessarily the implementer's own claim. Both its restart and a new start wait under work.
func TestWorkHoldKeepsTheActiveRetroInVerifying(t *testing.T) {
	t.Parallel()
	for _, agent := range []record.StoredClaim{
		{Role: claim.RoleImplementer},
		{Role: claim.RolePlanner},
		{Role: claim.RoleImplementer, Token: mustClaimToken(t, ownersChild, claim.Role("implementer-2"))},
	} {
		name := string(agent.Role)
		if agent.Token != "" {
			name = string(agent.Token)
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := retroBesideTheMergeWorking(t, phase.Verifying, config.HoldWork, agent, nil)
			otherRole := claim.RoleTester
			if agent.Token != "" {
				otherRole = claim.RoleImplementer
			}
			otherToken := m.tokenOf(m.child.Key, otherRole)
			other := launchedClaimAs(t, m.sup, m.tree.key, m.child.Key, otherRole, "ses-other", otherToken)
			if err := other.Handle(m.ctx, supervise.StreamTurnStart{Claim: otherToken}); err != nil {
				t.Fatal(err)
			}
			m.closeRetroTurn()
			if c := other.Claim(); c.WorkHeld() || c.State != supervise.StateWorking {
				t.Fatalf("the other verifying claim is %s, held %v; want its turn unchanged", c.State, c.WorkHeld())
			}
			m.cutRetroTurn()
			m.drain()
			if !m.machine.Claim().StoppedByHold() || len(m.retroStarts()) != 1 {
				t.Fatalf("the retro is %s with starts %+v, want stopped with one fenced restart", m.machine.Claim().State, m.retroStarts())
			}
			m.approve(4, 12)
			m.drain()
			m.wantRetroRestarted()
			m.machine.Wait()
			readyClaimAs(t, m.sup, m.token, agent.Role, "ses-implementer")
			awaitSent(t, m.machine)
			takeHeldTask(m.ctx, t, m.machine, m.token)
			if got := m.machine.Claim().ServingRetro(); got != supervise.RetroRun(m.child.Generation) {
				t.Fatalf("the resumed agent serves retro %d, want %d", got, m.child.Generation)
			}
		})
	}
	t.Run("start leaves the active retro running", func(t *testing.T) {
		t.Parallel()
		m := retroBesideTheMergeWorking(t, phase.Verifying, config.HoldStart, record.StoredClaim{Role: claim.RoleImplementer}, nil)
		m.close(4)
		m.drain()
		if c := m.machine.Claim(); c.WorkHeld() || c.State != supervise.StateWorking || c.ServingRetro() != 1 {
			t.Fatalf("under start the retro is %s, held %v, serving %d; want its turn unchanged", c.State, c.WorkHeld(), c.ServingRetro())
		}
	})
	t.Run("an operator resumes the cut retro while the gate stays closed", func(t *testing.T) {
		t.Parallel()
		m := retroBesideTheMergeWorking(t, phase.Verifying, config.HoldWork, record.StoredClaim{Role: claim.RoleImplementer}, nil)
		m.closeRetroTurn()
		m.cutRetroTurn()
		m.drain()
		if err := m.machine.Handle(m.ctx, supervise.RequestResume{Claim: m.token, By: supervise.SuspendedByOperator}); err != nil {
			t.Fatal(err)
		}
		m.machine.Wait()
		readyClaimAs(t, m.sup, m.token, claim.RoleImplementer, "ses-implementer")
		awaitSent(t, m.machine)
		takeHeldTask(m.ctx, t, m.machine, m.token)
		if c := m.machine.Claim(); c.WorkHeld() || c.ServingRetro() != 1 {
			t.Fatalf("the operator's resumed retro is held %v, serving %d; want its task to go on", c.WorkHeld(), c.ServingRetro())
		}
	})
}

func (m *heldMember) closeRetroTurn() {
	m.t.Helper()
	m.close(4)
	m.runOnce()
	m.runOnce()
	if c := m.machine.Claim(); !c.WorkHeld() || c.State != supervise.StateWorking {
		m.t.Fatalf("after the close the retro agent is %s, held %v; want its turn held to its end or deadline", c.State, c.WorkHeld())
	}
}

func (m *heldMember) cutRetroTurn() {
	m.t.Helper()
	if fired := m.clock.fire(holdGrace); fired != 1 {
		m.t.Fatalf("the retro's deadline fired %d timers, want one", fired)
	}
	if !m.machine.Claim().StoppedByHold() {
		m.t.Fatalf("after the deadline the retro agent is %s by %q, want stopped by the hold", m.machine.Claim().State, m.machine.Claim().SuspendedBy)
	}
}

// productionLook binds a real open production term to the child's merge and current generation,
// so a boot keeps the issue verifying rather than correctly closing a goal with no terms left.
func (m *heldMember) productionLook(role claim.Role) record.ProductionCheck {
	m.t.Helper()
	check := openCheck(m.child, "a1b2c3d4")
	check.Role, check.Number = role, 43
	check.Generation, check.OpenedGeneration = m.child.Generation, m.child.Generation
	m.inTx(func(tx pgx.Tx) error {
		if _, err := m.records.PutMergeSnapshot(m.ctx, tx, m.child.Key, record.Merge{
			Number: check.Number, SHA: check.MergeSHA, Repo: m.child.Repo, Base: "main", MergedAt: check.OpenedAt,
		}); err != nil {
			return err
		}
		return m.records.PutProductionCheck(m.ctx, tx, check)
	})
	m.productionCheckRole = role
	m.deploy(m.tree.hold)
	return check
}

func (m *heldMember) verifyingChild() record.Issue {
	verifying := m.child
	verifying.Phase, verifying.Status, verifying.DispatchStatus = phase.Verifying, workflow.PhaseStatus(phase.Verifying), workflow.PhaseStatus(phase.Verifying)
	return verifying
}

func (m *heldMember) verifiesWithoutALook() {
	m.t.Helper()
	m.child = m.verifyingChild()
	m.inTx(func(tx pgx.Tx) error {
		if err := m.records.MoveTask(m.ctx, tx, m.child.Key, m.child.Generation, "a",
			record.TaskPlace{Kind: record.PlaceMerge}, record.TaskDone); err != nil {
			return err
		}
		return m.records.PutIssue(m.ctx, tx, m.child)
	})
}

func TestWorkHoldKeepsARetroThatEntersVerifying(t *testing.T) {
	t.Parallel()
	for _, cutFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop already written %t", cutFirst), func(t *testing.T) {
			t.Parallel()
			m := retroBesideTheMergeWorking(t, phase.Merging, config.HoldWork, record.StoredClaim{Role: claim.RoleImplementer}, nil)
			m.closeRetroTurn()
			if cutFirst {
				m.cutRetroTurn()
			}
			m.verifiesWithoutALook()
			if got, err := m.trees.WorkHoldStands(m.ctx, m.child.Tree, supervise.HoldWork{
				Issue: m.child.Key, Agent: m.token, Retro: supervise.RetroRun(m.child.Generation),
			}); err != nil || got != supervise.WorkHoldRetro {
				t.Fatalf("the hold after the move reads %s, %v; want the current retro held in verifying", got, err)
			}
			if !cutFirst {
				m.cutRetroTurn()
			}
			m.drain()
			if !m.machine.Claim().StoppedByHold() {
				t.Fatal("entering verifying released the retro while the gate stayed closed")
			}
			m.approve(4, 12)
			m.drain()
			p := m.wantRetroRestarted()
			if !strings.HasPrefix(p.Task, m.opening(4, 4)+"\n\n") {
				t.Fatalf("the resumed retro task %q lacks the opening", p.Task)
			}
		})
	}
}

func TestWorkHoldRecoversTheVerifyingRetroAtBoot(t *testing.T) {
	t.Parallel()
	for _, hold := range []config.Hold{config.HoldWork, config.HoldStart} {
		t.Run(string(hold), func(t *testing.T) {
			t.Parallel()
			m := retroBesideTheMergeWorking(t, phase.Verifying, config.HoldWork, record.StoredClaim{Role: claim.RoleImplementer},
				func(r *workHoldRig, _ claim.Token) { r.sup.deps.WorkHoldStopAfterLeave = nil })
			m.productionLook(claim.RoleTester)
			m.closeRetroTurn()
			m.cutRetroTurn()
			if len(m.retroStarts()) != 0 {
				t.Fatal("the stop with no callback queued a restart before the simulated daemon restart")
			}
			m.restartBeforeTheBoot()
			var found bool
			m.machine, found = m.sup.Machine(m.token)
			if !found || !m.machine.Claim().StoppedByHold() {
				t.Fatal("the restart lost the retro's stored hold")
			}
			m.deploy(hold)
			m.apply("boot", intake.DaemonBooted{})
			if hold == config.HoldWork {
				m.drain()
				if !m.machine.Claim().StoppedByHold() {
					t.Fatal("the boot released the retro before the gate opened")
				}
				m.approve(4, 12)
			}
			m.drain()
			m.wantRetroRestarted()
		})
	}
}

func TestWorkHoldRecoversALateVerifyingRetroStop(t *testing.T) {
	t.Parallel()
	var slow slowProcessStop
	m := retroBesideTheMergeWorking(t, phase.Verifying, config.HoldWork, record.StoredClaim{Role: claim.RoleImplementer},
		func(r *workHoldRig, token claim.Token) {
			slow = slowProcessStop{Runtime: r.rt, token: token, stopping: make(chan struct{}), proceed: make(chan struct{})}
			r.sup.deps.Runtime = slow
		})
	m.closeRetroTurn()
	letGo := sync.OnceFunc(func() { close(slow.proceed) })
	t.Cleanup(letGo)
	stopped := m.inBackground(func() error {
		if fired := m.clock.fire(holdGrace); fired != 1 {
			return fmt.Errorf("the deadline fired %d timers, want one", fired)
		}
		return nil
	})
	select {
	case <-slow.stopping:
	case err := <-stopped:
		t.Fatalf("the stop returned %v before reaching the runtime", err)
	}
	m.approve(4, 12)
	letGo()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	m.drain()
	m.wantRetroRestarted()
}

func TestWorkHoldLeavesEndedOrOldVerifyingRetrosAlone(t *testing.T) {
	t.Parallel()
	for _, cause := range []record.RetroEndCause{record.RetroEndReport, record.RetroEndBound, record.RetroEndTodo, record.RetroEndReturn, record.RetroEndNextChange} {
		t.Run(string(cause), func(t *testing.T) {
			t.Parallel()
			m := retroBesideTheMergeWorking(t, phase.Verifying, config.HoldWork, record.StoredClaim{Role: claim.RoleImplementer}, nil)
			m.inTx(func(tx pgx.Tx) error {
				outcome := record.RetroOutcomeStopped
				if cause == record.RetroEndReport {
					outcome = record.RetroOutcomePassed
				}
				_, _, err := m.records.EndRetroAfterClose(m.ctx, tx, m.child.Key, m.child.Generation,
					m.clock.Now(), outcome, cause)
				return err
			})
			m.close(4)
			m.drain()
			if m.machine.Claim().WorkHeld() || len(m.retroStarts()) != 0 {
				t.Fatal("an ended retro acquired a stale stop or restart")
			}
		})
	}
	t.Run("the open record belongs to an earlier run", func(t *testing.T) {
		t.Parallel()
		m := retroBesideTheMergeWorking(t, phase.Verifying, config.HoldWork, record.StoredClaim{Role: claim.RoleImplementer}, nil)
		m.child.Generation++
		m.inTx(func(tx pgx.Tx) error { return m.records.PutIssue(m.ctx, tx, m.child) })
		m.close(4)
		m.drain()
		if m.machine.Claim().WorkHeld() || len(m.retroStarts()) != 0 {
			t.Fatal("an earlier run's retro acquired a stale stop or restart")
		}
	})
}

// Both task orders retain their own report routing. A look can consume WorkHeld, but cannot
// consume the durable, fenced restart of a retro cut before it. An unread retro already queued
// behind a look is held only after that look's turn ends, never by stopping the look.
func TestWorkHoldKeepsARetroAndALookOfOneClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		retroFirst, closeBeforeOpening bool
	}{{retroFirst: true}, {}, {closeBeforeOpening: true}} {
		retroFirst := tc.retroFirst
		t.Run(fmt.Sprintf("retro turn first %t, close before opening %t", retroFirst, tc.closeBeforeOpening), func(t *testing.T) {
			t.Parallel()
			m := retroBesideTheMergeWorking(t, phase.Verifying, config.HoldWork, record.StoredClaim{Role: claim.RoleImplementer}, nil)
			check := m.productionLook(claim.RoleImplementer)
			facts := &outboxFactHandler{}
			view := &retroOutboxRig{t: t, ctx: m.ctx, pool: m.pool, records: m.records, st: m.trees,
				sup: m.sup, rt: m.rt, runner: m.runner, facts: facts}
			complete := view.completionRoute()
			report := func(req api.HandoffCompleteRequest) (int, string) {
				// The work-hold rig's registration has no API capability by default.
				// Register the same session with one, as the authenticated plugin does.
				c := m.machine.Claim()
				if err := m.machine.Handle(m.ctx, supervise.RequestRegister{Claim: c.Token, Generation: c.Generation,
					Session: c.Session, SessionFile: c.SessionFile, CapabilityHash: []byte("retro-report-capability")}); err != nil {
					t.Fatalf("authenticate the reporting session: %v", err)
				}
				return complete(m.machine, req)
			}
			if !retroFirst {
				endTurn(m.ctx, t, m.machine, m.token)
			}
			look := record.SuperviseRequest{Op: "start", Tree: m.child.Tree, Role: claim.RoleImplementer,
				Generation: m.child.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt,
				LookID: checkLookID, Task: "Production check of " + m.child.Key}
			enqueueOutbox(t, m.pool, m.records, mustOutboxRow(t, m.child.Key, look, m.clock.Now()))
			m.runOnce()
			if retroFirst {
				if m.machine.Claim().ServingRetro() != 1 || m.machine.Claim().Pending.CheckLook.Look != 1 {
					t.Fatal("the queued look took the running retro's identity")
				}
				m.closeRetroTurn()
				m.cutRetroTurn()
				m.drain()
				m.machine.Wait()
				readyClaimAs(t, m.sup, m.token, claim.RoleImplementer, "ses-implementer")
				awaitSent(t, m.machine)
				takeHeldTask(m.ctx, t, m.machine, m.token)
				if m.machine.Claim().WorkHeld() || m.machine.Claim().ServingRetro() != 0 || len(m.retroStarts()) != 1 {
					t.Fatal("the exempt look did not run alone while the retro kept its one fenced restart")
				}
			} else {
				awaitSent(t, m.machine)
				takeHeldTask(m.ctx, t, m.machine, m.token)
				start := record.SuperviseRequest{Op: "start", Tree: m.child.Tree, Role: claim.RoleImplementer,
					Generation: m.child.Generation, RetroRun: m.child.Generation, PlanTask: "a", Task: retroBesideTheMergeTask}
				enqueueOutbox(t, m.pool, m.records, mustOutboxRow(t, m.child.Key, start, m.clock.Now()))
				m.runOnce()
				m.close(4)
				m.drain()
				if c := m.machine.Claim(); c.WorkHeld() || c.ServingRetro() != 0 || c.Pending.RetroRun != 1 {
					t.Fatalf("the running look and queued retro are %+v; want the look unheld and the retro unread", c)
				}
			}
			opened := check.OpenedAt
			wake := m.clock.Now().Add(time.Hour)
			if status, body := report(api.HandoffCompleteRequest{Summary: "production does not carry the merge yet", Verdict: "pending",
				CheckOpenedAt: &opened, LookID: checkLookID, WakeAt: &wake}); status != http.StatusOK {
				t.Fatalf("the look's report = %d %s, want 200", status, body)
			}
			if got := facts.facts(); len(got) != 1 {
				t.Fatalf("look facts = %+v, want one", got)
			} else if _, ok := got[0].(intake.CheckReport); !ok {
				t.Fatalf("the look's report became %T, want CheckReport", got[0])
			}
			// The route adapter records facts without applying the workflow. Reflect the
			// pending report: this look ended, the next is not due, and the issue still verifies.
			check.LookOpen, check.WakeAt = false, &wake
			putProductionCheck(t, m.pool, m.records, check)
			endTurn(m.ctx, t, m.machine, m.token)
			m.drain()
			if !retroFirst {
				m.machine.Wait()
				c := m.machine.Claim()
				if c.WorkHeld() || c.State != supervise.StateIdle || c.Pending == nil ||
					c.Pending.RetroRun != 1 || c.Pending.Prompted || !c.Pending.DeliveredAt.IsZero() {
					t.Fatalf("the look ended with %+v; want the live idle claim keeping the retro unsent", c)
				}
			}
			if retroFirst {
				// The look cleared WorkHeld. Stop the now-idle process for the daemon's
				// restart: only the persisted retro start can recover its background work.
				if err := m.machine.Handle(m.ctx, supervise.RequestSuspend{Claim: m.token, By: supervise.SuspendedByDaemon, Reason: "daemon restart"}); err != nil {
					t.Fatal(err)
				}
				m.restart()
				m.sup.deps.Conns.(*fake.Conns).Register(m.token, fake.NewConn())
				var found bool
				m.machine, found = m.sup.Machine(m.token)
				if !found || len(m.retroStarts()) != 1 {
					t.Fatal("the daemon restart lost the retro's queued recovery after the look consumed WorkHeld")
				}
				m.drain()
				if c := m.machine.Claim(); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByDaemon || len(m.retroStarts()) != 1 {
					t.Fatalf("before the opening the restored look agent is %s by %q with starts %+v; want its retro still queued", c.State, c.SuspendedBy, m.retroStarts())
				}
				m.inTx(func(tx pgx.Tx) error {
					issue, err := m.records.Issue(m.ctx, tx, m.child.Key)
					if err == nil && (issue == nil || issue.Phase != phase.Verifying) {
						return fmt.Errorf("the restarted child's record is %+v, want it still verifying", issue)
					}
					return err
				})
				view.sup = m.sup
				complete = view.completionRoute()
			}
			if tc.closeBeforeOpening {
				m.personCloses()
			} else {
				m.approve(4, 12)
			}
			m.drain()
			m.machine.Wait()
			if state := m.machine.Claim().State; state != supervise.StateReady && state != supervise.StateIdle {
				readyClaimAs(t, m.sup, m.token, claim.RoleImplementer, "ses-implementer")
			}
			awaitSent(t, m.machine)
			takeHeldTask(m.ctx, t, m.machine, m.token)
			if c := m.machine.Claim(); c.WorkHeld() || c.ServingRetro() != 1 || c.Pending.CheckLook.Look != 0 {
				t.Fatalf("the opening gave %+v, want the actual retro's task alone", c.Pending)
			}
			if status, body := report(retroReport()); status != http.StatusOK {
				t.Fatalf("the resumed retro's report = %d %s, want 200", status, body)
			}
			if got := facts.facts(); len(got) != 2 {
				t.Fatalf("facts = %+v, want one report for each task", got)
			} else if _, ok := got[1].(intake.RetroReport); !ok {
				t.Fatalf("the resumed retro's report became %T, want RetroReport", got[1])
			}
			if len(m.retroStarts()) != 0 {
				t.Fatal("a second retro restart remains after its task was taken")
			}
		})
	}
}

// unreadRetroBehindALook leaves the first look finished and the retro already queued on the
// live claim, but unsent under work. The claim has served work, so ServingRetro is zero.
func unreadRetroBehindALook(t *testing.T, onRig func(*workHoldRig, claim.Token)) (*heldMember, record.ProductionCheck) {
	t.Helper()
	m := retroBesideTheMergeWorking(t, phase.Verifying, config.HoldWork, record.StoredClaim{Role: claim.RoleImplementer}, onRig)
	check := m.productionLook(claim.RoleImplementer)
	endTurn(m.ctx, t, m.machine, m.token)
	look := record.SuperviseRequest{Op: "start", Tree: m.child.Tree, Role: claim.RoleImplementer,
		Generation: m.child.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt,
		LookID: check.CurrentLookID(), Task: "First production look"}
	enqueueOutbox(t, m.pool, m.records, mustOutboxRow(t, m.child.Key, look, m.clock.Now()))
	m.runOnce()
	awaitSent(t, m.machine)
	takeHeldTask(m.ctx, t, m.machine, m.token)
	retro := record.SuperviseRequest{Op: "start", Tree: m.child.Tree, Role: claim.RoleImplementer,
		Generation: m.child.Generation, RetroRun: m.child.Generation, PlanTask: "a", Task: retroBesideTheMergeTask}
	enqueueOutbox(t, m.pool, m.records, mustOutboxRow(t, m.child.Key, retro, m.clock.Now()))
	m.runOnce()
	m.close(4)
	m.drain()
	// As with the route adapter above, reflect the first look's pending report in the record.
	wake := m.clock.Now().Add(time.Hour)
	check.LookOpen, check.WakeAt = false, &wake
	putProductionCheck(t, m.pool, m.records, check)
	endTurn(m.ctx, t, m.machine, m.token)
	m.drain()
	m.machine.Wait()
	if c := m.machine.Claim(); c.State != supervise.StateIdle || c.WorkHeld() || c.ServingRetro() != 0 ||
		c.Pending == nil || c.Pending.RetroRun != 1 || c.Pending.Prompted || !c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("first look ended with %+v; want the idle claim keeping its unread retro", c)
	}
	return m, check
}

// queueLaterLook writes the next production look and queues its real start without running it.
func (m *heldMember) queueLaterLook(check record.ProductionCheck) record.ProductionCheck {
	m.t.Helper()
	check.Looks++
	check.LookOpen, check.WakeAt = true, nil
	check.LookID, check.LookIDLook = "second-production-look", check.Looks
	putProductionCheck(m.t, m.pool, m.records, check)
	look := record.SuperviseRequest{Op: "start", Tree: m.child.Tree, Role: claim.RoleImplementer,
		Generation: m.child.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt,
		LookID: check.CurrentLookID(), Task: "Second production look"}
	enqueueOutbox(m.t, m.pool, m.records, mustOutboxRow(m.t, m.child.Key, look, m.clock.Now()))
	return check
}

// laterLook starts the next real look of the same production term while the gate stays closed.
func (m *heldMember) laterLook(check record.ProductionCheck) record.ProductionCheck {
	m.t.Helper()
	check = m.queueLaterLook(check)
	m.takeLaterLook(check)
	return check
}

func (m *heldMember) takeLaterLook(check record.ProductionCheck) {
	m.t.Helper()
	m.drain()
	m.machine.Wait()
	if state := m.machine.Claim().State; state != supervise.StateReady && state != supervise.StateIdle {
		readyClaimAs(m.t, m.sup, m.token, claim.RoleImplementer, "ses-implementer")
	}
	if p := m.machine.Claim().Pending; p == nil || p.CheckLook.Look != check.Looks {
		m.t.Fatalf("before the opening the later look left %+v; want look %d, not a blocked row", p, check.Looks)
	}
	awaitSent(m.t, m.machine)
	takeHeldTask(m.ctx, m.t, m.machine, m.token)
	if c := m.machine.Claim(); c.WorkHeld() || c.ServingRetro() != 0 || c.ServingCheck().Look != check.Looks {
		m.t.Fatalf("the exempt later look serves %+v; want look %d alone", c, check.Looks)
	}
}

// reportLaterLookAndRecoverRetro proves both completion routes and the actual task after a
// daemon restart that cannot recover work from a process-local copy or a consumed Pending.
func (m *heldMember) reportLaterLookAndRecoverRetro(check record.ProductionCheck, version int) {
	m.t.Helper()
	facts := &outboxFactHandler{}
	view := &retroOutboxRig{t: m.t, ctx: m.ctx, pool: m.pool, records: m.records, st: m.trees,
		sup: m.sup, rt: m.rt, runner: m.runner, facts: facts}
	complete := view.completionRoute()
	report := func(req api.HandoffCompleteRequest) (int, string) {
		c := m.machine.Claim()
		if err := m.machine.Handle(m.ctx, supervise.RequestRegister{Claim: c.Token, Generation: c.Generation,
			Session: c.Session, SessionFile: c.SessionFile, CapabilityHash: []byte("retro-report-capability")}); err != nil {
			m.t.Fatal(err)
		}
		return complete(m.machine, req)
	}
	wake := m.clock.Now().Add(time.Hour)
	if status, body := report(api.HandoffCompleteRequest{Summary: "production is still pending", Verdict: "pending",
		CheckOpenedAt: &check.OpenedAt, LookID: check.CurrentLookID(), WakeAt: &wake}); status != http.StatusOK {
		m.t.Fatalf("later look report = %d %s, want 200", status, body)
	}
	if got := facts.facts(); len(got) != 1 {
		m.t.Fatalf("later look facts = %+v, want one", got)
	} else if _, ok := got[0].(intake.CheckReport); !ok {
		m.t.Fatalf("later look report became %T, want CheckReport", got[0])
	}
	check.LookOpen, check.WakeAt = false, &wake
	putProductionCheck(m.t, m.pool, m.records, check)
	endTurn(m.ctx, m.t, m.machine, m.token)
	if err := m.machine.Handle(m.ctx, supervise.RequestSuspend{Claim: m.token, By: supervise.SuspendedByDaemon, Reason: "daemon restart"}); err != nil {
		m.t.Fatal(err)
	}
	m.restart()
	conn := fake.NewConn()
	m.sup.deps.Conns.(*fake.Conns).Register(m.token, conn)
	var found bool
	m.machine, found = m.sup.Machine(m.token)
	if !found {
		m.t.Fatal("restart lost the shared agent")
	}
	m.drain()
	starts, taskful := m.retroStarts(), 0
	for _, start := range starts {
		if start.Task != "" {
			taskful++
		}
	}
	if taskful != 1 {
		m.t.Fatalf("after replacement and restart, retro starts = %+v; want one taskful fenced restart", starts)
	}
	if len(conn.Prompts()) != 0 {
		m.t.Fatal("the retro task ran while the gate was closed")
	}
	m.approve(version, 12)
	m.drain()
	m.machine.Wait()
	readyClaimAs(m.t, m.sup, m.token, claim.RoleImplementer, "ses-implementer")
	awaitSent(m.t, m.machine)
	takeHeldTask(m.ctx, m.t, m.machine, m.token)
	if c := m.machine.Claim(); c.WorkHeld() || c.ServingRetro() != 1 || c.Pending.CheckLook.Look != 0 ||
		!strings.Contains(c.Pending.Task, "This issue is not closed: its pull request merged") {
		m.t.Fatalf("opening delivered %+v; want the retro's own task", c.Pending)
	}
	view.sup = m.sup
	complete = view.completionRoute()
	if status, body := report(retroReport()); status != http.StatusOK {
		m.t.Fatalf("retro report = %d %s, want 200", status, body)
	}
	if got := facts.facts(); len(got) != 2 {
		m.t.Fatalf("reports = %+v, want one per task", got)
	} else if _, ok := got[1].(intake.RetroReport); !ok {
		m.t.Fatalf("retro report became %T, want RetroReport", got[1])
	}
	endTurn(m.ctx, m.t, m.machine, m.token)
	m.drain()
	m.machine.Wait()
	if len(conn.Prompts()) != 1 || len(m.retroStarts()) != 0 {
		m.t.Fatalf("after the retro turn, prompts = %d, starts = %+v; want one actual task and no duplicate", len(conn.Prompts()), m.retroStarts())
	}
}

func TestWorkHoldPreservesAStoppedUnreadRetroBeforeItsLook(t *testing.T) {
	t.Parallel()
	for _, missedCallback := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop callback missed %t", missedCallback), func(t *testing.T) {
			t.Parallel()
			var skip atomic.Bool
			skip.Store(missedCallback)
			m, check := unreadRetroBehindALook(t, func(r *workHoldRig, _ claim.Token) {
				preserve := r.sup.deps.WorkHoldStopAfterLeave
				r.sup.deps.WorkHoldStopAfterLeave = func(c supervise.Claim, version int) error {
					if !skip.Load() {
						return preserve(c, version)
					}
					return nil
				}
			})
			// The close's stop reaches the idle agent after the look ended, while its next
			// task is the unread retro. Run the same suspension that the stop's row posts.
			if err := m.machine.Handle(m.ctx, supervise.RequestSuspend{Claim: m.token,
				By: supervise.SuspendedByHold, HoldVersion: 4, Reason: "the close's stop"}); err != nil {
				t.Fatal(err)
			}
			if !m.machine.Claim().StoppedByHold() {
				t.Fatal("the close's stop did not suspend the unread retro's idle agent")
			}
			if c := m.machine.Claim(); c.ServingRetro() != 0 || c.WorkHoldRetro() != 1 {
				t.Fatalf("stopped claim serves retro %d, holds retro %d; want 0 and 1", c.ServingRetro(), c.WorkHoldRetro())
			}
			if !missedCallback && len(m.retroStarts()) != 1 {
				t.Fatal("the unread retro's stop did not preserve its fenced restart")
			}
			skip.Store(false)
			check = m.laterLook(check)
			m.reportLaterLookAndRecoverRetro(check, 4)
		})
	}
}

func TestWorkHoldLetsALaterLookReplaceItsUnreadRetro(t *testing.T) {
	t.Parallel()
	for _, queuedWake := range []bool{false, true} {
		t.Run(fmt.Sprintf("a wake is already queued %t", queuedWake), func(t *testing.T) {
			t.Parallel()
			m, check := unreadRetroBehindALook(t, nil)
			if queuedWake {
				// An opening can queue a wake before another close fences it again.
				// Replacing Pending must preserve a task, not rely on that empty wake.
				wake := record.SuperviseRequest{Op: "start", Tree: m.child.Tree, Role: claim.RoleImplementer,
					Generation: m.child.Generation, RetroRun: m.child.Generation}
				enqueueOutbox(t, m.pool, m.records, mustOutboxRow(t, m.child.Key, wake, m.clock.Now()))
			}
			check = m.laterLook(check)
			m.reportLaterLookAndRecoverRetro(check, 4)
		})
	}
}

func TestWorkHoldKeepsTheUnreadRetroWhenItsRestartFails(t *testing.T) {
	t.Parallel()
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("claim stopped %t", stopped), func(t *testing.T) {
			t.Parallel()
			refused := errors.New("the retro restart could not be recorded")
			var refuse atomic.Bool
			refuse.Store(true)
			m, check := unreadRetroBehindALook(t, func(r *workHoldRig, _ claim.Token) {
				preserve := r.sup.deps.WorkHoldStopAfterLeave
				r.sup.deps.WorkHoldStopAfterLeave = func(c supervise.Claim, version int) error {
					if refuse.Load() {
						return refused
					}
					return preserve(c, version)
				}
			})
			kept := m.machine.Claim().Pending.ID
			if stopped {
				err := m.machine.Handle(m.ctx, supervise.RequestSuspend{Claim: m.token,
					By: supervise.SuspendedByHold, HoldVersion: 4, Reason: "the close's stop"})
				if !errors.Is(err, refused) || !m.machine.Claim().StoppedByHold() {
					t.Fatalf("stop = %v, state %s; want the preservation error with the stop kept", err, m.machine.Claim().State)
				}
			}
			check = m.queueLaterLook(check)
			m.runOnce()
			m.machine.Wait()
			if c := m.machine.Claim(); c.Pending == nil || c.Pending.ID != kept ||
				c.Pending.RetroRun != 1 || c.Pending.Prompted || c.WorkHeld() != stopped {
				t.Fatalf("failed preservation left %+v; want the same unread retro and hold", c)
			}
			var last string
			m.inTx(func(tx pgx.Tx) error {
				return tx.QueryRow(m.ctx, `select last_error from outbox where issue = $1
					and kind = 'supervise' and (payload->>'checkLook')::int = $2`,
					m.child.Key, check.Looks).Scan(&last)
			})
			if !strings.Contains(last, refused.Error()) {
				t.Fatalf("the later look's error = %q, want the preservation failure", last)
			}
			refuse.Store(false)
			m.takeLaterLook(check)
			m.reportLaterLookAndRecoverRetro(check, 4)
		})
	}
}
