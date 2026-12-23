package api

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func compactHarness(t *testing.T, backend func(claim.Role) runtime.Backend) *harness {
	t.Helper()
	return compactHarnessLogging(t, backend, nil)
}

func compactHarnessLogging(t *testing.T, backend func(claim.Role) runtime.Backend, log *slog.Logger) *harness {
	t.Helper()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		Handlers: []intake.Handler{&phaseRestarter{}}, Backend: backend, Log: log,
	}).Handler
	return h
}

type compactDoor struct {
	name string
	by   supervise.SuspendSource
	ask  func(t *testing.T, h *harness, issue string, role claim.Role) *httptest.ResponseRecorder
}

func compactDoors() []compactDoor {
	return []compactDoor{
		{"the operator's claims compact", supervise.SuspendedByOperator, func(t *testing.T, h *harness, issue string, role claim.Role) *httptest.ResponseRecorder {
			t.Helper()
			return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(freshSessionToken(t, issue, role))+"/compact", nil)
		}},
		{"the controller's compact", supervise.SuspendedByController, func(t *testing.T, h *harness, issue string, role claim.Role) *httptest.ResponseRecorder {
			t.Helper()
			grant := controllerGrant(t, h)
			return h.request(http.MethodPost, "/legion/v1/claims/compact",
				ClaimRequest{GrantID: grant.GrantID, Issue: issue, Role: string(role)}, nil)
		}},
	}
}

func (d compactDoor) wantHeldRefusal(t *testing.T, recorder *httptest.ResponseRecorder, token claim.Token,
	heldBy supervise.SuspendSource, code string) {
	t.Helper()
	message := heldSuspensionRefusal(token, freshSessionName, "a compaction", wantCompactionLive)
	if d.by == supervise.SuspendedByController && heldBy == supervise.SuspendedByOperator {
		message = operatorHeldCompactionRefusal(token)
	}
	refusedSaying(t, recorder, http.StatusConflict, code, message)
}

func connected(h *harness, token claim.Token) *fake.Conn {
	conn := fake.NewConn()
	h.conns.Register(token, conn)
	return conn
}

func settled(h *harness, token claim.Token) {
	m, _ := h.supervisor.Machine(token)
	testwait.Returns(h.t, "the machine's decisions in flight to end", m.Wait)
}

func decodeCompaction(t *testing.T, recorder *httptest.ResponseRecorder) CompactResponse {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("the compaction = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var answer CompactResponse
	decodeInto(t, recorder, &answer)
	return answer
}

// A claim idle on the provider-error ladder keeps its session, has it compacted, and is published
// the task it owes again — once, and only after the compaction, rather than at the end of a ladder
func TestACompactionKeepsTheSessionAndSendsTheOwedTaskAgain(t *testing.T) {
	t.Parallel()
	for _, door := range compactDoors() {
		t.Run(door.name, func(t *testing.T) {
			h := compactHarness(t, nil)
			token := idleOnTheLadder(t, h)
			conn := connected(h, token)
			before := h.stored(token)
			sent := len(h.tasks.all())

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

			if answer := decodeCompaction(t, recorder); !answer.Compacted || answer.Reason != "" {
				t.Fatalf("the compaction answered %+v, want it compacted with no reason", answer)
			}
			settled(h, token)
			after := h.stored(token)
			if after.Session != before.Session || after.SessionFile != before.SessionFile {
				t.Errorf("the compaction left session %q (%q), want the session it had, %q (%q)",
					after.Session, after.SessionFile, before.Session, before.SessionFile)
			}
			if after.ProviderErrorRun != 0 {
				t.Errorf("the claim's run of provider errors is %d, want 0: the compacted session has had no turn refused", after.ProviderErrorRun)
			}
			if after.State != supervise.StateIdle {
				t.Errorf("the compacted claim is %s, want idle again", after.State)
			}
			if got := len(conn.Compactions()); got != 1 {
				t.Fatalf("Oh My Pi was asked for %d compactions, want one", got)
			}
			if published := h.tasks.since(sent); len(published) != 1 || published[0].DeliveryID != before.Pending.ID {
				t.Fatalf("the daemon published %#v, want the one task the claim owed (%s)", published, before.Pending.ID)
			}
		})
	}
}

func TestACompactionAsksOhMyPiForATextSummary(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token := readyImplementer(t, h)
	conn := connected(h, token)

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	if answer := decodeCompaction(t, recorder); !answer.Compacted {
		t.Fatalf("the compaction answered %+v, want it compacted", answer)
	}
	asked := conn.Compactions()
	if len(asked) != 1 {
		t.Fatalf("Oh My Pi was asked for %d compactions, want one", len(asked))
	}
	if !strings.Contains(asked[0].CustomInstructions, "Write the summary as text.") {
		t.Errorf("the compaction's instructions are %q, want them to ask for a text summary", asked[0].CustomInstructions)
	}
	if asked[0].Bound != runtime.CompactTimeout {
		t.Errorf("the compaction was bounded at %s, want the operation's own %s", asked[0].Bound, runtime.CompactTimeout)
	}
}

// A claim that owes no task is published none: a root architect between turns has its session
func TestACompactionSendsNoTaskToAClaimThatOwesNone(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); recorder.Code != http.StatusCreated {
		t.Fatalf("spawn the root = %d, want 201; body %s", recorder.Code, recorder.Body)
	}
	token := freshSessionToken(t, "LEGION-208", claim.RoleArchitect)
	conn := connected(h, token)
	h.ready(token, "ses_architect", 1)

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	if answer := decodeCompaction(t, recorder); !answer.Compacted {
		t.Fatalf("the compaction answered %+v, want it compacted", answer)
	}
	settled(h, token)
	if got := len(conn.Compactions()); got != 1 {
		t.Fatalf("Oh My Pi was asked for %d compactions, want one", got)
	}
	if published := h.tasks.all(); len(published) != 0 {
		t.Fatalf("the daemon published %#v to the root architect, want nothing: it owed no task", published)
	}
}

func TestACompactionThatIsRefusedOrSkippedTellsTheCallerAndStillSendsTheOwedTask(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"Cannot hand off while a response is in progress", "Nothing to hand off (already compacted)"} {
		for _, door := range compactDoors() {
			t.Run(reason+": "+door.name, func(t *testing.T) {
				h := compactHarness(t, nil)
				token := idleOnTheLadder(t, h)
				conn := connected(h, token)
				conn.RefuseCompact(reason)
				owed := h.stored(token).Pending.ID
				sent := len(h.tasks.all())

				recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

				answer := decodeCompaction(t, recorder)
				if answer.Compacted || answer.Reason != reason {
					t.Fatalf("the compaction answered %+v, want it not compacted because %q", answer, reason)
				}
				settled(h, token)
				after := h.stored(token)
				if after.ProviderErrorRun != 1 {
					t.Errorf("the claim's run of provider errors is %d, want the 1 it carried: nothing was compacted", after.ProviderErrorRun)
				}
				if published := h.tasks.since(sent); len(published) != 1 || published[0].DeliveryID != owed {
					t.Fatalf("the daemon published %#v, want the one task the claim owed (%s)", published, owed)
				}
			})
		}
	}
}

func TestADelayedCompactionAnswersItsRealResultAndAFreshSessionDuringItIsRefused(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token := readyImplementer(t, h)
	conn := connected(h, token)
	release := conn.HoldCompact()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)
	}()
	waitForCompacting(t, h, token)
	reads := processReads(h)

	refused := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", RetryRequest{FreshSession: true})

	refusedSaying(t, refused, http.StatusConflict, claimInATurn,
		inATurnRefusal(token, "a fresh session would cut that turn off", wantFreshSessionReaches))
	if got := processReads(h) - reads; got != 0 {
		t.Errorf("the request read the claim's process %d times, want none: the compaction in flight owns that process", got)
	}
	if after := h.stored(token); after.Session != "ses_implementer" {
		t.Errorf("the refused claim records session %q, want the session it had", after.Session)
	}
	release()
	if answer := decodeCompaction(t, testwait.Receive(t, "the delayed compaction's answer", answered)); !answer.Compacted {
		t.Fatalf("the delayed compaction answered %+v, want the real result, compacted", answer)
	}
}

func waitForCompacting(t *testing.T, h *harness, token claim.Token) {
	t.Helper()
	m, _ := h.supervisor.Machine(token)
	registered, _ := h.conns.Conn(token)
	conn, ok := registered.(*fake.Conn)
	if !ok {
		t.Fatalf("%s has no fake connection to hold a compaction at", token)
	}
	testwait.Eventually(t, string(token)+" to report itself being compacted with the compaction held at its connection", func() bool {
		c := m.View().Claim
		return c.Compacting && c.State == supervise.StateWorking && conn.CompactsHeld() > 0
	})
}

func waitForCompactionAsked(t *testing.T, conn *fake.Conn, token claim.Token) {
	t.Helper()
	if got := testwait.Until(t, string(token)+"'s connection to receive the compaction", func() (int, bool) {
		n := len(conn.Compactions())
		return n, n > 0
	}); got != 1 {
		t.Fatalf("%s's connection received %d compactions, want one", token, got)
	}
}

func TestASecondCompactionOfAClaimBeingCompactedIsRefused(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token := readyImplementer(t, h)
	conn := connected(h, token)
	release := conn.HoldCompact()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)
	}()
	waitForCompacting(t, h, token)

	second := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	refusedSaying(t, second, http.StatusConflict, claimInATurn,
		string(token)+" is being compacted already. "+wantCompactionReaches+". "+wantAskAgainLater)
	release()
	testwait.Receive(t, "the held compaction's answer", answered)
}

func TestACompactionRefusedForAClaimInATurnNamesTheCompaction(t *testing.T) {
	t.Parallel()
	for _, door := range compactDoors() {
		t.Run(door.name, func(t *testing.T) {
			h := compactHarness(t, nil)
			token := readyImplementer(t, h)
			connected(h, token)
			m, _ := h.supervisor.Machine(token)
			if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
				t.Fatalf("start the turn: %v", err)
			}

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

			refusedSaying(t, recorder, http.StatusConflict, claimInATurn,
				inATurnRefusal(token, "Oh My Pi refuses a compaction's handoff in that turn", wantCompactionReaches))
		})
	}
}

func TestACompactionOfAReadyClaimUnderAHeldSuspensionIsNotTaken(t *testing.T) {
	t.Parallel()
	for _, door := range compactDoors() {
		t.Run(door.name, func(t *testing.T) {
			h := compactHarness(t, nil)
			token := suspensionHeldOverAReadyAgent(t, h)
			conn := connected(h, token)

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

			door.wantHeldRefusal(t, recorder, token, supervise.SuspendedByOperator, claimUnsettled)
			if asked := conn.Compactions(); len(asked) != 0 {
				t.Fatalf("Oh My Pi was asked %+v, want nothing: the claim was never taken", asked)
			}
			m, _ := h.supervisor.Machine(token)
			if view := m.View(); view.State != supervise.StateReady || !view.SuspensionHeld {
				t.Errorf("the refused claim is %s holding %v, want the ready claim with its hold, as the request found it",
					view.State, view.SuspensionHeld)
			}
			if after := h.stored(token); after.Session != "ses_implementer" {
				t.Errorf("the refused claim records session %q, want the session it had", after.Session)
			}
		})
	}
}

func suspendedCompactionRefusal(token claim.Token) string {
	return string(token) + "'s session was compacted, and a suspension held over the claim ended that " +
		"compaction rather than the claim coming back: it was not given back, and the task it owes " +
		"was not sent. " + wantAskAgainLater
}

func TestACompactionASuspensionHeldOverItEndedSaysTheClaimWasNotGivenBack(t *testing.T) {
	t.Parallel()
	for _, door := range compactDoors() {
		t.Run(door.name, func(t *testing.T) {
			h := compactHarness(t, nil)
			token := idleOnTheLadder(t, h)
			conn := connected(h, token)
			owed := h.stored(token).Pending.ID
			sent := len(h.tasks.all())
			release := conn.HoldCompact()
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- door.ask(t, h, "LEGION-209", claim.RoleImplementer) }()
			waitForCompacting(t, h, token)

			if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil); recorder.Code != http.StatusAccepted {
				t.Fatalf("the suspend of the claim being compacted = %d, want the 202 of one held for the compaction's end; body %s",
					recorder.Code, recorder.Body)
			}
			release()

			refusedSaying(t, testwait.Receive(t, "the compaction's answer", answered), http.StatusConflict, compactionFailed, suspendedCompactionRefusal(token))
			settled(h, token)
			after := h.stored(token)
			if after.State != supervise.StateSuspended || after.SuspendedBy != supervise.SuspendedByOperator {
				t.Errorf("the claim is %s suspended by %q, want it suspended by the operator whose hold ended the compaction",
					after.State, after.SuspendedBy)
			}
			if after.Pending == nil || after.Pending.ID != owed {
				t.Errorf("the claim holds %+v, want the task %s it still owes", after.Pending, owed)
			}
			if published := h.tasks.since(sent); len(published) != 0 {
				t.Errorf("the daemon published %#v, want nothing: the claim was not given back", published)
			}
		})
	}
}

func TestACompactionThatEndedIntoATurnUnderAHeldSuspensionSaysTheClaimWasNotGivenBack(t *testing.T) {
	t.Parallel()
	for _, door := range compactDoors() {
		t.Run(door.name, func(t *testing.T) {
			h := compactHarness(t, nil)
			token := idleOnTheLadder(t, h)
			conn := connected(h, token)
			owed := h.stored(token).Pending.ID
			sent := len(h.tasks.all())
			release := conn.HoldCompact()
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- door.ask(t, h, "LEGION-209", claim.RoleImplementer) }()
			waitForCompacting(t, h, token)

			m, _ := h.supervisor.Machine(token)
			if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
				t.Fatalf("the turn Oh My Pi started under the compaction: %v", err)
			}
			if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil); recorder.Code != http.StatusAccepted {
				t.Fatalf("the suspend of the claim being compacted = %d, want the 202 of one held for the turn's end; body %s",
					recorder.Code, recorder.Body)
			}
			release()

			refusedSaying(t, testwait.Receive(t, "the compaction's answer", answered), http.StatusConflict, compactionFailed, suspendedCompactionRefusal(token))
			settled(h, token)
			after := h.stored(token)
			if after.State != supervise.StateWorking {
				t.Errorf("the claim is %s, want it working for the turn Oh My Pi started under the compaction", after.State)
			}
			if view := m.View(); !view.SuspensionHeld || view.Compacting {
				t.Errorf("the claim reports a suspension held %v and Compacting %v, want the hold still waiting with the compaction over",
					view.SuspensionHeld, view.Compacting)
			}
			if after.Pending == nil || after.Pending.ID != owed {
				t.Errorf("the claim holds %+v, want the task %s it still owes, unsent", after.Pending, owed)
			}
			if published := h.tasks.since(sent); len(published) != 0 {
				t.Errorf("the daemon published %#v, want nothing: the claim was not given back", published)
			}
		})
	}
}

func TestAStartDropsTheDaemonsHoldAndTheIdleClaimItLeavesIsCompacted(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token := suspensionHeldOverATurnByTheDaemon(t, h)
	conn := connected(h, token)
	m, _ := h.supervisor.Machine(token)

	refused := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	refusedSaying(t, refused, http.StatusConflict, claimInATurn,
		heldSuspensionRefusal(token, freshSessionName, "a compaction", wantCompactionLive))
	if err := m.StartedBy(h.ctx, 42, nil, nil); err != nil {
		t.Fatalf("the start run against the held claim: %v", err)
	}
	if err := m.Handle(h.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("end %s's turn: %v", token, err)
	}
	if view := m.View(); view.State != supervise.StateIdle || view.SuspensionHeld {
		t.Fatalf("the turn's end left the claim %s holding %v, want it idle with the daemon's hold dropped",
			view.State, view.SuspensionHeld)
	}

	second := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	if answer := decodeCompaction(t, second); !answer.Compacted {
		t.Fatalf("the compaction of the claim the turn left idle answered %+v, want it compacted", answer)
	}
	settled(h, token)
	if got := len(conn.Compactions()); got != 1 {
		t.Fatalf("Oh My Pi was asked for %d compactions, want the one the idle claim took", got)
	}
}

func TestACompactionIsRefusedForASuspendedAStoppedAndAFailedClaimNamingFreshSession(t *testing.T) {
	t.Parallel()
	for _, tc := range freshSessionCases() {
		if tc.name == "a phase worker idle on the provider-error ladder" || tc.name == "an idle root architect" {
			continue
		}
		for _, door := range compactDoors() {
			t.Run(tc.name+": "+door.name, func(t *testing.T) {
				h := compactHarness(t, nil)
				token := tc.start(t, h)
				connected(h, token)
				state := h.stored(token).State

				recorder := door.ask(t, h, tc.issue, tc.role)

				refusedSaying(t, recorder, http.StatusConflict, claimNotRunning,
					string(token)+" is "+string(state)+", so it runs no Oh My Pi session to compact; "+
						freshSessionName+" starts it again instead")
			})
		}
	}
}

func TestACompactionOfAStoppedControllerNamesItsKeeperRatherThanFreshSession(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token, _ := h.launchController()
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop the controller = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if state := h.stored(token).State; state != supervise.StateRetired {
		t.Fatalf("the stopped controller is %s, want it retired: the state the keeper's own retry starts again", state)
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	refusedSaying(t, recorder, http.StatusConflict, claimNotRunning,
		string(token)+" is retired, so it runs no Oh My Pi session to compact; "+
			controllerKeeperName+" starts it again instead")
	if strings.Contains(recorder.Body.String(), "fresh_session") {
		t.Errorf("the refusal is %s, want it to name no fresh session: that door refuses the controller", recorder.Body)
	}
}

func TestACompactionIsRefusedForAClaimWhoseLaunchIsInFlight(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	if got := h.stored(token).State; got != supervise.StateLaunching {
		t.Fatalf("the launched worker is %s, want launching", got)
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	refused(t, recorder, http.StatusConflict, claimUnsettled)
}

func TestACompactionIsRefusedForAClaudeCodeClaim(t *testing.T) {
	t.Parallel()
	for _, door := range compactDoors() {
		t.Run(door.name, func(t *testing.T) {
			h := compactHarness(t, func(role claim.Role) runtime.Backend {
				if role == claim.RoleImplementer {
					return runtime.BackendClaude
				}
				return runtime.BackendOmp
			})
			token := readyImplementer(t, h)
			conn := connected(h, token)

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

			refusedSaying(t, recorder, http.StatusConflict, claimNotOnOmp,
				string(token)+" runs on Claude Code, which has no Oh My Pi session to compact; "+
					freshSessionName+" is what starts it again")
			if got := len(conn.Compactions()); got != 0 {
				t.Fatalf("the refused claim was asked for %d compactions, want none", got)
			}
		})
	}
}

func TestTheControllersCompactRefusesTheRoleController(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	grant := controllerGrant(t, h)

	recorder := h.request(http.MethodPost, "/legion/v1/claims/compact",
		ClaimRequest{GrantID: grant.GrantID, Issue: "LEGION-209", Role: "controller"}, nil)

	refusedSaying(t, recorder, http.StatusBadRequest, "INVALID_ROLE",
		"role must be one of architect, planner, implementer, tester, reviewer, merger, or a role of the issue's plan; "+
			"the project's controller is none of them, and the controller does not compact its own session")
}

func TestTheControllersCompactNeedsAControllerGrantAndAClaim(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	registered := h.registered(h.bootToken(token), "ses_implementer")
	var worker GrantResponse
	minted := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
		SessionID: "ses_implementer", Secret: registered.Secret, Tree: "LEGION-208", Issue: "LEGION-209",
	}, nil)
	if minted.Code != http.StatusOK {
		t.Fatalf("mint the worker's grant = %d; body %s", minted.Code, minted.Body)
	}
	decodeInto(t, minted, &worker)

	refused(t, h.request(http.MethodPost, "/legion/v1/claims/compact",
		ClaimRequest{GrantID: worker.GrantID, Issue: "LEGION-209", Role: string(claim.RoleImplementer)}, nil),
		http.StatusForbidden, "CONTROLLER_REQUIRED")

	refused(t, h.request(http.MethodPost, "/legion/v1/claims/compact",
		ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-777", Role: string(claim.RoleTester)}, nil),
		http.StatusNotFound, "NO_CLAIM")
}

func TestACompactionWhoseAnswerNeverCameGivesTheClaimBack(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token := idleOnTheLadder(t, h)
	conn := connected(h, token)
	conn.FailCompact(errors.New("worker-stream: compact: no answer came"))
	owed := h.stored(token).Pending.ID
	sent := len(h.tasks.all())

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	answer := decodeCompaction(t, recorder)
	if answer.Compacted || !strings.Contains(answer.Reason, "no answer came") {
		t.Fatalf("the compaction answered %+v, want it not compacted, naming why", answer)
	}
	settled(h, token)
	if after := h.stored(token); after.State != supervise.StateIdle {
		t.Errorf("the claim is %s, want idle again", after.State)
	}
	if published := h.tasks.since(sent); len(published) != 1 || published[0].DeliveryID != owed {
		t.Fatalf("the daemon published %#v, want the one task the claim owed (%s)", published, owed)
	}
}

func TestACompactionRefusedForAClaimThatIsNotReadyNamesWhatIsWrong(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	h.registered(h.bootToken(token), "ses_implementer")
	connected(h, token)
	if got := h.stored(token).State; got != supervise.StateRegistered {
		t.Fatalf("the launched worker is %s, want registered", got)
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	refusedSaying(t, recorder, http.StatusConflict, claimUnsettled,
		unsettledRefusal(token, supervise.StateRegistered, wantCompactionReaches))
}

func TestACompactionOfAClaimWhoseShimIsNotConnectedSaysNothingWasAsked(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token := readyImplementer(t, h)

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)
	if message := refused(t, recorder, http.StatusConflict, compactionFailed); !strings.Contains(message, "shim is not connected") {
		t.Fatalf("the refusal says %q, want it to name the shim that is not connected", message)
	}
	if after := h.stored(token); after.State != supervise.StateReady {
		t.Errorf("the refused claim is %s, want the ready it was", after.State)
	}
}

func TestACompactionWhoseEndTheStoreWouldNotWriteAnswersTheStoreFailure(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token := idleOnTheLadder(t, h)
	conn := connected(h, token)
	sent := len(h.tasks.all())
	release := conn.HoldCompact()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)
	}()
	waitForCompacting(t, h, token)
	waitForCompactionAsked(t, conn, token)

	h.store.Pool().Close()
	release()

	refused(t, testwait.Receive(t, "the compaction's answer", answered), http.StatusInternalServerError, compactionFailed)
	if got := len(conn.Compactions()); got != 1 {
		t.Fatalf("Oh My Pi was asked for %d compactions, want the one that ran", got)
	}
	if published := h.tasks.since(sent); len(published) != 0 {
		t.Fatalf("the daemon published %#v, want nothing: the claim was never given back", published)
	}
}

// A claim that loses its process while its session is being compacted is published nothing by the
func TestACompactionOfAClaimThatLosesItsProcessSaysItWasNotGivenBack(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token := idleOnTheLadder(t, h)
	conn := connected(h, token)
	owed := h.stored(token).Pending.ID
	sent := len(h.tasks.all())
	release := conn.HoldCompact()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)
	}()
	waitForCompacting(t, h, token)

	h.relaunch(token)
	release()

	refusedSaying(t, testwait.Receive(t, "the compaction's answer", answered), http.StatusConflict, compactionFailed,
		string(token)+" lost its process while its session was being compacted: it was not given back, and the task it owes was not sent. "+wantAskAgainLater)
	settled(h, token)
	if published := h.tasks.since(sent); len(published) != 0 {
		t.Fatalf("the daemon published %#v, want nothing: the compaction's end reached a claim its relaunch had moved past", published)
	}

	h.ready(token, "ses_implementer", 2)

	settled(h, token)
	if published := h.tasks.since(sent); len(published) != 1 || published[0].DeliveryID != owed {
		t.Fatalf("the daemon published %#v to the relaunched claim, want the one task it owed (%s)", published, owed)
	}
}

func TestACompactionsReasonIsBoundedBeforeItReachesTheCaller(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token := idleOnTheLadder(t, h)
	conn := connected(h, token)
	conn.RefuseCompact("Nothing to hand off. " + strings.Repeat("and here is why at length. ", 200))

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	answer := decodeCompaction(t, recorder)
	if len(answer.Reason) > reasonBound+len("…") {
		t.Fatalf("the answer carried %d bytes of reason, want at most %d", len(answer.Reason), reasonBound+len("…"))
	}
	if !strings.HasPrefix(answer.Reason, "Nothing to hand off.") {
		t.Fatalf("the answer's reason is %q, want it to start with what Oh My Pi said", answer.Reason)
	}
	if !strings.HasSuffix(answer.Reason, "…") {
		t.Fatalf("the answer's reason is %q, want the cut marked so a reader sees the sentence did not end", answer.Reason)
	}
}

func TestACompactionOfAControllerFailedForCyberPolicyNamesItsKeeper(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token := claim.ControllerToken(testProject)
	if _, _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
		Token: token, Project: testProject, Role: claim.RoleController, Generation: 1, State: supervise.StateFailed,
		Session: "ses_controller", SessionFile: "/tmp/controller.jsonl", FailureCause: supervise.CauseCyberPolicy,
		Failure: "a provider error that cannot clear ended this claim's turn: OpenAI's cyber_policy refusal of this session's content",
	}, ""); err != nil {
		t.Fatalf("create the failed controller: %v", err)
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	refusedSaying(t, recorder, http.StatusConflict, claimNotRunning,
		string(token)+" is failed, so it runs no Oh My Pi session to compact; "+
			controllerKeeperName+" starts it again instead")
	if strings.Contains(recorder.Body.String(), "legion claims retry") {
		t.Errorf("the refusal is %s, want it to name no operator's retry: the keeper retries this controller", recorder.Body)
	}
}
