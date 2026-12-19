package daemon

// Each act a refresh-held telling names ends the hold by its own result, as the telling states it,
// for a role held in a turn and for one held outside a turn, with its work still running: the stop
// (in a turn, the stop ends the turn), the suspension and resume (in a turn, the suspension waits
// for the turn's end), which resumes the role onto a new launch, the fresh session, which the
// daemon takes only outside a turn, and the issue's move to backlog or icebox (in a turn, at the
// turn's end), which stops the issue's agents. None of them ends the hold through the automatic
// refresh. Each act is driven into the machine as its route drives it (internal/api's agent
// actions and freshSession, the workflow's leave and the outbox's suspend), over the pod update
// rig.

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// heldActRig is a pod update rig whose implementer is held, in a turn or outside one, with a job of
// its own running, and whose hold has stood past the limit and been told.
type heldActRig struct {
	*podUpdateRig
	posts  *stalePosts
	inTurn bool
	token  claim.Token
}

// newHeldActRig holds the rig's stale implementer, in a turn (the pass's post decides the turn's
// hold) or outside one (its process's re-registration decides the hold of its report), and tells
// that hold past the limit.
func newHeldActRig(t *testing.T, inTurn bool) *heldActRig {
	t.Helper()
	worker := claim.RoleImplementer
	rig, posts := newHeldSweepRig(t, staleIdle(worker))
	r := &heldActRig{podUpdateRig: rig, posts: posts, inTurn: inTurn, token: rig.tokens[worker]}
	rig.reportsBackgroundWork(worker, "async-job")
	if inTurn {
		rig.envoyTurn(worker)
		claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
		if err != nil {
			t.Fatalf("read the claims for the sweep: %v", err)
		}
		rig.s.refreshStalePlugins(rig.ctx, claims, "sweep")
		rig.awaitPosted(worker)
		rig.wantPublished(worker, supervise.HoldTurn)
	} else {
		rig.reregistersStale(worker)
		rig.wantPublished(worker, supervise.HoldBackground)
	}
	rig.sweepTells()
	rig.clock.advance(tellerLimit + time.Second)
	rig.sweepTells()
	return r
}

// acts is the acts the rig's one telling names.
func (r *heldActRig) acts() string {
	r.t.Helper()
	told := r.tellings()
	if len(told) != 1 {
		r.t.Fatalf("the held role was told %d times, want once: %+v", len(told), told)
	}
	reason := told[0].notice.Reason
	from := strings.Index(reason, "To end the hold, do one of these: ")
	to := strings.Index(reason, " Read the state of the role")
	if from < 0 || to < from {
		r.t.Fatalf("the telling names no acts: %q", reason)
	}
	return reason[from:to]
}

// endsTheTurn ends the held role's turn, as Oh My Pi reports it.
func (r *heldActRig) endsTheTurn() {
	r.t.Helper()
	r.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: r.token})
}

// wantHoldEnded fails the test unless the machine publishes no hold, and nothing relaunched the
// role but what the act itself started (relaunches, the processes the act started).
func (r *heldActRig) wantHoldEnded(relaunches int) {
	r.t.Helper()
	if hold, generation := r.published(claim.RoleImplementer); hold != supervise.HoldNone {
		r.t.Fatalf("the machine still publishes the hold %q of launch %d, want none once the act has ended it", hold, generation)
	}
	if got := len(r.rt.CallsOf("Resume")) + len(r.rt.CallsOf("Spawn")); got != relaunches {
		r.t.Fatalf("%d processes were started for the role, want %d: the act's own, and no refresh", got, relaunches)
	}
}

// suspendedByTheAct fails the test unless the role is suspended by source with no process.
func (r *heldActRig) suspendedByTheAct(source supervise.SuspendSource) {
	r.t.Helper()
	c := r.awaitClaim(claim.RoleImplementer, "the act's suspension to let the process go", func(c supervise.Claim) bool {
		return c.State == supervise.StateSuspended && c.Locator == nil
	})
	if c.SuspendedBy != source {
		r.t.Fatalf("the role is suspended by %q, want %q", c.SuspendedBy, source)
	}
}

// comesBackIn is the role's new process registering on this daemon's contract in session.
func (r *heldActRig) comesBackIn(session string) supervise.Claim {
	r.t.Helper()
	generation := r.claimOf(claim.RoleImplementer).Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: r.token, Generation: generation},
		supervise.RequestRegister{Claim: r.token, Generation: generation, Session: session,
			SessionFile: "/sessions/" + session + ".jsonl", CapabilityHash: []byte(session), PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: r.token, Generation: generation, Session: session},
	} {
		r.handle(claim.RoleImplementer, ev)
	}
	return r.claimOf(claim.RoleImplementer)
}

// movesTheIssueTo is a person's move of the rig's issue to status, applied through the workflow,
// with the outbox then running what the move queued: the suspend of each agent its leave stops.
func (r *heldActRig) movesTheIssueTo(status string) {
	r.t.Helper()
	if err := r.s.applySweepFacts(r.ctx, []sweptFact{{ID: "move-" + status, Fact: intake.DispatchIssue{Key: podUpdateIssue, Seq: 2,
		Type: "issue.updated", Status: status, Title: "The update round", Rank: "U", ResolvedRepo: podUpdateRepo}}}); err != nil {
		r.t.Fatalf("move %s to %s: %v", podUpdateIssue, status, err)
	}
	r.drain()
}

// A role held in a turn and one held outside a turn are each offered every act a phase worker is
// offered, and each act, taken as the telling states it, ends the hold by its own result, as does
// each command of the operator that the message and the alert of a telling its owner did not take
// name (heldOperatorActs): the suspend and then the resume, and the stop.
func TestEachActAHeldRefreshsTellingNamesEndsTheHoldByItsOwnResult(t *testing.T) {
	t.Parallel()
	offered := heldActions(endInTheSession, askToStop, askToSuspend, askFresh, moveToBacklog)
	stops := func(by supervise.SuspendSource) func(r *heldActRig) {
		return func(r *heldActRig) {
			r.handle(claim.RoleImplementer, supervise.RequestStop{Claim: r.token, By: by, Asked: true})
			if c := r.claimOf(claim.RoleImplementer); c.State != supervise.StateRetired || c.Locator != nil {
				r.t.Fatalf("the stopped role is %s at %+v, want it retired with no process", c.State, c.Locator)
			}
			r.wantHoldEnded(0)
		}
	}
	suspendsAndResumes := func(by supervise.SuspendSource) func(r *heldActRig) {
		return func(r *heldActRig) {
			err := rigMachine(r.podUpdateRig, claim.RoleImplementer).Handle(r.ctx, supervise.RequestSuspend{Claim: r.token,
				Reason: "the " + string(by) + " suspended it", By: by, Asked: true})
			if r.inTurn {
				if c := r.claimOf(claim.RoleImplementer); c.State != supervise.StateWorking || !c.SuspensionHeld {
					r.t.Fatalf("the suspension in a turn left the role %s (held %t), want it waiting for the turn's end: %v", c.State, c.SuspensionHeld, err)
				}
				r.endsTheTurn()
			} else if err != nil {
				r.t.Fatalf("the suspension of the idle held role: %v", err)
			}
			r.suspendedByTheAct(by)
			r.wantHoldEnded(0)
			conn := fake.NewConn()
			r.conns.Register(r.token, conn)
			r.workers[claim.RoleImplementer] = conn
			r.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(r.token, podUpdateIssue, podUpdatePod)})
			r.handle(claim.RoleImplementer, supervise.RequestResume{Claim: r.token, By: by})
			if c := r.comesBackIn("ses_implementer"); c.State != supervise.StateReady || c.Generation != 2 || c.PluginContract != api.DaemonAPIVersion() {
				r.t.Fatalf("the resumed role is %s at launch %d on contract %d, want it ready at launch 2 on this daemon's", c.State, c.Generation, c.PluginContract)
			}
			r.wantHoldEnded(1)
		}
	}
	for _, state := range []struct {
		name   string
		inTurn bool
	}{{name: "held outside a turn"}, {name: "held in a turn", inTurn: true}} {
		for _, act := range []struct {
			name string
			take func(r *heldActRig)
		}{
			{name: "the controller's stop", take: stops(supervise.SuspendedByController)},
			{name: "the controller's suspension and resume", take: suspendsAndResumes(supervise.SuspendedByController)},
			{name: "the operator's stop", take: stops(supervise.SuspendedByOperator)},
			{name: "the operator's suspension and resume", take: suspendsAndResumes(supervise.SuspendedByOperator)},
			{name: "the controller's fresh session", take: func(r *heldActRig) {
				err := rigMachine(r.podUpdateRig, claim.RoleImplementer).Handle(r.ctx, supervise.RequestSuspend{Claim: r.token,
					Reason: "fresh session", By: supervise.SuspendedByController, NeverHold: true})
				if r.inTurn {
					var refused *supervise.RefusedError
					if !errors.As(err, &refused) || refused.State != supervise.StateWorking {
						r.t.Fatalf("the fresh session's suspension in a turn answered %v, want the refusal of a claim in a turn", err)
					}
					if hold, _ := r.published(claim.RoleImplementer); hold != supervise.HoldTurn {
						r.t.Fatalf("the refused fresh session left the hold %q, want the turn's hold standing", hold)
					}
					return
				}
				if err != nil {
					r.t.Fatalf("the fresh session's suspension of the idle held role: %v", err)
				}
				r.suspendedByTheAct(supervise.SuspendedByController)
				recorded := "ses_" + string(claim.RoleImplementer)
				r.handle(claim.RoleImplementer, supervise.RequestForgetSession{Claim: r.token, Session: recorded, By: supervise.SuspendedByController})
				conn := fake.NewConn()
				r.conns.Register(r.token, conn)
				r.workers[claim.RoleImplementer] = conn
				r.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(r.token, podUpdateIssue, podUpdatePod)})
				r.handle(claim.RoleImplementer, supervise.RequestResume{Claim: r.token, By: supervise.SuspendedByController})
				if c := r.comesBackIn("ses_implementer_fresh"); c.State != supervise.StateReady || c.Session != "ses_implementer_fresh" {
					r.t.Fatalf("the role after its fresh session is %s in session %q, want it ready in its new session", c.State, c.Session)
				}
				r.wantHoldEnded(1)
			}},
			{name: "a move of the issue to backlog", take: func(r *heldActRig) { r.leavesFor("backlog") }},
			{name: "a move of the issue to icebox", take: func(r *heldActRig) { r.leavesFor("icebox") }},
		} {
			t.Run(state.name+"/"+act.name, func(t *testing.T) {
				t.Parallel()
				r := newHeldActRig(t, state.inTurn)
				if got := r.acts(); got != offered {
					t.Fatalf("the telling offers %q, want %q", got, offered)
				}
				if got := r.posts.of(r.token); len(got) > 1 {
					t.Fatalf("the held role's machine took StalePlugin events %v before the act, want at most the one that held its turn", got)
				}
				act.take(r)
			})
		}
	}
}

// leavesFor is a person's move of the issue to status, which stops its phase worker: at once
// outside a turn, at the turn's end in one.
func (r *heldActRig) leavesFor(status string) {
	r.t.Helper()
	r.movesTheIssueTo(status)
	if r.inTurn {
		if c := r.claimOf(claim.RoleImplementer); c.State != supervise.StateWorking || !c.SuspensionHeld {
			r.t.Fatalf("the move to %s left the role in a turn %s (held %t), want its suspension waiting for the turn's end", status, c.State, c.SuspensionHeld)
		}
		r.endsTheTurn()
	}
	c := r.awaitClaim(claim.RoleImplementer, "the move's suspension to let the process go", func(c supervise.Claim) bool {
		return c.State == supervise.StateSuspended && c.Locator == nil
	})
	if c.SuspendedBy == supervise.SuspendedByReleased {
		r.t.Fatalf("the move to %s suspended the role as released, want it stopped by the issue's leave", status)
	}
	r.wantHoldEnded(0)
}
