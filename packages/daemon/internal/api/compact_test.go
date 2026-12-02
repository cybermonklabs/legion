package api

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// compactHarness is the one daemon both doors are driven against, as freshSessionHarness is: the
// operator's bearer and a controller grant on the same server. backend is the deployment's
// `worker_backends` as the routes see it (Options.Backend); nil runs every role on Oh My Pi.
func compactHarness(t *testing.T, backend func(claim.Role) runtime.Backend) *harness {
	t.Helper()
	return compactHarnessLogging(t, backend, nil)
}

// compactHarnessLogging is compactHarness with the routes logging to log, for a row that reads
// what a route wrote there; nil is the default logger compactHarness's routes use.
func compactHarnessLogging(t *testing.T, backend func(claim.Role) runtime.Backend, log *slog.Logger) *harness {
	t.Helper()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		Handlers: []intake.Handler{&phaseRestarter{}}, RoleFor: phase.RoleFor, Backend: backend, Log: log,
	}).Handler
	return h
}

// compactDoor is one of the two ways a compaction is asked for: `legion claims compact`, which
// names the claim by its token and carries the operator's bearer, and the controller's compact,
// which names it by its issue and role and carries a controller grant. One effect stands behind
// both (api's compact), so every case runs through both. by is who asks through the door, which
// decides the suspensions that outrank it (wantHeldRefusal).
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

// wantHeldRefusal holds the answer this door gave the compaction of token, an agent a suspension
// by heldBy is held over, to the held suspension's refusal in code: the sentence every held agent
// takes (heldSuspensionRefusal), except where the suspension outranks the door's caller. The
// operator's outranks the controller, whose compaction the agent door lets past it but whose
// fresh session it refuses, so that answer names the operator's resume rather than the fresh
// session (api's refuseHeldSuspension, holdSentences); nothing outranks the operator.
func (d compactDoor) wantHeldRefusal(t *testing.T, recorder *httptest.ResponseRecorder, token claim.Token,
	heldBy supervise.SuspendSource, code string) {
	t.Helper()
	message := heldSuspensionRefusal(token, freshSessionName, "a compaction", wantCompactionLive)
	if d.by == supervise.SuspendedByController && heldBy == supervise.SuspendedByOperator {
		message = operatorHeldCompactionRefusal(token)
	}
	refusedSaying(t, recorder, http.StatusConflict, code, message)
}

// connected gives the claim a connection to Oh My Pi, which a compaction and a send both need;
// the harness registers none of its own (operator_test.go's forget-session case).
func connected(h *harness, token claim.Token) *fake.Conn {
	conn := fake.NewConn()
	h.conns.Register(token, conn)
	return conn
}

// settled waits for the send the compaction's end started, so what the connection was asked is
// all of what it was asked.
func settled(h *harness, token claim.Token) {
	m, _ := h.supervisor.Machine(token)
	m.Wait()
}

// decodeCompaction reads a 200 answer as the compaction it reports.
func decodeCompaction(t *testing.T, recorder *httptest.ResponseRecorder) CompactResponse {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("the compaction = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var answer CompactResponse
	decodeInto(t, recorder, &answer)
	return answer
}

// A claim idle on the provider-error ladder keeps its session, has it compacted, and is sent the
// task it owes again — once, and only after the compaction, rather than at the end of a ladder
// step counted against the transcript the compaction just shortened. The run of provider-error
// turns it carried goes back to zero, so the provider-errors notice can go a second time
// (internal/daemon's providerErrorRunReached says to whom).
func TestACompactionKeepsTheSessionAndSendsTheOwedTaskAgain(t *testing.T) {
	for _, door := range compactDoors() {
		t.Run(door.name, func(t *testing.T) {
			h := compactHarness(t, nil)
			token := idleOnTheLadder(t, h)
			conn := connected(h, token)
			before := h.stored(token)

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
			prompts := conn.Prompts()
			if len(prompts) != 1 || prompts[0].DeliveryID != before.Pending.ID {
				t.Fatalf("the connection was sent %#v, want the one task the claim owed (%s)", prompts, before.Pending.ID)
			}
		})
	}
}

// The compaction carries the instructions Oh My Pi writes its handoff document to
// (shimwire.Handoff). They keep word for word the reviewer's entry, since a reviewer whose
// summary dropped it writes no entry. Only the last sentence of a task is the
// daemon's (reviewround.Sentences): a task's own text can quote `Review entry: 2.` above it, and a
// task can end with `Review entry: none.`, which does not change the entry of the round. So the
// instructions name the entry in exactly one sentence, and that sentence and the one before it are
// the rule: take the last sentence of each task, then keep the newest of those that names a
// number. After a true entry 3, then a task that quotes `Review entry: 2.` and ends `Review entry:
// none.`, that rule keeps `Review entry: 3.`. The bound it is asked within is the operation's own
// ten minutes, not the RPC timeout.
func TestACompactionAsksOhMyPiForATextSummary(t *testing.T) {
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
	// The sentences of the instructions, in order, and the ones among them that name the entry.
	sentences := strings.SplitAfter(asked[0].CustomInstructions, ". ")
	var naming []int
	for i := range sentences {
		sentences[i] = strings.TrimSpace(sentences[i])
		if strings.Contains(sentences[i], reviewround.EntryLabel) {
			naming = append(naming, i)
		}
	}
	rule := []string{
		"Find the last sentence of each task you were given.",
		"Of these sentences, keep word for word the newest that starts \"" + reviewround.EntryLabel + ":\" and names a number.",
	}
	if len(naming) != 1 || naming[0] == 0 || !slices.Equal(sentences[naming[0]-1:naming[0]+1], rule) {
		t.Errorf("the compaction's instructions are %q, want them to name %q in exactly one sentence, which with the one before it is %q: "+
			"after a true entry 3, then a task that quotes \"%s: 2.\" and ends \"%s: none.\", the sentence kept is \"%s: 3.\"",
			asked[0].CustomInstructions, reviewround.EntryLabel, rule, reviewround.EntryLabel, reviewround.EntryLabel, reviewround.EntryLabel)
	}
	if asked[0].Bound != runtime.CompactTimeout {
		t.Errorf("the compaction was bounded at %s, want the operation's own %s", asked[0].Bound, runtime.CompactTimeout)
	}
}

// A claim that owes no task is sent none: a root architect between turns has its session
// compacted and nothing else.
func TestACompactionSendsNoTaskToAClaimThatOwesNone(t *testing.T) {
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
	if prompts := conn.Prompts(); len(prompts) != 0 {
		t.Fatalf("the root architect was sent %#v, want nothing: it owed no task", prompts)
	}
}

// A handoff Oh My Pi refuses — one asked for in a turn, a session with nothing to hand off — is
// reported to the caller in Oh My Pi's own words, the owed task goes again all the same, and the
// claim's run of provider-error turns stands: the session is as it was.
func TestACompactionThatIsRefusedOrSkippedTellsTheCallerAndStillSendsTheOwedTask(t *testing.T) {
	for _, reason := range []string{"Cannot hand off while a response is in progress", "Nothing to hand off (already compacted)"} {
		for _, door := range compactDoors() {
			t.Run(reason+": "+door.name, func(t *testing.T) {
				h := compactHarness(t, nil)
				token := idleOnTheLadder(t, h)
				conn := connected(h, token)
				conn.RefuseCompact(reason)
				owed := h.stored(token).Pending.ID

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
				prompts := conn.Prompts()
				if len(prompts) != 1 || prompts[0].DeliveryID != owed {
					t.Fatalf("the connection was sent %#v, want the one task the claim owed (%s)", prompts, owed)
				}
			})
		}
	}
}

// A compaction that takes its time answers its caller what Oh My Pi really said, however long
// that is, and the claim is busy meanwhile: a fresh session asked for during it is refused, as
// one asked for during a turn is, and the claim keeps its session.
//
// Such a claim's process is not read at all, which the row counts at the runtime (processReads):
// a session being compacted runs an agent, the compaction in flight owns what becomes of it,
// and a read whose answer could only be "the process is running" would buy nothing while
// risking the one thing the refusal exists to prevent — a recovery that stops a live agent
// mid-compaction. The claims a door does read are the ones stored working with nothing in
// flight over them (recovery_refusals_test.go's dead-process windows).
func TestADelayedCompactionAnswersItsRealResultAndAFreshSessionDuringItIsRefused(t *testing.T) {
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
	if answer := decodeCompaction(t, <-answered); !answer.Compacted {
		t.Fatalf("the delayed compaction answered %+v, want the real result, compacted", answer)
	}
}

// waitForCompacting waits until the machine reports the claim being compacted, which is what
// makes it busy for every other request, and the compaction has reached the claim's connection
// held: the machine reports the claim compacting as it takes it, before it asks Oh My Pi, so a
// test that loses the process at that report alone can lose it before the ask and read the
// answer of a compaction that never began.
func waitForCompacting(t *testing.T, h *harness, token claim.Token) {
	t.Helper()
	m, _ := h.supervisor.Machine(token)
	registered, _ := h.conns.Conn(token)
	conn, ok := registered.(*fake.Conn)
	if !ok {
		t.Fatalf("%s has no fake connection to hold a compaction at", token)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c := m.View().Claim; c.Compacting && c.State == supervise.StateWorking && conn.CompactsHeld() > 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%s never reported itself being compacted with the compaction held at its connection", token)
}

// waitForCompactionAsked waits until conn has received one compaction, which the machine asks
// only once the take's store write has run.
func waitForCompactionAsked(t *testing.T, conn *fake.Conn, token claim.Token) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(conn.Compactions()) == 1 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%s's connection never received the compaction", token)
}

// A second compaction of a claim already being compacted is refused, and the refusal says what
// the claim is doing rather than what that compaction in flight will do.
func TestASecondCompactionOfAClaimBeingCompactedIsRefused(t *testing.T) {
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
	<-answered
}

// A claim in a turn is refused through either door, and the refusal names the compaction: Oh My
// Pi refuses a handoff while a turn runs, and that turn may be the one that ends the run of
// provider errors. A controller whose skill has it compact first must not read a refusal telling
// it to ask for a fresh session, which is the operation it is to try second (api's
// refuseInATurn).
func TestACompactionRefusedForAClaimInATurnNamesTheCompaction(t *testing.T) {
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

// A compaction of a ready claim a suspension is held over is taken for nothing: taken, it
// would spend ten minutes of a model on a session the hold is about to stop, and its own end
// would hand the claim to that hold rather than back to its agent — answered 200 all the
// while, which tells an operator the worker is back and its owed task has gone. The machine
// refuses it in the state the hold found, as it refuses every other held claim (supervise's
// compactStart), so the answer is the one sentence both recoveries give such a claim rather
// than a second copy written for this door alone (api's refuseHeldSuspension). The hold is the
// operator's, so the controller's door names the operator's resume in it (wantHeldRefusal).
func TestACompactionOfAReadyClaimUnderAHeldSuspensionIsNotTaken(t *testing.T) {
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

// suspendedCompactionRefusal is the sentence the compaction gives a claim a held suspension's
// end took in place of its agent (api's compact, supervise.ErrCompactSuspended). It says what
// the caller asked for and did not get, and nothing of the owed task beyond its not being
// sent: what each hold does with that task is written once, on supervise.ErrCompactSuspended.
func suspendedCompactionRefusal(token claim.Token) string {
	return string(token) + "'s session was compacted, and a suspension held over the claim ended that " +
		"compaction rather than the claim coming back: it was not given back, and the task it owes " +
		"was not sent. " + wantAskAgainLater
}

// A suspension that arrives while the session is being compacted is held for the compaction's
// end, and that end runs it: the claim is suspended with its process stopped and the task it
// owes unsent, which only the operator's resume starts again. The compaction says so rather
// than answering 200 — the answer that promises the claim is back and whatever task it owed
// has gone again (CompactResponse) — so a controller reads a recovery that did not land and
// an operator is not told a stopped worker is running. What each hold does with the owed task
// is supervise.ErrCompactSuspended's.
func TestACompactionASuspensionHeldOverItEndedSaysTheClaimWasNotGivenBack(t *testing.T) {
	for _, door := range compactDoors() {
		t.Run(door.name, func(t *testing.T) {
			h := compactHarness(t, nil)
			token := idleOnTheLadder(t, h)
			conn := connected(h, token)
			owed := h.stored(token).Pending.ID
			release := conn.HoldCompact()
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- door.ask(t, h, "LEGION-209", claim.RoleImplementer) }()
			waitForCompacting(t, h, token)

			if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil); recorder.Code != http.StatusAccepted {
				t.Fatalf("the suspend of the claim being compacted = %d, want the 202 of one held for the compaction's end; body %s",
					recorder.Code, recorder.Body)
			}
			release()

			refusedSaying(t, <-answered, http.StatusConflict, compactionFailed, suspendedCompactionRefusal(token))
			settled(h, token)
			after := h.stored(token)
			if after.State != supervise.StateSuspended || after.SuspendedBy != supervise.SuspendedByOperator {
				t.Errorf("the claim is %s suspended by %q, want it suspended by the operator whose hold ended the compaction",
					after.State, after.SuspendedBy)
			}
			if after.Pending == nil || after.Pending.ID != owed {
				t.Errorf("the claim holds %+v, want the task %s it still owes", after.Pending, owed)
			}
			if prompts := conn.Prompts(); len(prompts) != 0 {
				t.Errorf("the connection was sent %#v, want nothing: the claim was not given back", prompts)
			}
		})
	}
}

// The same answer is given where the hold has not run at all: a turn Oh My Pi started under
// the compaction leaves the claim working for that turn, and the hold waits for its end rather
// than running at the compaction's (supervise's compactEnded). The claim was given back to
// neither its agent nor its task there either, so the answer is the one above — and the end it
// is waiting for is the one whose landing is not a suspension at all: a start the daemon runs
// against the claim meanwhile drops a hold of the daemon's own, the turn then ends as any
// other turn does, and the task goes (supervise's StartedBy, dropHeld, turnEnded). A sentence
// that named only the suspension's two landings would tell a caller the task was retired for a
// claim that is about to be sent it.
func TestACompactionThatEndedIntoATurnUnderAHeldSuspensionSaysTheClaimWasNotGivenBack(t *testing.T) {
	for _, door := range compactDoors() {
		t.Run(door.name, func(t *testing.T) {
			h := compactHarness(t, nil)
			token := idleOnTheLadder(t, h)
			conn := connected(h, token)
			owed := h.stored(token).Pending.ID
			release := conn.HoldCompact()
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- door.ask(t, h, "LEGION-209", claim.RoleImplementer) }()
			waitForCompacting(t, h, token)

			// Oh My Pi starts a turn of its own under the compaction — a follow-up an Envoy
			// delivery queued — so the claim is left working for that turn when the compaction
			// ends, and the suspension held over it waits for the turn's end.
			m, _ := h.supervisor.Machine(token)
			if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
				t.Fatalf("the turn Oh My Pi started under the compaction: %v", err)
			}
			if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil); recorder.Code != http.StatusAccepted {
				t.Fatalf("the suspend of the claim being compacted = %d, want the 202 of one held for the turn's end; body %s",
					recorder.Code, recorder.Body)
			}
			release()

			refusedSaying(t, <-answered, http.StatusConflict, compactionFailed, suspendedCompactionRefusal(token))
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
			if prompts := conn.Prompts(); len(prompts) != 0 {
				t.Errorf("the connection was sent %#v, want nothing: the claim was not given back", prompts)
			}
		})
	}
}

// The daemon's hold is the one that ends in no suspension at all: a newer workflow start drops
// it, the turn then ends as any other does, and what the caller is left with is an idle claim
// the compaction reaches. A caller told to ask again once the claim is suspended waits for that
// state for as long as the claim runs, in the one window the compaction exists to recover from,
// so the refusal names no end of the hold and names the door for each state instead.
func TestAStartDropsTheDaemonsHoldAndTheIdleClaimItLeavesIsCompacted(t *testing.T) {
	h := compactHarness(t, nil)
	token := suspensionHeldOverATurnByTheDaemon(t, h)
	conn := connected(h, token)
	m, _ := h.supervisor.Machine(token)

	refused := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	refusedSaying(t, refused, http.StatusConflict, claimInATurn,
		heldSuspensionRefusal(token, freshSessionName, "a compaction", wantCompactionLive))
	if err := m.StartedBy(h.ctx, 42, nil); err != nil {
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

// A claim whose agent is not running has no session to compact. The refusal points to resume_agent
// for a claim the controller suspended, and to a fresh session for a stopped or failed claim.
func TestACompactionIsRefusedForASuspendedAStoppedAndAFailedClaimNamingWhatStartsItAgain(t *testing.T) {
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

				wantRecovery := freshSessionName
				if state == supervise.StateSuspended {
					wantRecovery = resumeAgentName
				}
				refusedSaying(t, recorder, http.StatusConflict, claimNotRunning,
					string(token)+" is "+string(state)+", so it runs no Oh My Pi session to compact; "+
						wantRecovery+" starts it again instead")
			})
		}
	}
}

func TestACompactionOfAClaimAnotherSourceSuspendedNamesWhatStartsItAgain(t *testing.T) {
	wantBySource := map[supervise.SuspendSource]string{
		supervise.SuspendedByReleased: "its role's next wake, which brings its pod back,",
		supervise.SuspendedByDaemon:   "the daemon's rule that suspended it",
		supervise.SuspendedByOperator: "the operator's `legion claims resume`",
		supervise.SuspendedByExit:     "a workflow start for the root architect that reported its exit",
		supervise.SuspendedByUnknown:  "the operator's `legion claims resume` (the suspension source was not recorded)",
	}
	sources := supervise.SuspendSources()
	for _, door := range compactDoors() {
		for _, by := range sources {
			// The suspended, stopped and failed claim test covers the controller's own suspension.
			if by == supervise.SuspendedByController {
				continue
			}
			// The controller's door answers an operator suspension with the separate hold sentence.
			if by == supervise.SuspendedByOperator && door.by == supervise.SuspendedByController {
				continue
			}
			t.Run(door.name+": suspended by "+string(by), func(t *testing.T) {
				want, ok := wantBySource[by]
				if !ok {
					t.Fatalf("no expected recovery phrase for suspension by %q", by)
				}
				h := compactHarness(t, nil)
				issue, role := "LEGION-209", claim.RoleImplementer
				var token claim.Token
				switch by {
				case supervise.SuspendedByUnknown:
					// Only an older claim record can lack the suspension source.
					token = suspendedImplementer(t, h, supervise.SuspendedByDaemon)
					c := h.stored(token)
					c.SuspendedBy = by
					if err := h.store.PutClaim(h.ctx, c); err != nil {
						t.Fatalf("seed %s without a recorded suspension source: %v", token, err)
					}
					h.supervisor.restart(t, token)
				case supervise.SuspendedByExit:
					// Only the root architect's exit suspends its claim. A worker's exit retires it.
					issue, role = "LEGION-208", claim.RoleArchitect
					token, _ = h.launch(issue, role)
					h.ready(token, "ses_architect", 1)
					m, _ := h.supervisor.Machine(token)
					c := m.Claim()
					if err := m.Handle(h.ctx, supervise.RequestExit{
						Claim: token, Generation: c.Generation, Session: c.Session, Reason: "the architect exited",
					}); err != nil {
						t.Fatalf("report %s's exit: %v", token, err)
					}
				default:
					token = suspendedImplementer(t, h, by)
				}
				m, _ := h.supervisor.Machine(token)
				if c := m.Claim(); c.State != supervise.StateSuspended || c.SuspendedBy != by {
					t.Fatalf("the fixture left %s %s with suspension source %q, want it suspended by %q", token, c.State, c.SuspendedBy, by)
				}
				connected(h, token)

				recorder := door.ask(t, h, issue, role)

				refusedSaying(t, recorder, http.StatusConflict, claimNotRunning,
					string(token)+" is suspended, so it runs no Oh My Pi session to compact; "+
						want+" starts it again instead")
			})
		}
	}
}

// The project's own controller is the one claim that refusal may not name fresh_session for.
// The compaction reaches the controller in every state, since it stops nothing (api's
// compact), and `legion claims compact --claim <the controller>` is how an operator asks for
// it; the fresh session refuses the controller in every state, since stopping its process and
// starting it again is the daemon's controller keeper's alone (api's freshSession). So the
// refusal names that keeper, and an operator sent to fresh_session would be answered
// NOT_THE_CONTROLLER by the door it was sent to. Only the operator's door asks it: `controller`
// is no role the controller's own compact may name (api's claimCompact).
func TestACompactionOfAStoppedControllerNamesItsKeeperRatherThanFreshSession(t *testing.T) {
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

// A controller held for OpenAI's cyber-policy refusal is the one stopped controller its keeper
// does not start again (supervise.Claim.KeeperRetries), so the refusal names the operator's retry
// of that claim rather than the keeper, which would leave the operator waiting on a retry that
// never comes. The controller retired by the stop above is the control: the same refusal names
// the keeper for it.
func TestACompactionOfAControllerHeldForCyberPolicyNamesTheOperatorsRetry(t *testing.T) {
	h := compactHarness(t, nil)
	token := claim.ControllerToken(testProject)
	if _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
		Token: token, Project: testProject, Role: claim.RoleController, Generation: 1, State: supervise.StateFailed,
		Session: "ses_controller", SessionFile: "/tmp/controller.jsonl", FailureCause: supervise.CauseCyberPolicy,
		Failure: "a provider error that cannot clear ended this claim's turn: OpenAI's cyber_policy refusal of this session's content",
	}, ""); err != nil {
		t.Fatalf("create the held controller: %v", err)
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	refusedSaying(t, recorder, http.StatusConflict, claimNotRunning,
		string(token)+" is failed, so it runs no Oh My Pi session to compact; the operator's `"+
			supervise.RetryCommand(token)+"` starts it again instead")
	if strings.Contains(recorder.Body.String(), "keeper") {
		t.Errorf("the refusal is %s, want it to name no keeper: the keeper retries a held controller no more", recorder.Body)
	}
}

// A claim whose launch has not registered yet has no agent to ask at all.
func TestACompactionIsRefusedForAClaimWhoseLaunchIsInFlight(t *testing.T) {
	h := compactHarness(t, nil)
	token, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	if got := h.stored(token).State; got != supervise.StateLaunching {
		t.Fatalf("the launched worker is %s, want launching", got)
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	refused(t, recorder, http.StatusConflict, claimUnsettled)
}

// A role the deployment runs on Claude Code has no Oh My Pi session to compact, and the daemon
// knows which role runs on which harness from its own configuration (Options.Backend).
func TestACompactionIsRefusedForAClaudeCodeClaim(t *testing.T) {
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

// `controller` is no role the controller's own tool may name, as it is none for a fresh session:
// the roles are the six a claim can be on, and the project's controller is none of them.
func TestTheControllersCompactRefusesTheRoleController(t *testing.T) {
	h := compactHarness(t, nil)
	grant := controllerGrant(t, h)

	recorder := h.request(http.MethodPost, "/legion/v1/claims/compact",
		ClaimRequest{GrantID: grant.GrantID, Issue: "LEGION-209", Role: "controller"}, nil)

	refusedSaying(t, recorder, http.StatusBadRequest, "INVALID_ROLE",
		"role must be one of architect, planner, implementer, tester, reviewer, merger; "+
			"the project's controller is none of them, and the controller does not compact its own session")
}

// The controller's door refuses a grant that is not the controller's, as every controller route
// does, and names a claim the daemon does not supervise with a 404 of its own.
func TestTheControllersCompactNeedsAControllerGrantAndAClaim(t *testing.T) {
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

// A compaction the daemon could not get an answer to — the wait ran out, or the transport failed
// — is reported as a compaction that did not happen, and the owed task goes again: the claim is
// never left working on a compaction nobody will answer for.
func TestACompactionWhoseAnswerNeverCameGivesTheClaimBack(t *testing.T) {
	h := compactHarness(t, nil)
	token := idleOnTheLadder(t, h)
	conn := connected(h, token)
	conn.FailCompact(errors.New("worker-stream: compact: no answer came"))
	owed := h.stored(token).Pending.ID

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	answer := decodeCompaction(t, recorder)
	if answer.Compacted || !strings.Contains(answer.Reason, "no answer came") {
		t.Fatalf("the compaction answered %+v, want it not compacted, naming why", answer)
	}
	settled(h, token)
	if after := h.stored(token); after.State != supervise.StateIdle {
		t.Errorf("the claim is %s, want idle again", after.State)
	}
	if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != owed {
		t.Fatalf("the connection was sent %#v, want the one task the claim owed (%s)", prompts, owed)
	}
}

// A claim the machine takes no compaction in is refused in the words of its own state, not as a
// claim in a turn: a claim whose agent registered and is not ready yet has no session to ask,
// and the machine is what says so.
func TestACompactionRefusedForAClaimThatIsNotReadyNamesWhatIsWrong(t *testing.T) {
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

// A ready claim whose shim is not connected is the one refusal the take writes itself: the
// daemon has nothing to ask through, so Oh My Pi was asked nothing and the claim was sent
// nothing. The caller is told the compaction failed rather than told a compaction that did not
// run, whose answer carries the claim's task with it.
func TestACompactionOfAClaimWhoseShimIsNotConnectedSaysNothingWasAsked(t *testing.T) {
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

// A compaction whose end the store would not write is answered as the store failure it is. Oh My
// Pi compacted the session and the write that gives the claim back did not happen, so the claim
// is left working and the task it owes is unsent: answered 200 it would tell the caller a
// compaction that did not run, whose answer promises the claim is back and its task has gone
// again.
func TestACompactionWhoseEndTheStoreWouldNotWriteAnswersTheStoreFailure(t *testing.T) {
	h := compactHarness(t, nil)
	token := idleOnTheLadder(t, h)
	conn := connected(h, token)
	release := conn.HoldCompact()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)
	}()
	waitForCompacting(t, h, token)
	// The view reads compacting before the take's store write runs; only a compaction the
	// connection has received proves that write ran, so the pool closes under the end's write alone.
	waitForCompactionAsked(t, conn, token)

	// The store is gone from here on, so the write the compaction's end makes fails.
	h.store.Pool().Close()
	release()

	refused(t, <-answered, http.StatusInternalServerError, compactionFailed)
	if got := len(conn.Compactions()); got != 1 {
		t.Fatalf("Oh My Pi was asked for %d compactions, want the one that ran", got)
	}
	if prompts := conn.Prompts(); len(prompts) != 0 {
		t.Fatalf("the connection was sent %#v, want nothing: the claim was never given back", prompts)
	}
}

// A claim that loses its process while its session is being compacted is sent nothing by the
// compaction's end: that end reaches a claim the relaunch has moved past, so it decides nothing.
// The answer says the claim was not given back and its owed task was not sent, and says nothing
// of when that task goes, where a compaction reported as run would have the CLI say the task
// had gone again when nothing had sent it.
func TestACompactionOfAClaimThatLosesItsProcessSaysItWasNotGivenBack(t *testing.T) {
	h := compactHarness(t, nil)
	token := idleOnTheLadder(t, h)
	conn := connected(h, token)
	owed := h.stored(token).Pending.ID
	release := conn.HoldCompact()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)
	}()
	waitForCompacting(t, h, token)

	h.relaunch(token)
	release()

	refusedSaying(t, <-answered, http.StatusConflict, compactionFailed,
		string(token)+" lost its process while its session was being compacted: it was not given back, and the task it owes was not sent. "+wantAskAgainLater)
	settled(h, token)
	if prompts := conn.Prompts(); len(prompts) != 0 {
		t.Fatalf("the connection was sent %#v, want nothing: the compaction's end reached a claim its relaunch had moved past", prompts)
	}

	h.ready(token, "ses_implementer", 2)

	settled(h, token)
	if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != owed {
		t.Fatalf("the relaunched claim was sent %#v, want the one task it owed (%s)", prompts, owed)
	}
}

// The reason a compaction did not run is words the daemon did not write — Oh My Pi's, and
// through it a model's own explanation — and it reaches the controller's tool result and so its
// next prompt. The answer carries what the operation needs of it and no more.
func TestACompactionsReasonIsBoundedBeforeItReachesTheCaller(t *testing.T) {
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
