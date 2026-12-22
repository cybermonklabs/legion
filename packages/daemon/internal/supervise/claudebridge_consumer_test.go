package supervise

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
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
	"sync"
	"sync/atomic"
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

// The bridge starts Claude Code with one --settings that routes its model calls through the
// capture, and the stand-in is this test binary, whose flag parsing would exit on an unknown flag
// before TestClaudeBridgeConsumerNative runs.
var _ = flag.String("settings", "", "the capture's settings file, which the stand-in ignores")

type bridgeConsumerRig struct {
	h        *harness
	listener *stream.Listener
	reports  chan claim.TurnOutcomeRequest
	native   net.Conn
	inputs   *json.Decoder
	// holdClean, while it names a channel, keeps each unprompted clean report from the machine
	// until that channel closes, so a case can choose the order its reports reach the daemon in.
	holdClean *atomic.Pointer[chan struct{}]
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
	holdClean := &atomic.Pointer[chan struct{}]{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report claim.TurnOutcomeRequest
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if gate := holdClean.Load(); gate != nil && report.Unprompted && report.Outcome == claim.TurnClean {
			select {
			case <-*gate:
			case <-r.Context().Done():
				t.Errorf("the bridge gave up the held clean report %d before the case released it: %v", report.Sequence, r.Context().Err())
				return
			}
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
	return &bridgeConsumerRig{h: h, listener: listener, reports: reports, native: native, inputs: json.NewDecoder(native), holdClean: holdClean}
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

// watchedTurn opens a turn watch on the bridge's inbox and returns the running turn's id.
func watchedTurn(t *testing.T, inbox string) string {
	t.Helper()
	conn, reader := dialBridgeInbox(t, inbox)
	writeInboxJSON(t, conn, map[string]string{"id": "watch", "kind": "turns"})
	line, err := reader.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Running bool   `json:"running"`
		Turn    string `json:"turn"`
	}
	if err := json.Unmarshal(line, &state); err != nil || !state.Running || state.Turn == "" {
		t.Fatalf("watch turn state %q: %v", line, err)
	}
	return state.Turn
}

// noInboxAnswer fails the case if conn's reader holds an answer within a short wait: a Send with
// no evidence of its own is undecided, and the bridge answers it only at its bound (claudebridge's
// evidence rule), well after any case reads it.
func noInboxAnswer(t *testing.T, conn net.Conn, reader *bufio.Reader) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	line, err := reader.ReadBytes('\n')
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() || len(line) > 0 {
		t.Fatalf("the inbox answered %q, %v; want no answer yet", line, err)
	}
}

// withdrawnOf is the list of withdrawn messages a stop's answer names, quoted, or "no list" where
// it names none.
func withdrawnOf(answer claudebridge.InboxAnswer) string {
	if answer.Withdrawn == nil {
		return "no list"
	}
	return fmt.Sprintf("%q", *answer.Withdrawn)
}

func readInboxAnswer(t *testing.T, reader *bufio.Reader) claudebridge.InboxAnswer {
	t.Helper()
	line, err := reader.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var answer claudebridge.InboxAnswer
	if err := json.Unmarshal(line, &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

// The child stands in only for native Claude Code. Bridge frames go through the real stream
// connection before reaching Machine.Handle; the harness must not invent a late refusal that the
// connection would drop.
//
//nolint:paralleltest // it sets environment variables of the whole process.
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
			seen := consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-1")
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
			if seen.afterTurnEnd == nil {
				t.Fatalf("the refused turn's end left no pending task; original id %s", first)
			}
			kept := *seen.afterTurnEnd
			if kept.ID != first || kept.Task != "consumer task" || !kept.ConfirmedAt.IsZero() {
				t.Fatalf("unrun prompt was not made eligible to resend: %+v; want it unconfirmed under its own id %s", kept, first)
			}
			if kept.ProviderErrorRetries != 0 {
				t.Fatalf("task retry count %d, want 0: the background failure must not charge the unrun task", kept.ProviderErrorRetries)
			}
			t.Log("consumer: task kept under its id, confirmed=false, providerErrorRun live=1 stored=1, taskRetries=0")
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
//
//nolint:paralleltest // it sets environment variables of the whole process.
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
				if kept.ID != first || kept.Task != "consumer task" || !kept.ConfirmedAt.IsZero() || kept.ProviderErrorRetries != 0 {
					t.Fatalf("after busy refusal: pending=%+v, want the task unconfirmed under its own id %s with 0 retries", kept, first)
				}
				t.Log("consumer: before queued Send completes, lateRefusal took the task back unconfirmed, providerErrorRun live=1 stored=1, taskRetries=0")
			}
			r.release(t)
			sendAnswer := readInboxAnswer(t, inboxReader)
			if sendAnswer.ID != "queued-send" || !sendAnswer.OK || sendAnswer.Error != "" {
				t.Fatalf("queued Send answer: %+v, want ok", sendAnswer)
			}
			end := consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-1")
			if c := h.claim(); c.Pending == nil || c.ServingGeneration != 0 {
				t.Fatalf("queued Send completed the unrun prompt: pending=%+v serving=%d, want consumer task still pending", c.Pending, c.ServingGeneration)
			}
			if mid.promptResults != 0 || end.promptResults != 0 {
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
//
//nolint:paralleltest // it sets environment variables of the whole process.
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
	turn := watchedTurn(t, input.Inbox)
	personConn, personReader := dialBridgeInbox(t, input.Inbox)
	writeInboxJSON(t, personConn, claudebridge.InboxDelivery{ID: "next", Message: "dispatch-next", Content: "say next"})
	r.waitLogged(t, "Envoy delivery next waits")
	stopConn, stopReader := dialBridgeInbox(t, input.Inbox)
	writeInboxJSON(t, stopConn, map[string]string{"id": "stop", "kind": "stop", "turn": turn})
	report := testwait.ReceiveWithin(t, helperWait(t), "interrupted background report", "no report for interrupted background turn", r.reports)
	if report.Outcome != claim.TurnClean || !report.Unprompted {
		t.Fatalf("interrupted background report: %+v, want unprompted clean", report)
	}
	if live, stored := h.claim().ProviderErrorRun, h.store.load(h.token).ProviderErrorRun; live != 0 || stored != 0 {
		t.Fatalf("interrupted background turn incremented provider-error run: live=%d stored=%d", live, stored)
	}
	r.release(t)
	seen := consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-1")
	if !seen.lateRefusal || seen.promptResults != 0 {
		t.Fatalf("unrun prompt turn events: %+v, want lateRefusal and no prompt_result", seen)
	}
	stopAnswer := readInboxAnswer(t, stopReader)
	if stopAnswer.ID != "stop" || !stopAnswer.OK || stopAnswer.Outcome != "stopped" || stopAnswer.Withdrawn == nil || !slices.Equal(*stopAnswer.Withdrawn, []string{"dispatch-next"}) {
		t.Fatalf("stop answer: %+v, withdrawing %s, want stopped withdrawing [dispatch-next]", stopAnswer, withdrawnOf(stopAnswer))
	}
	personAnswer := readInboxAnswer(t, personReader)
	if personAnswer.ID != "next" || personAnswer.OK || personAnswer.Code != "withdrawn" {
		t.Fatalf("person delivery answer: %+v, want withdrawn", personAnswer)
	}
	kept := h.pending()
	if kept.ID != first || kept.Task != "consumer task" || kept.ProviderErrorRetries != 0 || h.claim().ServingGeneration != 0 {
		t.Fatalf("unrun prompt after interrupted deferred finish: pending=%+v serving=%d, want it under its own id %s", kept, h.claim().ServingGeneration, first)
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

// Through the real bridge, stream and Machine: the daemon's prompt runs its own step, a queued
// person's Send continues the same turn, and another turn's result (clean, a provider's 529, or
// interrupted under a person's Stop) comes before the Send's own final row. The prompt is never
// refused busy. Its own result ended before the other turn's, so the bridge numbers the turn's
// report first and names that number on the prompt_result, and the newer evidence decides the
// provider-error run: the other turn's 529 keeps the run at 1 after the prompt's clean turn, and
// the other turn's clean result keeps the prompt's own older 529 out of the run, while that task
// is kept to be sent again. A clean prompt is retired once with its phase completion; under the
// Stop the turn ends aborted, with no error object. The other turn's result is judged
// once, unprompted.
//
//nolint:paralleltest // it sets environment variables of the whole process.
func TestClaudeBridgePromptThatRanIsNotRefusedByAQueuedSendsForeignEnd(t *testing.T) {
	for _, tc := range []struct {
		name, own, foreign            string
		foreignOutcome, turnOutcome   string
		foreignStatus, turnStatus     int
		runAfterForeign, runAfterTurn int
		prompt                        string
		promptError, stop, kept       bool
	}{
		{"clean", "", "clean", claim.TurnClean, claim.TurnClean, 0, 0, 0, 0, shimwire.PromptStatusCompleted, false, false, false},
		{"529", "", "529", claim.TurnRefused, claim.TurnClean, 529, 0, 1, 1, shimwire.PromptStatusCompleted, false, false, false},
		{"stop", "", "stop", claim.TurnClean, claim.TurnClean, 0, 0, 0, 0, "aborted", false, true, false},
		{"own_529_foreign_clean", "529", "clean", claim.TurnClean, claim.TurnRefused, 0, 529, 0, 0, "error", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := startBridgeConsumer(t, "LEGION_BRIDGE_CONSUMER_MODE=prompt-ran-foreign-"+tc.foreign, "LEGION_BRIDGE_CONSUMER_OWN="+tc.own)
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
			turn := watchedTurn(t, input.Inbox)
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
			if tc.stop {
				var stopConn net.Conn
				stopConn, stopReader = dialBridgeInbox(t, input.Inbox)
				writeInboxJSON(t, stopConn, map[string]string{"id": "stop", "kind": "stop", "turn": turn})
			}
			report := testwait.ReceiveWithin(t, helperWait(t), "foreign report", "no report for the foreign turn", r.reports)
			if !report.Unprompted || report.Outcome != tc.foreignOutcome || report.HTTPStatus != tc.foreignStatus {
				t.Fatalf("foreign report: %+v", report)
			}
			wantRun(t, h, "after the foreign report", tc.runAfterForeign)
			r.release(t)
			seen := consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-1")
			if seen.lateRefusal || seen.promptResults != 1 || seen.promptStatus != tc.prompt || (seen.promptError != "") != tc.promptError {
				t.Fatalf("the prompt that ran: %+v, want no late refusal and one %s prompt_result (error %v)", seen, tc.prompt, tc.promptError)
			}
			turnReport := testwait.ReceiveWithin(t, helperWait(t), "the prompt's turn report", "no report for the prompt's turn", r.reports)
			if turnReport.Unprompted || turnReport.Outcome != tc.turnOutcome || turnReport.HTTPStatus != tc.turnStatus ||
				turnReport.Sequence >= report.Sequence {
				t.Fatalf("the prompt's turn report: %+v, want prompted %s numbered before the foreign report %d", turnReport, tc.turnOutcome, report.Sequence)
			}
			wantRun(t, h, "after the prompt's turn", tc.runAfterTurn)
			// The Send's own final row, with no echo and no result naming it, is no evidence of a
			// take or of none (claudebridge's evidence rule): a final row after a result naming
			// another input leaves it undecided at once, refused as a held line, and after one naming
			// no input it is not answered before its bound. Under the Stop, the Stop's cancel of the
			// queued Send and its cancelled state withdraw it.
			c, stored := h.claim(), h.store.load(h.token)
			switch {
			case tc.stop:
				stopAnswer := readInboxAnswer(t, stopReader)
				if stopAnswer.ID != "stop" || !stopAnswer.OK || stopAnswer.Outcome != "stopped" || stopAnswer.Withdrawn == nil || !slices.Equal(*stopAnswer.Withdrawn, []string{"dispatch-next"}) {
					t.Fatalf("stop answer: %+v, withdrawing %s, want stopped withdrawing [dispatch-next]; the bridge logged:\n%s", stopAnswer, withdrawnOf(stopAnswer), r.h.logs.String())
				}
				if personAnswer := readInboxAnswer(t, personReader); personAnswer.ID != "next" || personAnswer.OK || personAnswer.Code != "withdrawn" {
					t.Fatalf("person delivery answer: %+v, want withdrawn", personAnswer)
				}
				// Machine retires an aborted turn without certifying the phase assignment as completed.
				if c.Pending != nil || c.ServingGeneration != 7 {
					t.Fatalf("the aborted prompt's task: pending=%+v serving=%d, want retired as ran", c.Pending, c.ServingGeneration)
				}
				if c.CompletedPhase != (PhaseCompletion{}) || stored.CompletedPhase != (PhaseCompletion{}) {
					t.Fatalf("aborted stop certified phase completion: live=%+v stored=%+v, want empty", c.CompletedPhase, stored.CompletedPhase)
				}
			case tc.kept:
				noInboxAnswer(t, personConn, personReader)
				if c.Pending == nil || c.Pending.ProviderErrorRetries != 1 || c.CompletedPhase != (PhaseCompletion{}) {
					t.Fatalf("the failed prompt's task: pending=%+v completion=%+v, want it kept with one send counted and no completion", c.Pending, c.CompletedPhase)
				}
			default:
				if tc.foreign == "529" {
					if personAnswer := readInboxAnswer(t, personReader); personAnswer.ID != "next" || personAnswer.OK || personAnswer.Code != "" || personAnswer.Error == "" {
						t.Fatalf("person delivery answer: %+v, want refused as a held line", personAnswer)
					}
				} else {
					noInboxAnswer(t, personConn, personReader)
				}
				if c.Pending != nil || c.ServingGeneration != 7 {
					t.Fatalf("the prompt that ran was not retired once: pending=%+v serving=%d", c.Pending, c.ServingGeneration)
				}
				if !c.CompletedPhase.Matches(c.Session, 7, "testing", "", 4, c.WorkRevision) ||
					!stored.CompletedPhase.Matches(stored.Session, 7, "testing", "", 4, stored.WorkRevision) {
					t.Fatalf("completed prompt did not record phase completion: live=%+v stored=%+v (session=%q rev=%d)",
						c.CompletedPhase, stored.CompletedPhase, c.Session, c.WorkRevision)
				}
			}
			quietReports(t, r, tc.runAfterTurn)
			h.wantBudgets(Budgets{})
		})
	}
}

// Through the real bridge, stream and Machine, in a turn no prompt of the daemon's started: a
// person's Send runs its own clean step, and another turn's provider failure comes either after
// that step ended (while a queued Send waits for its own final row) or before it. The bridge
// numbers the Send's turn report by when its own result ended, so the newer evidence decides the
// run: a clean step that ended before the failure leaves the run at 1, and one that ended after it
// ends the run. The failure is judged once, and no prompt_result is invented.
//
//nolint:paralleltest // it sets environment variables of the whole process.
func TestClaudeBridgeSendOnlyTurnIsOrderedByItsOwnResult(t *testing.T) {
	for _, tc := range []struct {
		name, mode        string
		ownFirst          bool
		runAfterOwnReport int
	}{
		{"own_clean_before_the_foreign_529", "send-ran-foreign-529", true, 1},
		{"own_clean_after_the_foreign_529", "", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := []string{"LEGION_BRIDGE_CONSUMER_BOOT_INBOX=1", "LEGION_BRIDGE_CONSUMER_MODE=" + tc.mode}
			if !tc.ownFirst {
				env = append(env, "LEGION_BRIDGE_CONSUMER_OWN=runs")
			}
			r := startBridgeConsumer(t, env...)
			h := r.h
			session := h.claim().Session
			var boot bridgeConsumerInput
			if err := r.inputs.Decode(&boot); err != nil || boot.Inbox == "" {
				t.Fatalf("the child named no inbox: %+v, %v", boot, err)
			}
			r.waitLogged(t, "initialize control response: success")
			firstConn, firstReader := dialBridgeInbox(t, boot.Inbox)
			writeInboxJSON(t, firstConn, claudebridge.InboxDelivery{ID: "first", Message: "dispatch-first", Content: "say first"})
			var first bridgeConsumerInput
			if err := r.inputs.Decode(&first); err != nil {
				t.Fatal(err)
			}
			event := testwait.ReceiveWithin(t, helperWait(t), "the Send's turn start", "no turn start", r.listener.Events())
			start, ok := event.(stream.TurnStart)
			if !ok {
				t.Fatalf("first consumer event %T, want stream.TurnStart", event)
			}
			h.mustQuiet(StreamTurnStart{Claim: start.Claim, DeliveryID: start.DeliveryID})
			var nextReader *bufio.Reader
			if tc.ownFirst {
				var nextConn net.Conn
				nextConn, nextReader = dialBridgeInbox(t, boot.Inbox)
				writeInboxJSON(t, nextConn, claudebridge.InboxDelivery{ID: "next", Message: "dispatch-next", Content: "say next"})
				r.waitLogged(t, "Envoy delivery next waits")
				r.release(t)
				var next bridgeConsumerInput
				if err := r.inputs.Decode(&next); err != nil {
					t.Fatal(err)
				}
			}
			foreign := testwait.ReceiveWithin(t, helperWait(t), "the foreign 529 report", "no report for the foreign turn", r.reports)
			if !foreign.Unprompted || foreign.Outcome != claim.TurnRefused || foreign.HTTPStatus != 529 {
				t.Fatalf("foreign report: %+v", foreign)
			}
			wantRun(t, h, "after the foreign report", 1)
			r.release(t)
			seen := consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-1")
			if seen.lateRefusal || seen.promptResults != 0 {
				t.Fatalf("the Send-only turn's events: %+v, want no prompt disposition", seen)
			}
			own := testwait.ReceiveWithin(t, helperWait(t), "the Send's turn report", "no report for the Send's turn", r.reports)
			if !own.Unprompted || own.Outcome != claim.TurnClean || own.HTTPStatus != 0 || (own.Sequence < foreign.Sequence) != tc.ownFirst {
				t.Fatalf("the Send's turn report: %+v, want unprompted clean numbered before the foreign report %d: %v", own, foreign.Sequence, tc.ownFirst)
			}
			wantRun(t, h, "after the Send's turn report", tc.runAfterOwnReport)
			if answer := readInboxAnswer(t, firstReader); answer.ID != "first" || !answer.OK {
				t.Fatalf("the first Send's answer: %+v, want taken", answer)
			}
			if nextReader != nil {
				// Its own final row after a result naming another input leaves it undecided at
				// once, refused as a held line (claudebridge's evidence rule).
				if answer := readInboxAnswer(t, nextReader); answer.ID != "next" || answer.OK || answer.Error == "" {
					t.Fatalf("the queued Send's answer: %+v, want refused as a held line", answer)
				}
			}
			if c := h.claim(); c.Pending != nil || c.Session != session || c.CompletedPhase != (PhaseCompletion{}) {
				t.Fatalf("after the Send-only turn: pending=%+v session=%q completion=%+v", c.Pending, c.Session, c.CompletedPhase)
			}
			quietReports(t, r, tc.runAfterOwnReport)
			h.wantBudgets(Budgets{})
		})
	}
}

// Through the real bridge, stream and Machine: the daemon's prompt runs clean, another turn's 529
// reaches the queued Send's step, which reserves a report number for the prompt's turn, and the
// Send's own clean result then ends after that 529, so the reservation goes unused. The turn
// reports under the next number after the 529's and ends the run, the prompt retires once, and the
// next turn's report, after the unused number, is judged in order.
//
//nolint:paralleltest // it sets environment variables of the whole process.
func TestClaudeBridgeAnUnusedReservationLeavesTheReportsInOrder(t *testing.T) {
	r := startBridgeConsumer(t, "LEGION_BRIDGE_CONSUMER_MODE=prompt-ran-foreign-529-runs")
	h := r.h
	h.must(RequestDeliver{Claim: h.token, Task: "consumer task", Phase: "testing", Generation: 7,
		Entry: 4, PhaseAssignment: true, PhaseAssignmentEntry: 4})
	var input bridgeConsumerInput
	if err := r.inputs.Decode(&input); err != nil || input.Inbox == "" {
		t.Fatalf("first native input: %+v, %v", input, err)
	}
	nextConn, nextReader := dialBridgeInbox(t, input.Inbox)
	writeInboxJSON(t, nextConn, claudebridge.InboxDelivery{ID: "next", Message: "dispatch-next", Content: "say next"})
	r.waitLogged(t, "Envoy delivery next waits")
	r.release(t)
	var queued bridgeConsumerInput
	if err := r.inputs.Decode(&queued); err != nil {
		t.Fatal(err)
	}
	foreign := testwait.ReceiveWithin(t, helperWait(t), "the foreign 529 report", "no report for the foreign turn", r.reports)
	if !foreign.Unprompted || foreign.Outcome != claim.TurnRefused || foreign.HTTPStatus != 529 || foreign.Sequence != 2 {
		t.Fatalf("foreign report: %+v, want refused 529 at sequence 2 after the prompt's reservation", foreign)
	}
	wantRun(t, h, "after the foreign report", 1)
	r.release(t)
	seen := consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-1")
	if seen.lateRefusal || seen.promptResults != 1 || seen.promptStatus != shimwire.PromptStatusCompleted || seen.promptError != "" {
		t.Fatalf("the prompt that ran: %+v, want one completed prompt_result", seen)
	}
	turnReport := testwait.ReceiveWithin(t, helperWait(t), "the prompt's turn report", "no report for the prompt's turn", r.reports)
	if turnReport.Unprompted || turnReport.Outcome != claim.TurnClean || turnReport.Sequence != 3 {
		t.Fatalf("the prompt's turn report: %+v, want prompted clean at sequence 3", turnReport)
	}
	wantRun(t, h, "after the prompt's turn", 0)
	if answer := readInboxAnswer(t, nextReader); answer.ID != "next" || !answer.OK {
		t.Fatalf("the queued Send's answer: %+v, want taken", answer)
	}
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 || !c.CompletedPhase.Matches(c.Session, 7, "testing", "", 4, c.WorkRevision) {
		t.Fatalf("the prompt that ran: pending=%+v serving=%d completion=%+v, want retired once with its phase completion", c.Pending, c.ServingGeneration, c.CompletedPhase)
	}
	thirdConn, thirdReader := dialBridgeInbox(t, input.Inbox)
	writeInboxJSON(t, thirdConn, claudebridge.InboxDelivery{ID: "third", Message: "dispatch-third", Content: "say third"})
	var third bridgeConsumerInput
	if err := r.inputs.Decode(&third); err != nil {
		t.Fatal(err)
	}
	r.release(t)
	consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-2")
	thirdReport := testwait.ReceiveWithin(t, helperWait(t), "the third turn's report", "no report for the third turn", r.reports)
	if !thirdReport.Unprompted || thirdReport.Outcome != claim.TurnClean || thirdReport.Sequence != 4 {
		t.Fatalf("the third turn's report: %+v, want unprompted clean at sequence 4", thirdReport)
	}
	wantRun(t, h, "after the third turn", 0)
	if answer := readInboxAnswer(t, thirdReader); answer.ID != "third" || !answer.OK {
		t.Fatalf("the third Send's answer: %+v, want taken", answer)
	}
	quietReports(t, r, 0)
	h.wantBudgets(Budgets{})
}

// Through the real bridge, stream and Machine, the other arrival order of own_529_foreign_clean:
// the prompt's own 529 ended before another turn's clean result, and the prompt's error result
// and its turn report reach the daemon before that clean report, which the rig holds. The error
// counts (run 1) until the newer clean report arrives and ends the run, and the task is kept with
// one send counted.
//
//nolint:paralleltest // it sets environment variables of the whole process.
func TestClaudeBridgeAnOlderPromptErrorCountsUntilTheNewerCleanReportArrives(t *testing.T) {
	r := startBridgeConsumer(t, "LEGION_BRIDGE_CONSUMER_MODE=prompt-ran-foreign-clean", "LEGION_BRIDGE_CONSUMER_OWN=529")
	gate := make(chan struct{})
	releaseClean := sync.OnceFunc(func() { close(gate) })
	// The server's close waits for the held handler, so a case that fails first still lets it go.
	t.Cleanup(releaseClean)
	r.holdClean.Store(&gate)
	h := r.h
	h.must(RequestDeliver{Claim: h.token, Task: "consumer task", Phase: "testing", Generation: 7,
		Entry: 4, PhaseAssignment: true, PhaseAssignmentEntry: 4})
	var input bridgeConsumerInput
	if err := r.inputs.Decode(&input); err != nil || input.Inbox == "" {
		t.Fatalf("first native input: %+v, %v", input, err)
	}
	personConn, personReader := dialBridgeInbox(t, input.Inbox)
	writeInboxJSON(t, personConn, claudebridge.InboxDelivery{ID: "next", Message: "dispatch-next", Content: "say next"})
	r.waitLogged(t, "Envoy delivery next waits")
	r.release(t)
	var queued bridgeConsumerInput
	if err := r.inputs.Decode(&queued); err != nil {
		t.Fatal(err)
	}
	r.release(t)
	seen := consumeBridgeConsumerUntil(t, h, r.listener, "consumer-boundary-1")
	if seen.lateRefusal || seen.promptResults != 1 || seen.promptStatus != "error" || seen.promptError == "" {
		t.Fatalf("the prompt that ran: %+v, want one error prompt_result", seen)
	}
	wantRun(t, h, "after the prompt's error result", 1)
	turnReport := testwait.ReceiveWithin(t, helperWait(t), "the prompt's turn report", "no report for the prompt's turn", r.reports)
	if turnReport.Unprompted || turnReport.Outcome != claim.TurnRefused || turnReport.HTTPStatus != 529 || turnReport.Sequence != 1 {
		t.Fatalf("the prompt's turn report: %+v, want prompted refused 529 at sequence 1", turnReport)
	}
	wantRun(t, h, "after the prompt's turn report", 1)
	releaseClean()
	foreign := testwait.ReceiveWithin(t, helperWait(t), "the held clean report", "no report for the foreign turn", r.reports)
	if !foreign.Unprompted || foreign.Outcome != claim.TurnClean || foreign.Sequence != 2 {
		t.Fatalf("the held clean report: %+v, want unprompted clean at sequence 2", foreign)
	}
	wantRun(t, h, "after the newer clean report", 0)
	// Its own final row after a result naming no input is no evidence: undecided, and not answered
	// before its bound (claudebridge's evidence rule).
	noInboxAnswer(t, personConn, personReader)
	if c := h.claim(); c.Pending == nil || c.Pending.ProviderErrorRetries != 1 || c.CompletedPhase != (PhaseCompletion{}) {
		t.Fatalf("the failed prompt's task: pending=%+v completion=%+v, want it kept with one send counted", c.Pending, c.CompletedPhase)
	}
	quietReports(t, r, 0)
	h.wantBudgets(Budgets{})
}

// wantRun fails the case unless the claim's provider-error run is want, live and stored.
func wantRun(t *testing.T, h *harness, when string, want int) {
	t.Helper()
	if live, stored := h.claim().ProviderErrorRun, h.store.load(h.token).ProviderErrorRun; live != want || stored != want {
		t.Fatalf("%s: provider-error run live=%d stored=%d, want %d", when, live, stored, want)
	}
}

// quietReports waits one second after the last report a case expects and fails it if another
// report comes or the run moves in that time.
func quietReports(t *testing.T, r *bridgeConsumerRig, run int) {
	t.Helper()
	select {
	case extra := <-r.reports:
		t.Fatalf("a report after the last one expected: %+v", extra)
	case <-time.After(time.Second):
	}
	wantRun(t, r.h, "after a quiet second", run)
}

type consumerSeen struct {
	lateRefusal   bool
	promptResults int
	promptStatus  string
	promptError   string
	// afterTurnEnd is the claim's pending delivery as the Machine left it once it handled the
	// newest turn end, nil where it left none. The Machine sends a task it keeps as it handles that
	// end, and the bridge's start of that send can reach the stream before the boundary does.
	afterTurnEnd *Delivery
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
			seen.afterTurnEnd = nil
			if p := h.claim().Pending; p != nil {
				kept := *p
				seen.afterTurnEnd = &kept
			}
		case stream.PromptResult:
			seen.promptResults++
			seen.promptStatus, seen.promptError = ev.Status, ev.Error
			h.mustQuiet(StreamPromptResult{Claim: ev.Claim, DeliveryID: ev.DeliveryID, AgentInvoked: ev.AgentInvoked,
				Status: ev.Status, Error: ev.Error, Retryable: ev.Retryable, HTTPStatus: ev.HTTPStatus,
				Provider: ev.Provider, Model: ev.Model, Code: ev.Code, Outcome: ev.Outcome, TurnSequence: ev.TurnSequence})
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
	t.Parallel()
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
	// A turn a person's Send starts has no native input before it to carry the inbox, so the
	// child names it first.
	if os.Getenv("LEGION_BRIDGE_CONSUMER_BOOT_INBOX") == "1" {
		if err := trace.Encode(bridgeConsumerInput{Inbox: os.Getenv(claudebridge.InboxVariable)}); err != nil {
			return err
		}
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
		case strings.Contains(mode, "-ran-foreign-"):
			if turn == 1 {
				if !waitGate() {
					return nil
				}
				if err := lifecycle("started"); err != nil {
					return err
				}
				ownResult := map[string]any{"type": "result", "subtype": "success", "num_turns": 1, "user_message_uuids": []string{input.UUID}}
				if own == "529" {
					ownResult = map[string]any{"type": "result", "subtype": "success", "is_error": true, "num_turns": 1,
						"terminal_reason": "api_error", "api_error_status": 529, "errors": []string{"own-provider-failure"},
						"user_message_uuids": []string{input.UUID}}
				}
				for _, line := range []map[string]any{
					{"type": "system", "subtype": "init", "session_id": "consumer", "user_message_uuids": []string{input.UUID}},
					{"type": "user", "isReplay": true, "uuid": input.UUID, "message": input.Message},
					ownResult,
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
			if turn > 2 {
				if !waitGate() {
					return nil
				}
				if err := runClean(fmt.Sprintf("consumer-boundary-%d", turn-1)); err != nil {
					return err
				}
				continue
			}
			if err := out.Encode(map[string]any{"type": "system", "subtype": "init", "session_id": "consumer"}); err != nil {
				return err
			}
			foreign := map[string]any{"type": "result", "subtype": "success", "num_turns": 1,
				"origin": map[string]any{"kind": "task-notification"}}
			_, kind, _ := strings.Cut(mode, "-ran-foreign-")
			kind, ownRuns := strings.CutSuffix(kind, "-runs")
			switch kind {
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
			if ownRuns {
				if err := runClean("consumer-boundary-1"); err != nil {
					return err
				}
				continue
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
