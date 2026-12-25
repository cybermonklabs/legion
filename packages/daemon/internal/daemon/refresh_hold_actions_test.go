package daemon

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type heldActRig struct {
	*podUpdateRig
	posts       *stalePosts
	inTurn      bool
	token       claim.Token
	operatorAPI http.Handler
}

func newHeldActRig(t *testing.T, inTurn bool) *heldActRig {
	t.Helper()
	worker := claim.RoleImplementer
	rig, posts := newHeldSweepRig(t, staleIdle(worker))
	r := &heldActRig{podUpdateRig: rig, posts: posts, inTurn: inTurn, token: rig.tokens[worker],
		operatorAPI: api.NewServer("127.0.0.1", 0, api.Options{Supervisor: rig.sup, Project: podUpdateProject, DispatchProject: "LEGION",
			OperatorToken: testOperatorToken, Pool: rig.pool, Record: rig.records, Log: quietLogger()}).Handler}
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

func (r *heldActRig) endsTheTurn() {
	r.t.Helper()
	r.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: r.token})
}

func (r *heldActRig) wantHoldEnded(relaunches int) {
	r.t.Helper()
	if hold, generation := r.published(claim.RoleImplementer); hold != supervise.HoldNone {
		r.t.Fatalf("the machine still publishes the hold %q of launch %d, want none once the act has ended it", hold, generation)
	}
	if got := len(r.rt.CallsOf("Resume")) + len(r.rt.CallsOf("Spawn")); got != relaunches {
		r.t.Fatalf("%d processes were started for the role, want %d: the act's own, and no refresh", got, relaunches)
	}
}

func (r *heldActRig) suspendedByTheAct(source supervise.SuspendSource) {
	r.t.Helper()
	c := r.awaitClaim(claim.RoleImplementer, "the act's suspension to let the process go", func(c supervise.Claim) bool {
		return c.State == supervise.StateSuspended && c.Locator == nil
	})
	if c.SuspendedBy != source {
		r.t.Fatalf("the role is suspended by %q, want %q", c.SuspendedBy, source)
	}
}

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

func (r *heldActRig) movesTheIssueTo(status string) {
	r.t.Helper()
	if _, err := intake.ApplyFact(r.ctx, r.pool, terminalSource, "move-"+status, intake.DispatchIssue{Key: podUpdateIssue, Seq: 2,
		Type: "issue.updated", Status: status, Title: "The update round", Rank: "U", ResolvedRepo: podUpdateRepo}, r.engine); err != nil {
		r.t.Fatalf("move %s to %s: %v", podUpdateIssue, status, err)
	}
	r.drain()
}

// A role held in a turn and one held outside a turn are each offered every act a phase worker is
// offered, and each act, taken as the telling states it, ends the hold by its own result, as does
// each command of the operator that the message and the alert of a telling its owner did not take
// name (heldOperatorActs), sent to the daemon's operator route as `legion claims` sends it: the
// suspend and then the resume, and the stop.
func TestEachActAHeldRefreshsTellingNamesEndsTheHoldByItsOwnResult(t *testing.T) {
	t.Parallel()
	offered := heldActions(endInTheSession, askToStop, askToSuspend, askFresh, moveToBacklog)
	stops := func(r *heldActRig) {
		r.handle(claim.RoleImplementer, supervise.RequestStop{Claim: r.token, By: supervise.SuspendedByController, Asked: true})
		if c := r.claimOf(claim.RoleImplementer); c.State != supervise.StateRetired || c.Locator != nil {
			r.t.Fatalf("the stopped role is %s at %+v, want it retired with no process", c.State, c.Locator)
		}
		r.wantHoldEnded(0)
	}
	suspendsAndResumes := func(r *heldActRig) {
		err := rigMachine(r.podUpdateRig, claim.RoleImplementer).Handle(r.ctx, supervise.RequestSuspend{Claim: r.token,
			Reason: "the controller suspended it", By: supervise.SuspendedByController, Asked: true})
		if r.inTurn {
			if c := r.claimOf(claim.RoleImplementer); c.State != supervise.StateWorking || !c.SuspensionHeld {
				r.t.Fatalf("the suspension in a turn left the role %s (held %t), want it waiting for the turn's end: %v", c.State, c.SuspensionHeld, err)
			}
			r.endsTheTurn()
		} else if err != nil {
			r.t.Fatalf("the suspension of the idle held role: %v", err)
		}
		r.suspendedByTheAct(supervise.SuspendedByController)
		r.wantHoldEnded(0)
		r.scriptsTheResume()
		r.handle(claim.RoleImplementer, supervise.RequestResume{Claim: r.token, By: supervise.SuspendedByController})
		r.wantResumed()
	}
	type heldAct struct {
		name string
		take func(r *heldActRig)
	}
	acts := []heldAct{
		{name: "the controller's stop", take: stops},
		{name: "the controller's suspension and resume", take: suspendsAndResumes},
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
	}
	for i, act := range heldOperatorActs("held", false) {
		acts = append(acts, heldAct{name: "the operator's " + strings.Join(operatorRouteCommands(t, act, "held"), ", then "), take: func(r *heldActRig) {
			for _, command := range operatorRouteCommands(r.t, heldOperatorActs(r.token, false)[i], r.token) {
				r.runsTheOperatorsCommand(command)
			}
		}})
	}
	for _, state := range []struct {
		name   string
		inTurn bool
	}{{name: "held outside a turn"}, {name: "held in a turn", inTurn: true}} {
		for _, act := range acts {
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

func operatorRouteCommands(t *testing.T, act string, held claim.Token) []string {
	t.Helper()
	var commands []string
	for _, named := range operatorCommands(act) {
		command, claimed, ok := strings.Cut(strings.TrimPrefix(named, "legion claims "), " --claim ")
		if !ok || claim.Token(claimed) != held {
			t.Fatalf("the operator's act %q names `%s`, want a command on the held claim %s", act, named, held)
		}
		commands = append(commands, command)
	}
	if len(commands) == 0 {
		t.Fatalf("the operator's act %q names no `legion claims` command", act)
	}
	return commands
}

func (r *heldActRig) runsTheOperatorsCommand(command string) {
	switch command {
	case "suspend":
		status, answer, body := r.operatorRoute(command)
		if r.inTurn {
			if status != http.StatusAccepted || answer.State != string(supervise.StateWorking) || !answer.SuspensionHeld {
				r.t.Fatalf("`legion claims suspend` in a turn answered %d %s, want 202 with the role in its turn and its suspension waiting for the turn's end", status, body)
			}
			r.endsTheTurn()
		} else if status != http.StatusOK {
			r.t.Fatalf("`legion claims suspend` of the idle held role answered %d %s, want 200", status, body)
		}
		r.suspendedByTheAct(supervise.SuspendedByOperator)
		r.wantHoldEnded(0)
	case "resume":
		r.scriptsTheResume()
		status, answer, body := r.operatorRoute(command)
		if (status != http.StatusOK && status != http.StatusAccepted) || answer.Generation != 2 {
			r.t.Fatalf("`legion claims resume` answered %d %s, want 200 or 202 with the role's launch 2", status, body)
		}
		r.awaitClaim(claim.RoleImplementer, "the resume's launch", func(c supervise.Claim) bool {
			return c.Generation == 2 && c.Locator != nil
		})
		r.wantResumed()
	case "stop":
		status, answer, body := r.operatorRoute(command)
		if status != http.StatusOK || answer.State != string(supervise.StateRetired) || answer.Locator != nil {
			r.t.Fatalf("`legion claims stop` answered %d %s, want 200 with the role retired and no process", status, body)
		}
		r.wantHoldEnded(0)
	default:
		r.t.Fatalf("the telling names `legion claims %s`, which this row does not run", command)
	}
}

func (r *heldActRig) operatorRoute(command string) (int, api.OperatorClaim, string) {
	r.t.Helper()
	request := httptest.NewRequestWithContext(r.ctx, http.MethodPost, "/legion/v1/operator/claims/"+url.PathEscape(string(r.token))+"/"+command, nil)
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	recorder := httptest.NewRecorder()
	r.operatorAPI.ServeHTTP(recorder, request)
	var answer api.OperatorClaim
	if recorder.Code == http.StatusOK || recorder.Code == http.StatusAccepted {
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			r.t.Fatalf("decode the answer of `legion claims %s`: %v; body %s", command, err, recorder.Body)
		}
	}
	return recorder.Code, answer, recorder.Body.String()
}

func (r *heldActRig) scriptsTheResume() {
	r.t.Helper()
	conn := fake.NewConn()
	r.conns.Register(r.token, conn)
	r.workers[claim.RoleImplementer] = conn
	r.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(r.token, podUpdateIssue, podUpdatePod)})
}

func (r *heldActRig) wantResumed() {
	r.t.Helper()
	if c := r.comesBackIn("ses_implementer"); c.State != supervise.StateReady || c.Generation != 2 || c.PluginContract != api.DaemonAPIVersion() {
		r.t.Fatalf("the resumed role is %s at launch %d on contract %d, want it ready at launch 2 on this daemon's", c.State, c.Generation, c.PluginContract)
	}
	r.wantHoldEnded(1)
}
