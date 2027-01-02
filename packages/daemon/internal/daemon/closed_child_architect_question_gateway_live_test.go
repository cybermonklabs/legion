//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

// closedChildRealTurn bounds one turn of the real architect on the gateway's model.
const closedChildRealTurn = 20 * time.Minute

// The closed child's late failure reaches its open parent's architect, and the architect's own turn, on the
// gateway's model (LEGION_E2E_RIG_MODEL=gateway through scripts/e2e/lib/live-rig.sh), opens the one question
// the person reads in Dispatch's Inbox. No stand-in writes the command: the parent architect's pane runs the
// real model, so the question exists only if that model, reading the notice, asked it in its own session.
//
// Not parallel: startRig restores the process environment.
func TestAClosedChildCheckGetsOneQuestionFromItsOpenParentsRealArchitectLive(t *testing.T) {
	r := startRig(t, rigOptions{
		script: "scripts/e2e/lib/live-rig.sh", model: rigModelGateway, project: "LEGION", withoutDesignGate: true,
		dispatch: true, dispatchGitHub: routedCheckGitHub(t), listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener"),
	})
	if r.listener == nil {
		t.Fatal("the closed-child notice requires the real Envoy listener")
	}
	failure := newClosedChildCheckCase(t, r.scratch)
	failure.requireClosedChildRefusesQuestion(t)
	r.rt.dispatchTokenFile = ""
	r.rt.environment = sharedScratchBroker().withDaemonIdentity(append(r.rt.environment, "DISPATCH_TOKEN_BROKER=1"))
	owner := r.token(failure.parent, claim.RoleArchitect)
	r.rt.standsIn = func(token claim.Token) bool { return token != owner }
	r.cfg.ControllerWakeInterval = time.Hour
	serveFirstMessageGitHub(t, r, failure.parent, firstMessageLiveRepository)
	r.seed(rigSeed{issue: failure.parent, phase: phase.Planning, role: claim.RoleArchitect,
		task: "Watch the child issue's deployment.", repository: "acme/widgets", branch: "main"})
	attached := make(chan *supervisor, 1)
	r.bootWith(func(o *overrides) {
		o.supervising = func(sup *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			attached <- sup
		}
	})
	r.awaitReady(owner)
	session := r.claim(owner).Session
	if session == "" || session == scratchSession {
		t.Fatalf("the parent architect has no independent registered session: %q", session)
	}
	r.await("Envoy to give the parent architect its role", paneReady, func() bool {
		holder, state, err := r.roleHolder(owner)
		return err == nil && state == notify.StateLive && holder == session
	})
	stored := r.d.stored(owner)
	r.await("the real architect to finish its opening turn before the failure is routed", closedChildRealTurn, func() bool {
		held := r.claim(owner)
		return held.Session == session && held.LastTurnEnd != nil && claimHeldIn(held, supervise.StateIdle, stored)
	})
	failure.registerHolder(t, session)
	if before := failure.parentAsks(t); len(before) != 0 {
		t.Fatalf("UNKNOWN: %s holds questions before the failure is routed, so a question after it cannot be told apart: %+v",
			failure.parent, before)
	}

	routed := time.Now()
	var logs bytes.Buffer
	runner, _ := routedOutbox(t, &logs, time.Now)
	select {
	case runner.supervisor = <-attached:
	default:
		t.Fatal("the running daemon did not attach its claim supervisor")
	}
	wire := &closedChildNoticeWire{bearer: r.listenerToken}
	runner.notices = notify.NewWithTransport(r.listenerURL, wire, "")
	failure.route(t, runner)
	sent := wire.publications()
	if len(sent) != 1 || sent[0].status != http.StatusOK || sent[0].holder != session {
		t.Fatalf("the real listener did not confirm exactly one publication to architect session %s and none to the controller: %+v; %s",
			session, sent, logs.String())
	}
	failure.requireNotice(t, sent[0].notice)

	var sessionFile string
	r.await("the real architect to take and finish the failure turn in the same session", closedChildRealTurn, func() bool {
		held := r.claim(owner)
		if held.Session != session || held.SessionFile == "" || held.LastTurnStart == nil || held.LastTurnEnd == nil ||
			!held.LastTurnStart.After(routed) || held.LastTurnEnd.Before(*held.LastTurnStart) ||
			!claimHeldIn(held, supervise.StateIdle, stored) {
			return false
		}
		sessionFile = held.SessionFile
		return true
	})
	body, err := os.ReadFile(sessionFile)
	if err != nil {
		t.Fatalf("read architect session %s's transcript: %v", session, err)
	}
	count := 0
	for _, input := range sessionsReadTranscript(body).inputs {
		if strings.Contains(input, failure.result) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("architect session %s saw the failure in %d transcript inputs, want one", session, count)
	}

	asks := failure.parentAsks(t)
	if len(asks) != 1 || asks[0].ID == "" || asks[0].State != "open" ||
		asks[0].Author != (scratchActor{Kind: "session", ID: session}) || asks[0].WaitingOnPerson != "smoke" ||
		!(strings.Contains(asks[0].Question, failure.child) || strings.Contains(asks[0].Question, failure.result)) {
		t.Fatalf("the real architect's failure turn left %d questions on %s; want one open question from architect session %s "+
			"that names %s or %s and waits on smoke: %+v", len(asks), failure.parent, session, failure.child, failure.result, asks)
	}
	var inbox struct {
		Items []struct {
			Kind string `json:"kind"`
			Ask  struct {
				ID string `json:"id"`
			} `json:"ask"`
		} `json:"items"`
	}
	readMergeUpgradeJSON(t, failure.board, http.MethodGet, "/api/v2/me/inbox?type=question&issue="+failure.parent, nil, &inbox, "smoke")
	if len(inbox.Items) != 1 || inbox.Items[0].Kind != "ask" || inbox.Items[0].Ask.ID != asks[0].ID {
		t.Fatalf("smoke's Inbox has %d questions for %s, want the real architect's question %s: %+v",
			len(inbox.Items), failure.parent, asks[0].ID, inbox.Items)
	}
	t.Logf("the real architect session %s asked %s on %s during its failure turn (%q), and smoke's Inbox lists it",
		session, asks[0].ID, failure.parent, asks[0].Question)
}

type closedChildParentAsk struct {
	ID              string       `json:"id"`
	State           string       `json:"state"`
	Question        string       `json:"question"`
	Author          scratchActor `json:"author"`
	WaitingOnPerson string       `json:"waiting_on_person"`
}

func (f closedChildCheckCase) parentAsks(t *testing.T) []closedChildParentAsk {
	t.Helper()
	var asks []closedChildParentAsk
	dispatchCall(t, f.board.base, http.MethodGet, "/api/v1/issues/"+f.parent+"/asks?state=all", nil, &asks)
	return asks
}
