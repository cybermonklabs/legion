package supervise

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const bridgeConsumerChild = "LEGION_BRIDGE_CONSUMER_CHILD"

type bridgeConsumerRig struct {
	h        *harness
	listener *stream.Listener
	reports  chan claim.TurnOutcomeRequest
	native   net.Conn
	inputs   *json.Decoder
}

func startBridgeConsumer(t *testing.T, extraEnv ...string) *bridgeConsumerRig {
	t.Helper()
	h := newHarness(t)
	h.reach(StateReady)
	generation := h.generation()
	ctx, cancel := context.WithCancel(h.ctx)
	t.Cleanup(cancel)
	dir := testtmp.Dir(t, claudebridge.InboxLongestPath)
	t.Setenv("TMPDIR", dir)
	boot := filepath.Join(dir, "boot")
	if err := os.WriteFile(boot, []byte("consumer-test-boot"), 0o600); err != nil {
		t.Fatal(err)
	}
	reports := make(chan claim.TurnOutcomeRequest, 8)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report claim.TurnOutcomeRequest
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		answer, err := h.m.HandleTurnOutcome(r.Context(), RequestTurnOutcome{Claim: h.token,
			Generation: report.Generation, Sequence: report.Sequence, Refused: report.Outcome == claim.TurnRefused,
			Message: report.Message, HTTPStatus: report.HTTPStatus, Unprompted: report.Unprompted, Code: report.Code})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		reports <- report
		_ = json.NewEncoder(w).Encode(claim.TurnOutcomeResponse{RefusedRun: answer.RefusedRun, Failed: answer.Failed})
	}))
	t.Cleanup(api.Close)
	listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", func(token string) (claim.Token, uint64, bool, bool, error) {
		return h.token, generation, false, token == "consumer-test-boot", nil
	}, stream.Options{RPCTimeout: helperWait(t), Log: h.deps.Log})
	if err != nil {
		t.Fatal(err)
	}
	peer, err := net.DialTimeout("tcp", strings.TrimPrefix(listener.Addr(), "tcp://"), helperWait(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	if err := shimwire.NewWriter(peer).WriteFrame(shimwire.Hello2{BootToken: "consumer-test-boot"}); err != nil {
		t.Fatal(err)
	}
	if _, err := shimwire.NewReader(peer).ReadLine(); err != nil {
		t.Fatal(err)
	}
	testwait.ReceiveWithin(t, helperWait(t), "stream hello", "the stream did not register", listener.Events())
	conn, err := listener.Await(ctx, h.token)
	if err != nil {
		t.Fatal(err)
	}
	h.conns.Register(h.token, conn)
	gate, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gate.Close() })
	if err := gate.SetDeadline(time.Now().Add(helperWait(t))); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), bridgeConsumerChild+"=1", "LEGION_BRIDGE_CONSUMER_GATE="+gate.Addr().String(), "CLAUDE_CONFIG_DIR="+dir)
	env = append(env, extraEnv...)
	done := make(chan error, 1)
	go func() {
		_, err := claudebridge.Run(ctx, claudebridge.Config{
			Argv:      []string{exe, "-test.run=^TestClaudeBridgeConsumerNative$"},
			Env:       env,
			SessionID: "11111111-2222-4333-8444-555555555555", DaemonURL: api.URL, BootTokenFile: boot,
			Generation: generation, Stdin: peer, Stdout: peer, Log: h.logs,
		})
		done <- err
	}()
	t.Cleanup(func() {
		drained := make(chan struct{})
		go func() {
			for range listener.Events() {
			}
			close(drained)
		}()
		cancel()
		_ = peer.Close()
		if err := testwait.ReceiveWithin(t, helperWait(t), "bridge exit", "the bridge did not stop", done); err != nil {
			t.Error(err)
		}
		testwait.ReceiveWithin(t, helperWait(t), "stream exit", "the stream did not close", drained)
	})
	native, err := gate.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = native.Close() })
	if err := native.SetDeadline(time.Now().Add(helperWait(t))); err != nil {
		t.Fatal(err)
	}
	return &bridgeConsumerRig{h: h, listener: listener, reports: reports, native: native, inputs: json.NewDecoder(native)}
}

func (r *bridgeConsumerRig) release(t *testing.T) {
	t.Helper()
	if _, err := r.native.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
}

func (r *bridgeConsumerRig) waitLogged(t *testing.T, text string) {
	t.Helper()
	if !testwait.Holds(helperWait(t), 5*time.Millisecond, func() bool { return strings.Contains(r.h.logs.String(), text) }) {
		t.Fatalf("bridge did not log %q:\n%s", text, r.h.logs.String())
	}
}

func dialBridgeInbox(t *testing.T, path string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("unix", path, helperWait(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(helperWait(t))); err != nil {
		t.Fatal(err)
	}
	return conn, bufio.NewReader(conn)
}

func writeInboxJSON(t *testing.T, conn net.Conn, v any) {
	t.Helper()
	line, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}

// The child stands in only for native Claude Code. Bridge frames go through the real stream
// connection before reaching Machine.Handle; the harness must not invent a late refusal that the
// connection would drop.
func TestClaudeBridgeBackgroundFailureIsJudgedOnce(t *testing.T) {
	for _, own := range []string{"completed", "cancelled", "discarded", "refused", "runs"} {
		t.Run(own, func(t *testing.T) {
			r := startBridgeConsumer(t, "LEGION_BRIDGE_CONSUMER_OWN="+own)
			h := r.h
			h.must(RequestDeliver{Claim: h.token, Task: "consumer task", Generation: 7})
			first := h.pending().ID
			var input bridgeConsumerInput
			if err := r.inputs.Decode(&input); err != nil {
				t.Fatal(err)
			}
			if input.UUID == "" {
				t.Fatal("the bridge wrote the prompt with no native UUID")
			}
			report := testwait.ReceiveWithin(t, helperWait(t), "background report", "no report reached the consumer", r.reports)
			if report.Outcome != claim.TurnRefused || report.HTTPStatus != 529 || !report.Unprompted {
				t.Fatalf("background report: %+v", report)
			}
			if live, stored := h.claim().ProviderErrorRun, h.store.load(h.token).ProviderErrorRun; live != 1 || stored != 1 {
				t.Fatalf("after background report: provider-error run live=%d stored=%d, want 1", live, stored)
			}
			t.Log("consumer: background report handled, providerErrorRun live=1 stored=1")
			r.release(t)
			consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-1")
			if own == "runs" {
				testwait.ReceiveWithin(t, helperWait(t), "clean report", "no clean report reached the consumer", r.reports)
			}
			wantRun := 1
			if own == "runs" {
				wantRun = 0
			}
			if live, stored := h.claim().ProviderErrorRun, h.store.load(h.token).ProviderErrorRun; live != wantRun || stored != wantRun {
				t.Fatalf("provider-error run live=%d stored=%d, want %d", live, stored, wantRun)
			}
			if own == "runs" {
				if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
					t.Fatalf("clean prompt did not retire its task and serve run 7: %+v", c.Pending)
				}
				h.wantBudgets(Budgets{})
				t.Log("consumer: task retired, serving=7, providerErrorRun live=0 stored=0")
				return
			}
			kept := h.pending()
			if kept.ID == first || kept.Task != "consumer task" || !kept.ConfirmedAt.IsZero() {
				t.Fatalf("unrun prompt was not made eligible to resend: %+v; original id %s", kept, first)
			}
			if kept.ProviderErrorRetries != 0 {
				t.Fatalf("task retry count %d, want 0: the background failure must not charge the unrun task", kept.ProviderErrorRetries)
			}
			t.Log("consumer: task kept under a new id, confirmed=false, providerErrorRun live=1 stored=1, taskRetries=0")
			var resend bridgeConsumerInput
			if err := r.inputs.Decode(&resend); err != nil {
				t.Fatalf("the eligible task was not actually resent: %v", err)
			}
			if !strings.Contains(string(resend.Message), "consumer task") || resend.UUID == input.UUID {
				t.Fatalf("resent native input: %+v", resend)
			}
			r.release(t)
			consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-2")
			testwait.ReceiveWithin(t, helperWait(t), "resent prompt report", "no report for the resent task", r.reports)
			if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 || c.ProviderErrorRun != 0 {
				t.Fatalf("resent task did not complete cleanly: pending=%+v serving=%d provider-error run=%d", c.Pending, c.ServingGeneration, c.ProviderErrorRun)
			}
			h.wantBudgets(Budgets{})
			t.Log("consumer: resent task completed, pending=nil, serving=7, providerErrorRun=0, budgets uncharged")
		})
	}
}

// Through the real bridge, stream and Machine: whether an Envoy Send was queued before the
// background 529 or arrived during the wait before the prompt's own final row, the unrun prompt is
// refused busy before the queued Send continues. Live and stored ProviderErrorRun stay 1 (with 0
// task retries) before the Send's clean turn runs; the Send completes without retiring the unrun
// task; and after that turn ends the daemon resends and retires the task only on its own run.
func TestClaudeBridgeQueuedSendDoesNotCompleteUnrunPrompt(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
	}{
		{"send_queued_before_failure", "send-before-failure"},
		{"send_arrives_after_failure_before_own_final", "send-after-failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := startBridgeConsumer(t, "LEGION_BRIDGE_CONSUMER_MODE="+tc.mode, "LEGION_BRIDGE_CONSUMER_OWN=cancelled")
			h := r.h
			h.must(RequestDeliver{Claim: h.token, Task: "consumer task", Generation: 7})
			first := h.pending().ID
			var input bridgeConsumerInput
			if err := r.inputs.Decode(&input); err != nil {
				t.Fatal(err)
			}
			if input.UUID == "" || input.Inbox == "" {
				t.Fatalf("first native input missing uuid or inbox: %+v", input)
			}
			inboxConn, inboxReader := dialBridgeInbox(t, input.Inbox)
			queueSend := func() {
				writeInboxJSON(t, inboxConn, claudebridge.InboxDelivery{ID: "queued-send", Content: "queued envoy work"})
				r.waitLogged(t, "Envoy delivery queued-send waits")
			}
			if tc.mode == "send-before-failure" {
				queueSend()
				r.release(t)
			}
			report := testwait.ReceiveWithin(t, helperWait(t), "background report", "no report reached the consumer", r.reports)
			if report.Outcome != claim.TurnRefused || report.HTTPStatus != 529 || !report.Unprompted {
				t.Fatalf("background report: %+v", report)
			}
			if live, stored := h.claim().ProviderErrorRun, h.store.load(h.token).ProviderErrorRun; live != 1 || stored != 1 {
				t.Fatalf("after background report: provider-error run live=%d stored=%d, want 1", live, stored)
			}
			t.Log("consumer: background report handled, providerErrorRun live=1 stored=1")
			if tc.mode == "send-after-failure" {
				queueSend()
			}
			r.release(t)
			var queued bridgeConsumerInput
			if err := r.inputs.Decode(&queued); err != nil {
				t.Fatalf("queued Send was not written: %v", err)
			}
			if !strings.Contains(string(queued.Message), "queued envoy work") || queued.UUID == "" || queued.UUID == input.UUID {
				t.Fatalf("queued Send native input: %+v", queued)
			}
			// Barrier before the queued Send's clean turn finishes and resets ProviderErrorRun to 0.
			mid := consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-queued")
			if live, stored := h.claim().ProviderErrorRun, h.store.load(h.token).ProviderErrorRun; live != 1 || stored != 1 {
				t.Fatalf("after busy refusal and before queued Send completes: provider-error run live=%d stored=%d, want 1", live, stored)
			}
			if mid.lateRefusal {
				kept := h.pending()
				if kept.ID == first || kept.Task != "consumer task" || !kept.ConfirmedAt.IsZero() || kept.ProviderErrorRetries != 0 {
					t.Fatalf("after busy refusal: pending=%+v (original %s), want rotated unconfirmed task with 0 retries", kept, first)
				}
				t.Log("consumer: before queued Send completes, lateRefusal rotated task unconfirmed, providerErrorRun live=1 stored=1, taskRetries=0")
			}
			r.release(t)
			line, err := inboxReader.ReadBytes('\n')
			if err != nil {
				t.Fatalf("read queued Send answer: %v", err)
			}
			var sendAnswer claudebridge.InboxAnswer
			if err := json.Unmarshal(line, &sendAnswer); err != nil {
				t.Fatal(err)
			}
			if sendAnswer.ID != "queued-send" || !sendAnswer.OK || sendAnswer.Error != "" {
				t.Fatalf("queued Send answer: %+v, want ok", sendAnswer)
			}
			end := consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-1")
			if c := h.claim(); c.Pending == nil || c.ServingGeneration != 0 {
				t.Fatalf("queued Send completed the unrun prompt: pending=%+v serving=%d, want consumer task still pending", c.Pending, c.ServingGeneration)
			}
			if mid.promptResult || end.promptResult {
				t.Fatalf("queued Send emitted a prompt_result for the unrun prompt (mid=%+v end=%+v)", mid, end)
			}
			sendReport := testwait.ReceiveWithin(t, helperWait(t), "queued Send report", "no report for queued Send", r.reports)
			if sendReport.Outcome != claim.TurnClean || !sendReport.Unprompted {
				t.Fatalf("queued Send report: %+v, want unprompted clean", sendReport)
			}
			if !mid.lateRefusal {
				t.Fatal("missing late busy refusal before queued Send continuation")
			}
			if kept := h.pending(); kept.ProviderErrorRetries != 0 {
				t.Fatalf("after queued Send turn: task retry count=%d, want 0", kept.ProviderErrorRetries)
			}
			var resend bridgeConsumerInput
			if err := r.inputs.Decode(&resend); err != nil {
				t.Fatalf("the unrun prompt was not resent after queued Send finished: %v", err)
			}
			if !strings.Contains(string(resend.Message), "consumer task") || resend.UUID == input.UUID || resend.UUID == queued.UUID {
				t.Fatalf("resent native input: %+v", resend)
			}
			r.release(t)
			consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-2")
			ownReport := testwait.ReceiveWithin(t, helperWait(t), "resent prompt report", "no report for resent task", r.reports)
			if ownReport.Outcome != claim.TurnClean || ownReport.Unprompted {
				t.Fatalf("resent prompt report: %+v, want prompted clean", ownReport)
			}
			if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 || c.ProviderErrorRun != 0 {
				t.Fatalf("resent task did not complete cleanly: pending=%+v serving=%d provider-error run=%d", c.Pending, c.ServingGeneration, c.ProviderErrorRun)
			}
			if stored := h.store.load(h.token).ProviderErrorRun; stored != 0 {
				t.Fatalf("stored provider-error run = %d after clean completion, want 0", stored)
			}
			h.wantBudgets(Budgets{})
			t.Log("consumer: queued Send answered ok without retiring task; resent task completed cleanly, serving=7, providerErrorRun=0, budgets uncharged")
		})
	}
}

// Through the real bridge, stream and Machine: when a Stop is pending for a daemon prompt's turn
// and an interrupted foreign result arrives before the prompt's own final row, the background abort
// never becomes a false prompt_result or provider error; the prompt stays eligible, resends cleanly,
// and Stop withdraws the captured queued person Send.
func TestClaudeBridgeCapturedInterruptionPreservesPromptEligibility(t *testing.T) {
	r := startBridgeConsumer(t, "LEGION_BRIDGE_CONSUMER_MODE=stop-interrupted-own-final", "LEGION_BRIDGE_CONSUMER_OWN=cancelled")
	h := r.h
	h.must(RequestDeliver{Claim: h.token, Task: "consumer task", Generation: 7})
	first := h.pending().ID
	var input bridgeConsumerInput
	if err := r.inputs.Decode(&input); err != nil {
		t.Fatal(err)
	}
	if input.UUID == "" || input.Inbox == "" {
		t.Fatalf("first native input missing uuid or inbox: %+v", input)
	}
	watchConn, watchReader := dialBridgeInbox(t, input.Inbox)
	writeInboxJSON(t, watchConn, map[string]string{"id": "watch", "kind": "turns"})
	watchLine, err := watchReader.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var turnState struct {
		Running bool   `json:"running"`
		Turn    string `json:"turn"`
	}
	if err := json.Unmarshal(watchLine, &turnState); err != nil || !turnState.Running || turnState.Turn == "" {
		t.Fatalf("watch turn state %q: %v", watchLine, err)
	}
	personConn, personReader := dialBridgeInbox(t, input.Inbox)
	writeInboxJSON(t, personConn, claudebridge.InboxDelivery{ID: "next", Message: "dispatch-next", Content: "say next"})
	r.waitLogged(t, "Envoy delivery next waits")
	stopConn, stopReader := dialBridgeInbox(t, input.Inbox)
	writeInboxJSON(t, stopConn, map[string]string{"id": "stop", "kind": "stop", "turn": turnState.Turn})
	report := testwait.ReceiveWithin(t, helperWait(t), "interrupted background report", "no report for interrupted background turn", r.reports)
	if report.Outcome != claim.TurnClean || !report.Unprompted {
		t.Fatalf("interrupted background report: %+v, want unprompted clean", report)
	}
	if live, stored := h.claim().ProviderErrorRun, h.store.load(h.token).ProviderErrorRun; live != 0 || stored != 0 {
		t.Fatalf("interrupted background turn incremented provider-error run: live=%d stored=%d", live, stored)
	}
	r.release(t)
	seen := consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-1")
	if !seen.lateRefusal || seen.promptResult {
		t.Fatalf("unrun prompt turn events: %+v, want lateRefusal and no promptResult", seen)
	}
	stopLine, err := stopReader.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var stopAnswer claudebridge.InboxAnswer
	if err := json.Unmarshal(stopLine, &stopAnswer); err != nil {
		t.Fatal(err)
	}
	if stopAnswer.ID != "stop" || !stopAnswer.OK || stopAnswer.Outcome != "stopped" || stopAnswer.Withdrawn == nil || !slices.Equal(*stopAnswer.Withdrawn, []string{"dispatch-next"}) {
		t.Fatalf("stop answer: %+v, want stopped withdrawing [dispatch-next]", stopAnswer)
	}
	personLine, err := personReader.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var personAnswer claudebridge.InboxAnswer
	if err := json.Unmarshal(personLine, &personAnswer); err != nil {
		t.Fatal(err)
	}
	if personAnswer.ID != "next" || personAnswer.OK || personAnswer.Code != "withdrawn" {
		t.Fatalf("person delivery answer: %+v, want withdrawn", personAnswer)
	}
	kept := h.pending()
	if kept.ID == first || kept.Task != "consumer task" || kept.ProviderErrorRetries != 0 || h.claim().ServingGeneration != 0 {
		t.Fatalf("unrun prompt after interrupted deferred finish: pending=%+v serving=%d (original %s)", kept, h.claim().ServingGeneration, first)
	}
	var resend bridgeConsumerInput
	if err := r.inputs.Decode(&resend); err != nil {
		t.Fatalf("unrun prompt was not resent: %v", err)
	}
	if !strings.Contains(string(resend.Message), "consumer task") || resend.UUID == input.UUID {
		t.Fatalf("resent native input: %+v", resend)
	}
	r.release(t)
	consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-2")
	ownReport := testwait.ReceiveWithin(t, helperWait(t), "resent prompt report", "no report for resent task", r.reports)
	if ownReport.Outcome != claim.TurnClean || ownReport.Unprompted {
		t.Fatalf("resent prompt report: %+v, want prompted clean", ownReport)
	}
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 || c.ProviderErrorRun != 0 {
		t.Fatalf("resent task did not complete cleanly: pending=%+v serving=%d provider-error run=%d", c.Pending, c.ServingGeneration, c.ProviderErrorRun)
	}
	h.wantBudgets(Budgets{})
	t.Log("consumer: interrupted deferred finish withdrew dispatch-next, refused unrun prompt busy without false prompt_result, and resent task completed cleanly")
}

// Through the real bridge, stream and Machine: the daemon's prompt runs its own clean step, a
// queued person's Send continues the same turn, and another turn's result (clean, a provider's
// 529, or interrupted under a person's Stop) comes before the Send's own final row. The prompt is
// never refused busy or sent again. Without the Stop the turn's end completes it from its own
// result and Machine retires it once; under the Stop the turn ends aborted, as on main, with no
// error object. The other turn's result is judged once, unprompted.
func TestClaudeBridgePromptThatRanIsNotRefusedByAQueuedSendsForeignEnd(t *testing.T) {
	for _, foreign := range []string{"clean", "529", "stop"} {
		t.Run(foreign, func(t *testing.T) {
			r := startBridgeConsumer(t, "LEGION_BRIDGE_CONSUMER_MODE=prompt-ran-foreign-"+foreign)
			h := r.h
			h.must(RequestDeliver{Claim: h.token, Task: "consumer task", Phase: "testing", Generation: 7,
				Entry: 4, PhaseAssignment: true, PhaseAssignmentEntry: 4})
			var input bridgeConsumerInput
			if err := r.inputs.Decode(&input); err != nil {
				t.Fatal(err)
			}
			if input.UUID == "" || input.Inbox == "" {
				t.Fatalf("first native input missing uuid or inbox: %+v", input)
			}
			watchConn, watchReader := dialBridgeInbox(t, input.Inbox)
			writeInboxJSON(t, watchConn, map[string]string{"id": "watch", "kind": "turns"})
			watchLine, err := watchReader.ReadBytes('\n')
			if err != nil {
				t.Fatal(err)
			}
			var turnState struct {
				Running bool   `json:"running"`
				Turn    string `json:"turn"`
			}
			if err := json.Unmarshal(watchLine, &turnState); err != nil || !turnState.Running || turnState.Turn == "" {
				t.Fatalf("watch turn state %q: %v", watchLine, err)
			}
			personConn, personReader := dialBridgeInbox(t, input.Inbox)
			writeInboxJSON(t, personConn, claudebridge.InboxDelivery{ID: "next", Message: "dispatch-next", Content: "say next"})
			r.waitLogged(t, "Envoy delivery next waits")
			r.release(t)
			var queued bridgeConsumerInput
			if err := r.inputs.Decode(&queued); err != nil {
				t.Fatalf("queued Send was not written after the prompt's own step: %v", err)
			}
			if !strings.Contains(string(queued.Message), "say next") || queued.UUID == input.UUID {
				t.Fatalf("queued Send native input: %+v", queued)
			}
			var stopReader *bufio.Reader
			if foreign == "stop" {
				var stopConn net.Conn
				stopConn, stopReader = dialBridgeInbox(t, input.Inbox)
				writeInboxJSON(t, stopConn, map[string]string{"id": "stop", "kind": "stop", "turn": turnState.Turn})
			}
			report := testwait.ReceiveWithin(t, helperWait(t), "foreign report", "no report for the foreign turn", r.reports)
			wantOutcome, wantStatus, wantRun := claim.TurnClean, 0, 0
			if foreign == "529" {
				wantOutcome, wantStatus, wantRun = claim.TurnRefused, 529, 1
			}
			if !report.Unprompted || report.Outcome != wantOutcome || report.HTTPStatus != wantStatus {
				t.Fatalf("foreign report: %+v", report)
			}
			if live, stored := h.claim().ProviderErrorRun, h.store.load(h.token).ProviderErrorRun; live != wantRun || stored != wantRun {
				t.Fatalf("after the foreign report: provider-error run live=%d stored=%d, want %d", live, stored, wantRun)
			}
			r.release(t)
			seen := consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-1")
			wantPrompt := shimwire.PromptStatusCompleted
			if foreign == "stop" {
				wantPrompt = "aborted"
			}
			if seen.lateRefusal || seen.promptResults != 1 || seen.promptStatus != wantPrompt || seen.promptError != "" {
				t.Fatalf("the prompt that ran: %+v, want no late refusal and one %s prompt_result with no error", seen, wantPrompt)
			}
			turnReport := testwait.ReceiveWithin(t, helperWait(t), "the prompt's turn report", "no report for the prompt's turn", r.reports)
			if turnReport.Unprompted || turnReport.Outcome != claim.TurnClean || turnReport.HTTPStatus != 0 {
				t.Fatalf("the prompt's turn report: %+v, want prompted clean", turnReport)
			}
			if live, stored := h.claim().ProviderErrorRun, h.store.load(h.token).ProviderErrorRun; live != 0 || stored != 0 {
				t.Fatalf("after the prompt's clean turn: provider-error run live=%d stored=%d, want 0", live, stored)
			}
			personLine, err := personReader.ReadBytes('\n')
			if err != nil {
				t.Fatal(err)
			}
			var personAnswer claudebridge.InboxAnswer
			if err := json.Unmarshal(personLine, &personAnswer); err != nil {
				t.Fatal(err)
			}
			if foreign == "stop" {
				stopLine, err := stopReader.ReadBytes('\n')
				if err != nil {
					t.Fatal(err)
				}
				var stopAnswer claudebridge.InboxAnswer
				if err := json.Unmarshal(stopLine, &stopAnswer); err != nil {
					t.Fatal(err)
				}
				if stopAnswer.ID != "stop" || !stopAnswer.OK || stopAnswer.Outcome != "stopped" || stopAnswer.Withdrawn == nil || !slices.Equal(*stopAnswer.Withdrawn, []string{"dispatch-next"}) {
					t.Fatalf("stop answer: %+v, want stopped withdrawing [dispatch-next]", stopAnswer)
				}
				if personAnswer.ID != "next" || personAnswer.OK || personAnswer.Code != "withdrawn" {
					t.Fatalf("person delivery answer: %+v, want withdrawn", personAnswer)
				}
				// Machine retires an aborted turn without certifying the phase assignment as completed.
				c, stored := h.claim(), h.store.load(h.token)
				if c.Pending != nil || c.ServingGeneration != 7 {
					t.Fatalf("the aborted prompt's task: pending=%+v serving=%d, want retired as ran", c.Pending, c.ServingGeneration)
				}
				if c.CompletedPhase != (PhaseCompletion{}) || stored.CompletedPhase != (PhaseCompletion{}) {
					t.Fatalf("aborted stop certified phase completion: live=%+v stored=%+v, want empty", c.CompletedPhase, stored.CompletedPhase)
				}
				h.wantBudgets(Budgets{})
				t.Log("consumer: stop ended the turn aborted with empty live/stored CompletedPhase and exact withdrawal [dispatch-next]")
				return
			}
			if personAnswer.ID != "next" || personAnswer.OK || personAnswer.Code != "" || personAnswer.Error == "" {
				t.Fatalf("person delivery answer: %+v, want not taken", personAnswer)
			}
			c, stored := h.claim(), h.store.load(h.token)
			if c.Pending != nil || c.ServingGeneration != 7 {
				t.Fatalf("the prompt that ran was not retired once: pending=%+v serving=%d", c.Pending, c.ServingGeneration)
			}
			if !c.CompletedPhase.Matches(c.Session, 7, "testing", "", 4, c.WorkRevision) ||
				!stored.CompletedPhase.Matches(stored.Session, 7, "testing", "", 4, stored.WorkRevision) {
				t.Fatalf("completed prompt did not record phase completion: live=%+v stored=%+v (session=%q rev=%d)",
					c.CompletedPhase, stored.CompletedPhase, c.Session, c.WorkRevision)
			}
			h.wantBudgets(Budgets{})
			t.Log("consumer: prompt that ran answered completed once from its own result, retired with live/stored CompletedPhase, no late refusal or resend; foreign result judged once")
		})
	}
}

type consumerSeen struct {
	lateRefusal   bool
	promptResult  bool
	promptResults int
	promptStatus  string
	promptError   string
}

func consumeBridgeConsumerUntil(t *testing.T, h *harness, listener *stream.Listener, boundary string) consumerSeen {
	t.Helper()
	var seen consumerSeen
	for {
		event := testwait.ReceiveWithin(t, helperWait(t), "bridge consumer event "+boundary, "no frame reached "+boundary, listener.Events())
		t.Logf("stream (%s): %T", boundary, event)
		switch ev := event.(type) {
		case stream.TurnStart:
			h.mustQuiet(StreamTurnStart{Claim: ev.Claim, DeliveryID: ev.DeliveryID})
		case stream.TurnEnd:
			h.mustQuiet(StreamTurnEnd{Claim: ev.Claim})
		case stream.PromptResult:
			seen.promptResult = true
			seen.promptResults++
			seen.promptStatus, seen.promptError = ev.Status, ev.Error
			h.mustQuiet(StreamPromptResult{Claim: ev.Claim, DeliveryID: ev.DeliveryID, AgentInvoked: ev.AgentInvoked,
				Status: ev.Status, Error: ev.Error, Retryable: ev.Retryable, HTTPStatus: ev.HTTPStatus,
				Provider: ev.Provider, Model: ev.Model, Code: ev.Code, Outcome: ev.Outcome})
		case stream.LateRefusal:
			seen.lateRefusal = true
			h.mustQuiet(StreamLateRefusal{Claim: ev.Claim, DeliveryID: ev.DeliveryID, Error: ev.Error,
				Outcome: ev.Outcome, Replayed: ev.Replayed, ConnSequence: ev.ConnSequence})
		case stream.ToolStep:
			if ev.Tool != boundary {
				t.Fatalf("unexpected tool step %q, want %q", ev.Tool, boundary)
			}
			return seen
		default:
			t.Fatalf("unexpected bridge event %T: %+v", event, event)
		}
	}
}

type bridgeConsumerInput struct {
	Type      string          `json:"type"`
	UUID      string          `json:"uuid"`
	RequestID string          `json:"request_id"`
	Message   json.RawMessage `json:"message"`
	Inbox     string          `json:"inbox,omitempty"`
}

func TestClaudeBridgeConsumerNative(t *testing.T) {
	if os.Getenv(bridgeConsumerChild) != "1" {
		return
	}
	signal.Reset(syscall.SIGTERM)
	if err := runBridgeConsumerNative(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func runBridgeConsumerNative() error {
	gate, err := net.Dial("tcp", os.Getenv("LEGION_BRIDGE_CONSUMER_GATE"))
	if err != nil {
		return err
	}
	defer gate.Close()
	out := json.NewEncoder(os.Stdout)
	trace := json.NewEncoder(gate)
	rows := bufio.NewScanner(os.Stdin)
	mode := os.Getenv("LEGION_BRIDGE_CONSUMER_MODE")
	own := os.Getenv("LEGION_BRIDGE_CONSUMER_OWN")
	boundary := func(name string) error {
		// A stream event after the native end is a FIFO barrier, unlike a marker on the gate:
		// writing the gate says nothing about whether the bridge has read its stdout yet.
		return out.Encode(map[string]any{"type": "assistant", "message": map[string]any{"content": []map[string]string{{
			"type": "tool_use", "name": name}}}})
	}
	waitGate := func() bool {
		_, err := io.ReadFull(gate, make([]byte, 1))
		return err == nil
	}
	turn := 0
	for rows.Scan() {
		var input bridgeConsumerInput
		if err := json.Unmarshal(rows.Bytes(), &input); err != nil {
			return err
		}
		if input.Type == "control_request" {
			if err := out.Encode(map[string]any{"type": "control_response", "response": map[string]any{"request_id": input.RequestID, "subtype": "success"}}); err != nil {
				return err
			}
			continue
		}
		if input.Type != "user" {
			return fmt.Errorf("unexpected native input %s", input.Type)
		}
		if input.UUID == "" {
			return fmt.Errorf("native user input has no UUID")
		}
		turn++
		if turn == 1 {
			input.Inbox = os.Getenv(claudebridge.InboxVariable)
		}
		if err := trace.Encode(input); err != nil {
			return err
		}
		lifecycle := func(state string) error {
			return out.Encode(map[string]any{"type": "command_lifecycle", "command_uuid": input.UUID, "state": state})
		}
		if err := lifecycle("queued"); err != nil {
			return err
		}
		runClean := func(bname string) error {
			if err := lifecycle("started"); err != nil {
				return err
			}
			if err := out.Encode(map[string]any{"type": "system", "subtype": "init", "session_id": "consumer", "user_message_uuids": []string{input.UUID}}); err != nil {
				return err
			}
			if err := out.Encode(map[string]any{"type": "user", "isReplay": true, "uuid": input.UUID, "message": input.Message}); err != nil {
				return err
			}
			if err := out.Encode(map[string]any{"type": "result", "subtype": "success", "num_turns": 1, "user_message_uuids": []string{input.UUID}}); err != nil {
				return err
			}
			if err := lifecycle("completed"); err != nil {
				return err
			}
			return boundary(bname)
		}
		switch {
		case mode == "send-before-failure" || mode == "send-after-failure":
			switch turn {
			case 1:
				if mode == "send-before-failure" && !waitGate() {
					return nil
				}
				if err := out.Encode(map[string]any{"type": "system", "subtype": "init", "session_id": "consumer"}); err != nil {
					return err
				}
				if err := out.Encode(map[string]any{"type": "result", "subtype": "success", "is_error": true,
					"terminal_reason": "api_error", "api_error_status": 529, "errors": []string{"background-provider-failure"},
					"user_message_uuids": []string{"background-input"}}); err != nil {
					return err
				}
				if !waitGate() {
					return nil
				}
				if err := lifecycle(own); err != nil {
					return err
				}
			case 2:
				if err := boundary("consumer-boundary-queued"); err != nil {
					return err
				}
				if !waitGate() {
					return nil
				}
				if err := runClean("consumer-boundary-1"); err != nil {
					return err
				}
			default:
				if !waitGate() {
					return nil
				}
				if err := runClean("consumer-boundary-2"); err != nil {
					return err
				}
			}
		case mode == "stop-interrupted-own-final":
			if turn == 1 {
				if err := out.Encode(map[string]any{"type": "system", "subtype": "init", "session_id": "consumer"}); err != nil {
					return err
				}
				if !rows.Scan() {
					return rows.Err()
				}
				var interrupt bridgeConsumerInput
				if err := json.Unmarshal(rows.Bytes(), &interrupt); err != nil || interrupt.Type != "control_request" {
					return fmt.Errorf("expected interrupt control_request, got %s", rows.Text())
				}
				if err := out.Encode(map[string]any{"type": "control_response", "response": map[string]any{"request_id": interrupt.RequestID, "subtype": "success"}}); err != nil {
					return err
				}
				if err := out.Encode(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true,
					"num_turns": 1, "terminal_reason": "aborted_streaming", "errors": []string{"background-interrupted"},
					"origin": map[string]any{"kind": "task-notification"}}); err != nil {
					return err
				}
				if !waitGate() {
					return nil
				}
				if err := lifecycle(own); err != nil {
					return err
				}
				if err := boundary("consumer-boundary-1"); err != nil {
					return err
				}
			} else {
				if !waitGate() {
					return nil
				}
				if err := runClean("consumer-boundary-2"); err != nil {
					return err
				}
			}
		case strings.HasPrefix(mode, "prompt-ran-foreign-"):
			if turn == 1 {
				if !waitGate() {
					return nil
				}
				if err := lifecycle("started"); err != nil {
					return err
				}
				for _, line := range []map[string]any{
					{"type": "system", "subtype": "init", "session_id": "consumer", "user_message_uuids": []string{input.UUID}},
					{"type": "user", "isReplay": true, "uuid": input.UUID, "message": input.Message},
					{"type": "result", "subtype": "success", "num_turns": 1, "user_message_uuids": []string{input.UUID}},
				} {
					if err := out.Encode(line); err != nil {
						return err
					}
				}
				if err := lifecycle("completed"); err != nil {
					return err
				}
				continue
			}
			if err := out.Encode(map[string]any{"type": "system", "subtype": "init", "session_id": "consumer"}); err != nil {
				return err
			}
			foreign := map[string]any{"type": "result", "subtype": "success", "num_turns": 1,
				"origin": map[string]any{"kind": "task-notification"}}
			switch strings.TrimPrefix(mode, "prompt-ran-foreign-") {
			case "529":
				foreign = map[string]any{"type": "result", "subtype": "success", "is_error": true,
					"terminal_reason": "api_error", "api_error_status": 529, "errors": []string{"background-provider-failure"},
					"user_message_uuids": []string{"background-input"}}
			case "stop":
				if !rows.Scan() {
					return rows.Err()
				}
				var interrupt bridgeConsumerInput
				if err := json.Unmarshal(rows.Bytes(), &interrupt); err != nil || interrupt.Type != "control_request" {
					return fmt.Errorf("expected interrupt control_request, got %s", rows.Text())
				}
				if err := out.Encode(map[string]any{"type": "control_response", "response": map[string]any{"request_id": interrupt.RequestID, "subtype": "success"}}); err != nil {
					return err
				}
				foreign = map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true,
					"num_turns": 1, "terminal_reason": "aborted_streaming", "errors": []string{"background-interrupted"},
					"origin": map[string]any{"kind": "task-notification"}}
			}
			if err := out.Encode(foreign); err != nil {
				return err
			}
			if !waitGate() {
				return nil
			}
			if err := lifecycle("cancelled"); err != nil {
				return err
			}
			if err := boundary("consumer-boundary-1"); err != nil {
				return err
			}
		default:
			if turn == 1 {
				if err := out.Encode(map[string]any{"type": "system", "subtype": "init", "session_id": "consumer"}); err != nil {
					return err
				}
				if err := out.Encode(map[string]any{"type": "result", "subtype": "success", "is_error": true,
					"terminal_reason": "api_error", "api_error_status": 529, "errors": []string{"background-provider-failure"},
					"user_message_uuids": []string{"background-input"}}); err != nil {
					return err
				}
			}
			if !waitGate() {
				return nil
			}
			if turn > 1 || own == "runs" {
				if err := runClean(fmt.Sprintf("consumer-boundary-%d", turn)); err != nil {
					return err
				}
			} else {
				if err := lifecycle(own); err != nil {
					return err
				}
				if err := boundary(fmt.Sprintf("consumer-boundary-%d", turn)); err != nil {
					return err
				}
			}
		}
	}
	return rows.Err()
}
