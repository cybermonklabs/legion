//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
	// The late failure is recorded only after the architect's opening turn: a real model that reads Dispatch
	// in its opening turn would otherwise find the failure before it is routed (run legion-rt-9qpwb, 11:47Z).
	failure, recordLateFailure := newLateClosedChildCheckCase(t, r.scratch)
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
	// The real architect may ask the person something in its opening turn (the parent's spec is empty). Those
	// questions are known before the failure is routed, so the failure turn's question is the one new question.
	before := failure.parentAsks(t)
	opening := make(map[string]bool, len(before))
	for _, ask := range before {
		if ask.ID == "" || opening[ask.ID] {
			t.Fatalf("UNKNOWN: Dispatch lists questions on %s without distinct IDs before the failure is routed: %+v", failure.parent, before)
		}
		opening[ask.ID] = true
	}
	t.Logf("the real architect's opening turn left %d questions on %s before the failure was recorded: %+v", len(before), failure.parent, before)
	failure = recordLateFailure()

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

	all := failure.parentAsks(t)
	var asks []closedChildParentAsk
	for _, ask := range all {
		if !opening[ask.ID] {
			asks = append(asks, ask)
		}
	}
	if len(asks) != 1 || asks[0].ID == "" || asks[0].State != "open" ||
		asks[0].Author != (scratchActor{Kind: "session", ID: session}) || asks[0].WaitingOnPerson != "smoke" ||
		!(strings.Contains(asks[0].Question, failure.child) || strings.Contains(asks[0].Question, failure.result)) {
		t.Fatalf("the real architect's failure turn opened %d new questions on %s; want one open question from architect session %s "+
			"that names %s or %s and waits on smoke (all questions: %+v)", len(asks), failure.parent, session, failure.child, failure.result, all)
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
	listed := 0
	for _, item := range inbox.Items {
		if item.Kind == "ask" && item.Ask.ID == asks[0].ID {
			listed++
		}
	}
	if listed != 1 {
		t.Fatalf("smoke's Inbox lists the real architect's failure question %s %d times among %d questions for %s, want once: %+v",
			asks[0].ID, listed, len(inbox.Items), failure.parent, inbox.Items)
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

// newLateClosedChildCheckCase builds the case of newClosedChildCheckCase (routed_checks_live_test.go) up to the
// child's verified close, and returns the late failure as a step the caller takes later.
func newLateClosedChildCheckCase(t *testing.T, board *scratchDispatch) (closedChildCheckCase, func() closedChildCheckCase) {
	t.Helper()
	ctx := t.Context()
	parent := createScratchDispatchIssue(t, board.base, "legion")
	setDispatchStatus(t, board.base, parent, "in_progress")
	var child scratchIssue
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LEGION", "title": "Closed child verification", "parent": parent, "repo": "acme/widgets",
	}, &child, asPerson)
	setDispatchStatus(t, board.base, child.Key, "in_progress")
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	const task = "closed-child"
	if _, err := client.PutTaskPlan(ctx, parent, uuid.NewString(), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
			{ID: task, Role: "implementer", Type: "implementation", Agent: "implementer", ChildIssue: child.Key, Needs: []string{}, Merges: new(false)},
		},
	}); err != nil {
		t.Fatal(err)
	}
	rig := &personHandoverRig{t: t, baseURL: board.base}
	verification := rig.writeDocument(child.Key, "verification.md", ":::check{#"+closedChildCheckBlock+" when=\"after_merge\"}\nVerify the deployment.\n:::\n")
	rig.approve(verification)
	recordScratchProtectedMerge(t, board.database, child.Key)
	merge, _ := readRoutedCheckMerge(t, board, child.Key)
	result := func(verdict, observed string) {
		t.Helper()
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues/"+child.Key+"/results", map[string]any{
			"check": closedChildCheckBlock, "commit": merge, "verdict": verdict, "observed": observed,
			"negative_control": "Compare the deployed output with the sample that has the old format.",
		}, nil, asPerson)
	}
	result("pass", "The deployed output matches the approved format.")
	closed, err := client.RequestClose(ctx, child.Key, dispatch.CloseRequest{
		RequestID: uuid.NewString(), ExpectedRevision: scratchIssueOf(t, board.base, child.Key).LastSeq,
	})
	if err != nil || closed.Outcome != "closed" {
		t.Fatalf("Dispatch did not verify the child's close: %+v (%v)", closed, err)
	}
	early := closedChildCheckCase{board: board, client: client, parent: parent, child: child.Key, merge: merge, closeRevision: closed.Revision}
	return early, func() closedChildCheckCase {
		t.Helper()
		result("fail", "The later read found the retired format in deployed output.")
		var hint intake.IssueHint
		var resultID string
		for _, event := range scratchEventsOf(t, board.base, child.Key) {
			if event.Type != "result.recorded" {
				continue
			}
			var recorded struct {
				ID      string `json:"result_id"`
				Verdict string `json:"verdict"`
			}
			if err := json.Unmarshal(event.Payload, &recorded); err != nil {
				t.Fatal(err)
			}
			if recorded.Verdict == "fail" {
				resultID = recorded.ID
				hint = intake.IssueHint{Issue: child.Key, Revision: event.Seq, Event: event.ID, Kind: event.Type}
			}
		}
		if resultID == "" || hint.Revision <= closed.Revision {
			t.Fatalf("Dispatch did not record an exact failure after the verified close: result %q, hint %+v, close %+v", resultID, hint, closed)
		}
		late := early
		late.result, late.hint = resultID, hint
		return late
	}
}
