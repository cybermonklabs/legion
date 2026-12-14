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
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const bridgeConsumerChild = "LEGION_BRIDGE_CONSUMER_CHILD"

// The child stands in only for native Claude Code. Bridge frames go through the real stream
// connection before reaching Machine.Handle; the harness must not invent a late refusal that the
// connection would drop.
func TestClaudeBridgeBackgroundFailureIsJudgedOnce(t *testing.T) {
	for _, own := range []string{"completed", "cancelled", "discarded", "refused", "runs"} {
		t.Run(own, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			generation := h.generation()
			ctx, cancel := context.WithCancel(h.ctx)
			defer cancel()
			dir, err := os.MkdirTemp(os.TempDir(), "lc")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			t.Setenv("TMPDIR", dir)
			boot := filepath.Join(dir, "boot")
			if err := os.WriteFile(boot, []byte("consumer-test-boot"), 0o600); err != nil {
				t.Fatal(err)
			}
			reports := make(chan claim.TurnOutcomeRequest, 4)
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
			defer api.Close()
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
			defer peer.Close()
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
			defer gate.Close()
			if err := gate.SetDeadline(time.Now().Add(helperWait(t))); err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := claudebridge.Run(ctx, claudebridge.Config{
					Argv:      []string{exe, "-test.run=^TestClaudeBridgeConsumerNative$"},
					Env:       append(os.Environ(), bridgeConsumerChild+"=1", "LEGION_BRIDGE_CONSUMER_GATE="+gate.Addr().String(), "LEGION_BRIDGE_CONSUMER_OWN="+own, "CLAUDE_CONFIG_DIR="+dir),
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
			defer native.Close()
			if err := native.SetDeadline(time.Now().Add(helperWait(t))); err != nil {
				t.Fatal(err)
			}
			inputs := json.NewDecoder(native)
			h.must(RequestDeliver{Claim: h.token, Task: "consumer task", Generation: 7})
			first := h.pending().ID
			var input bridgeConsumerInput
			if err := inputs.Decode(&input); err != nil {
				t.Fatal(err)
			}
			if input.UUID == "" {
				t.Fatal("the bridge wrote the prompt with no native UUID")
			}
			report := testwait.ReceiveWithin(t, helperWait(t), "background report", "no report reached the consumer", reports)
			if report.Outcome != claim.TurnRefused || report.HTTPStatus != 529 || !report.Unprompted {
				t.Fatalf("background report: %+v", report)
			}
			if live, stored := h.claim().ProviderErrorRun, h.store.load(h.token).ProviderErrorRun; live != 1 || stored != 1 {
				t.Fatalf("after background report: provider-error run live=%d stored=%d, want 1", live, stored)
			}
			t.Log("consumer: background report handled, providerErrorRun live=1 stored=1")
			if _, err := native.Write([]byte{1}); err != nil {
				t.Fatal(err)
			}
			consumeBridgeConsumerTurn(t, h, listener, 1)
			if own == "runs" {
				testwait.ReceiveWithin(t, helperWait(t), "clean report", "no clean report reached the consumer", reports)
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
			if err := inputs.Decode(&resend); err != nil {
				t.Fatalf("the eligible task was not actually resent: %v", err)
			}
			if !strings.Contains(string(resend.Message), "consumer task") || resend.UUID == input.UUID {
				t.Fatalf("resent native input: %+v", resend)
			}
			if _, err := native.Write([]byte{1}); err != nil {
				t.Fatal(err)
			}
			consumeBridgeConsumerTurn(t, h, listener, 2)
			testwait.ReceiveWithin(t, helperWait(t), "resent prompt report", "no report for the resent task", reports)
			if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 || c.ProviderErrorRun != 0 {
				t.Fatalf("resent task did not complete cleanly: pending=%+v serving=%d provider-error run=%d", c.Pending, c.ServingGeneration, c.ProviderErrorRun)
			}
			h.wantBudgets(Budgets{})
			t.Log("consumer: resent task completed, pending=nil, serving=7, providerErrorRun=0, budgets uncharged")
		})
	}
}

func consumeBridgeConsumerTurn(t *testing.T, h *harness, listener *stream.Listener, turn int) {
	t.Helper()
	for {
		event := testwait.ReceiveWithin(t, helperWait(t), "bridge consumer event", "no frame completed the turn", listener.Events())
		t.Logf("stream turn %d: %T", turn, event)
		switch ev := event.(type) {
		case stream.TurnStart:
			h.mustQuiet(StreamTurnStart{Claim: ev.Claim, DeliveryID: ev.DeliveryID})
		case stream.TurnEnd:
			h.mustQuiet(StreamTurnEnd{Claim: ev.Claim})
		case stream.PromptResult:
			h.mustQuiet(StreamPromptResult{Claim: ev.Claim, DeliveryID: ev.DeliveryID, AgentInvoked: ev.AgentInvoked,
				Status: ev.Status, Error: ev.Error, Retryable: ev.Retryable, HTTPStatus: ev.HTTPStatus,
				Provider: ev.Provider, Model: ev.Model, Code: ev.Code, Outcome: ev.Outcome})
		case stream.LateRefusal:
			h.mustQuiet(StreamLateRefusal{Claim: ev.Claim, DeliveryID: ev.DeliveryID, Error: ev.Error,
				Outcome: ev.Outcome, Replayed: ev.Replayed, ConnSequence: ev.ConnSequence})
		case stream.ToolStep:
			if ev.Tool != fmt.Sprintf("consumer-boundary-%d", turn) {
				t.Fatalf("unexpected tool step: %+v", ev)
			}
			return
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
		if err := trace.Encode(input); err != nil {
			return err
		}
		lifecycle := func(state string) error {
			return out.Encode(map[string]any{"type": "command_lifecycle", "command_uuid": input.UUID, "state": state})
		}
		if err := lifecycle("queued"); err != nil {
			return err
		}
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
		if _, err := io.ReadFull(gate, make([]byte, 1)); err != nil {
			return nil
		}
		if turn > 1 || os.Getenv("LEGION_BRIDGE_CONSUMER_OWN") == "runs" {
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
		} else if err := lifecycle(os.Getenv("LEGION_BRIDGE_CONSUMER_OWN")); err != nil {
			return err
		}
		// A stream event after the native end is a FIFO barrier, unlike a marker on the gate:
		// writing the gate says nothing about whether the bridge has read its stdout yet.
		if err := out.Encode(map[string]any{"type": "assistant", "message": map[string]any{"content": []map[string]string{{
			"type": "tool_use", "name": fmt.Sprintf("consumer-boundary-%d", turn)}}}}); err != nil {
			return err
		}
	}
	return rows.Err()
}
