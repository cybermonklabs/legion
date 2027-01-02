//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

// Not parallel: startRig restores the process environment.
func TestAClosedChildCheckGetsOneQuestionFromItsOpenParentLive(t *testing.T) {
	r := startRig(t, rigOptions{
		script: "scripts/e2e/lib/live-rig.sh", model: rigModelStandin, project: "LEGION", withoutDesignGate: true,
		dispatch: true, dispatchGitHub: routedCheckGitHub(t), listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener"),
	})
	if r.listener == nil {
		t.Fatal("the closed-child notice requires the real Envoy listener")
	}
	failure := newClosedChildCheckCase(t, r.scratch)
	failure.requireClosedChildRefusesQuestion(t)
	turn := newClosedChildQuestionTurn(t, failure)
	agent := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent")
	writeProofFile(t, filepath.Join(agent, "models.yml"), "providers:\n"+standinProviderEntry(rigModelProvider, turn.url, true))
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
	r.await("the architect to finish its opening model turn before the failure is routed", paneReady, func() bool {
		held := r.claim(owner)
		return turn.observedOpening(held, session) && claimHeldIn(held, supervise.StateIdle, stored)
	})
	failure.registerHolder(t, session)
	if seen := turn.turnCount(); seen != 0 {
		t.Fatalf("the exact failure reached a model before routing: %d turns", seen)
	}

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
	var result closedChildQuestionResult
	r.await("the architect's failure turn to return its tool result", paneReady, func() bool {
		select {
		case result = <-turn.result:
			return true
		default:
			return false
		}
	})
	var sessionFile string
	r.await("the parent architect to finish the failure turn in the same session", paneReady, func() bool {
		held := r.claim(owner)
		if held.SessionFile == "" || !closedChildTurnEndedIn(held, session, result.observed) ||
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
	if count != 1 || turn.turnCount() != 1 {
		t.Fatalf("architect session %s saw the failure in %d transcript inputs and %d first model inputs, want one of each",
			session, count, turn.turnCount())
	}
	t.Logf("Envoy delivered the exact failed check %s on %s once to the first model input of architect session %s",
		failure.result, failure.child, session)
	if result.failed {
		t.Fatalf("the parent architect's Dispatch command failed in session %s: %s", session, result.text)
	}
	id := failure.requirePersonInbox(t, session)
	if !strings.Contains(result.text, "Asked "+id+" on ") {
		t.Fatalf("the parent architect's turn did not receive the receipt for question %s: %s", id, result.text)
	}
	t.Logf("the architect's tool receipt and smoke's Inbox both name question %s on %s from session %s", id, failure.parent, session)
}

func closedChildTurnEndedIn(held api.OperatorClaim, session string, observed time.Time) bool {
	return held.Session == session && held.LastTurnStart != nil && held.LastTurnEnd != nil &&
		!held.LastTurnStart.After(observed) && held.LastTurnEnd.After(observed)
}

type closedChildNoticePublication struct {
	notice listenerPublish
	status int
	holder string
}

type closedChildNoticeWire struct {
	bearer string
	mu     sync.Mutex
	sent   []closedChildNoticePublication
}

func (w *closedChildNoticeWire) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+w.bearer)
	if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
		return http.DefaultTransport.RoundTrip(req)
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, err
	}
	var seen closedChildNoticePublication
	err = json.NewDecoder(body).Decode(&seen.notice)
	body.Close()
	if err != nil {
		return nil, err
	}
	response, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	reply, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(reply))
	seen.status = response.StatusCode
	if seen.status == http.StatusOK {
		var answer listenerwire.PublishResponse
		if err := json.Unmarshal(reply, &answer); err != nil {
			return nil, err
		}
		seen.holder = answer.Holder
	}
	w.mu.Lock()
	w.sent = append(w.sent, seen)
	w.mu.Unlock()
	return response, nil
}

func (w *closedChildNoticeWire) publications() []closedChildNoticePublication {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]closedChildNoticePublication(nil), w.sent...)
}

type closedChildQuestionResult struct {
	text     string
	failed   bool
	observed time.Time
}

type closedChildQuestionTurn struct {
	*modelStandin
	result   chan closedChildQuestionResult
	mu       sync.Mutex
	openings []time.Time
	starts   int
}

func newClosedChildQuestionTurn(t *testing.T, failure closedChildCheckCase) *closedChildQuestionTurn {
	t.Helper()
	const call = "toolu_closed_child_question"
	turn := &closedChildQuestionTurn{
		modelStandin: &modelStandin{name: rigModelProvider},
		result:       make(chan closedChildQuestionResult, 1),
	}
	turn.serve(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":1000}`)
			return
		}
		body, ok := turn.take(w, req)
		if !ok {
			return
		}
		var input roleProfileMessages
		if err := json.Unmarshal([]byte(body), &input); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		latest := closedChildLatestMessage(input)
		if len(latest.Messages) == 0 || isSideQuestion(body) || strings.Contains(body, roleProfileSkillHintMarker) {
			streamAnthropicText(w, rigModelProvider, "I will watch the child issue.")
			return
		}
		if text, failed, found := latest.toolResult(call); found {
			select {
			case turn.result <- closedChildQuestionResult{text: text, failed: failed, observed: time.Now()}:
			default:
			}
			streamAnthropicText(w, rigModelProvider, "The question command returned.")
			return
		}
		text := latest.userText()
		if !failure.namesFailure(text) || !strings.Contains(text, "closed-check-failed on "+failure.child) ||
			!strings.Contains(text, "open one Dispatch question on "+failure.parent) {
			if text != "" {
				turn.mu.Lock()
				turn.openings = append(turn.openings, time.Now())
				turn.mu.Unlock()
			}
			streamAnthropicText(w, rigModelProvider, "I will watch the child issue.")
			return
		}
		turn.mu.Lock()
		turn.starts++
		first := turn.starts == 1
		turn.mu.Unlock()
		if !first {
			streamAnthropicText(w, rigModelProvider, "The failure was already addressed.")
			return
		}
		command := "dispatch ask --issue " + failure.parent + " --question " + tmuxPaneQuote(failure.question())
		streamAnthropicToolUse(w, rigModelProvider, call, "bash", map[string]any{"command": command, "i": "Ask the parent issue's decision owner"})
	}))
	return turn
}

func closedChildLatestMessage(input roleProfileMessages) roleProfileMessages {
	for i := len(input.Messages) - 1; i >= 0; i-- {
		var message struct {
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(input.Messages[i], &message) == nil && !isDateCwdReminder(message.Content) {
			return roleProfileMessages{Messages: input.Messages[i : i+1]}
		}
	}
	return roleProfileMessages{}
}

func (turn *closedChildQuestionTurn) observedOpening(held api.OperatorClaim, session string) bool {
	turn.mu.Lock()
	defer turn.mu.Unlock()
	for _, observed := range turn.openings {
		if closedChildTurnEndedIn(held, session, observed) {
			return true
		}
	}
	return false
}

func (turn *closedChildQuestionTurn) turnCount() int {
	turn.mu.Lock()
	defer turn.mu.Unlock()
	return turn.starts
}
