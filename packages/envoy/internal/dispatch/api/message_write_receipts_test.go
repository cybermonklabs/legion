package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type writeReceiptWorld struct {
	handler  http.Handler
	database *store.Store
	server   *server
	message  model.Message
	listener atomic.Int32 // 0 gone, 1 live, 2 unresponsive, 3 unavailable
}

func newWriteReceiptWorld(t *testing.T) *writeReceiptWorld {
	t.Helper()
	world := &writeReceiptWorld{}
	world.listener.Store(1)
	live := true
	sent := []map[string]any{}
	base := sessionListenerHandler(t, &live, &sent)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1" {
			switch world.listener.Load() {
			case 0:
				w.WriteHeader(http.StatusNotFound)
				return
			case 2:
				WriteJSON(w, http.StatusOK, map[string]any{"session_id": "s1", "state": "unresponsive"})
				return
			case 3:
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		base(w, r)
	}))
	t.Cleanup(listener.Close)
	world.handler, world.database, _, world.server = newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	created := postAgentMessage(t, world.handler, "s1", map[string]any{"body": "/unknown-command", "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create direct Send: %d %s", created.Code, created.Body.String())
	}
	world.message = decodeBody[model.Message](t, created)
	return world
}

func (world *writeReceiptWorld) accept(t *testing.T, receipt string) model.MessageDelivery {
	t.Helper()
	path := fmt.Sprintf("/api/v1/messages/%s/deliveries/1/accept", world.message.ID)
	if receipt != "" {
		path += "?write_receipt=" + receipt
	}
	response := bearerRequest(t, world.handler, http.MethodPost, path, map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if response.Code != http.StatusOK {
		t.Fatalf("accept %s: %d %s", receipt, response.Code, response.Body.String())
	}
	return decodeBody[model.MessageDelivery](t, response)
}

func (world *writeReceiptWorld) due(t *testing.T) dueWriteReceipt {
	t.Helper()
	var due time.Time
	if err := world.database.Pool.QueryRow(t.Context(), `update message_deliveries
		set write_receipt_due_at = now() - interval '1 second' where message_id = $1
		returning write_receipt_due_at`, world.message.ID).Scan(&due); err != nil {
		t.Fatal(err)
	}
	return dueWriteReceipt{message: world.message.ID, attempt: 1, session: "s1", due: due}
}

func (world *writeReceiptWorld) read(t *testing.T) model.MessageDelivery {
	t.Helper()
	return readMessageDelivery(t, world.database, world.message.ID, 1)
}

func TestWriteReceiptDeadlineFindsAGoneSessionWithoutAnyHostOrSendSweep(t *testing.T) {
	world := newWriteReceiptWorld(t)
	world.server.deps.DeliveryGoneHorizon = 20 * time.Millisecond
	accepted := world.accept(t, "required")
	if deref(accepted.WriteReceipt) != "pending" || accepted.WrittenAt != nil {
		t.Fatalf("reservation = %+v", accepted)
	}
	world.listener.Store(0)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan struct{})
	go func() { defer close(stopped); world.server.runWriteReceipts(ctx, nil) }()
	testwait.Eventually(t, "the independent persisted deadline to mark the Send unconfirmed", func() bool {
		return deref(world.read(t).WriteReceipt) == "unconfirmed"
	})
	cancel()
	testwait.Receive(t, "the receipt worker to stop", stopped)
	if got := world.read(t); got.State != "failed" || deref(got.Error) != unconfirmedWriteError || got.ReplyID != nil {
		t.Fatalf("outcome = %+v", got)
	}
	read := bearerRequest(t, world.handler, http.MethodGet, "/api/v1/messages/"+world.message.ID+"?session=s1", nil)
	if read.Code != http.StatusOK {
		t.Fatalf("consumer read: %d %s", read.Code, read.Body.String())
	}
	if got := decodeBody[messageRead](t, read).Message.Deliveries[0]; deref(got.WriteReceipt) != "unconfirmed" || got.State != "failed" {
		t.Fatalf("consumer outcome = %+v", got)
	}
}

func TestWriteReceiptKeepsALongLiveOrUnresponsiveTurnAndAnUnansweredLookup(t *testing.T) {
	for _, state := range []int32{1, 2, 3} {
		t.Run(fmt.Sprint(state), func(t *testing.T) {
			world := newWriteReceiptWorld(t)
			world.accept(t, "required")
			world.due(t)
			world.listener.Store(state)
			next, err := world.server.writeReceiptPass(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if next.IsZero() || deref(world.read(t).WriteReceipt) != "pending" {
				t.Fatalf("session state %d lost its unresolved Send: %+v, next %v", state, world.read(t), next)
			}
		})
	}
}

func TestWriteReceiptLateNativeEvidenceCorrectsExpiryAndIsIdempotent(t *testing.T) {
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	row := world.due(t)
	if err := world.server.reconcileWriteReceipt(t.Context(), row, true); err != nil {
		t.Fatal(err)
	}
	if got := world.read(t); deref(got.WriteReceipt) != "unconfirmed" {
		t.Fatalf("before resume = %+v", got)
	}
	world.accept(t, "recover")
	written := world.accept(t, "written")
	if deref(written.WriteReceipt) != "written" || written.WrittenAt == nil || written.State != "sent" || written.Error != nil {
		t.Fatalf("late native write = %+v", written)
	}
	again := world.accept(t, "written")
	if !again.WrittenAt.Equal(*written.WrittenAt) {
		t.Fatalf("duplicate receipt moved native write time: %+v", again)
	}
	if err := world.server.reconcileWriteReceipt(t.Context(), row, true); err != nil {
		t.Fatal(err)
	}
	if got := world.read(t); deref(got.WriteReceipt) != "written" || got.State != "sent" {
		t.Fatalf("stale expiry overwrote native evidence: %+v", got)
	}
}

func TestWriteReceiptLegacyAcceptNeverBecomesNewlyMissing(t *testing.T) {
	world := newWriteReceiptWorld(t)
	world.accept(t, "")
	world.listener.Store(0)
	next, err := world.server.writeReceiptPass(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := world.read(t); got.WriteReceipt != nil || got.State != "sent" || !next.IsZero() {
		t.Fatalf("legacy accept changed: %+v, next %v", got, next)
	}
	world.accept(t, "recover")
	if got := world.read(t); got.WriteReceipt != nil {
		t.Fatalf("recovery upgraded a legacy accept: %+v", got)
	}
}

func TestWriteReceiptRacesReplyAndExpiryWithoutReplacingTheStoredReply(t *testing.T) {
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	row := world.due(t)
	var wg sync.WaitGroup
	errors := make(chan error, 1)
	wg.Add(1)
	go func() { defer wg.Done(); errors <- world.server.reconcileWriteReceipt(context.Background(), row, true) }()
	reply := replyTo(t, world.handler, world.message.ID, "This command was refused.")
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply: %d %s", reply.Code, reply.Body.String())
	}
	wg.Wait()
	if err := <-errors; err != nil {
		t.Fatal(err)
	}
	world.accept(t, "written")
	if got := world.read(t); got.ReplyID == nil || got.State != "sent" || got.Error != nil {
		t.Fatalf("stored reply lost: %+v", got)
	}
}

func TestWriteReceiptRecoveryCannotSpendAPreviouslyHandledButUnacceptedFrame(t *testing.T) {
	world := newWriteReceiptWorld(t)
	response := bearerRequest(t, world.handler, http.MethodPost,
		fmt.Sprintf("/api/v1/messages/%s/deliveries/1/accept?write_receipt=recover", world.message.ID),
		map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}})
	if response.Code != http.StatusConflict || world.read(t).AcceptedAt != nil {
		t.Fatalf("unaccepted recovery = %d %s", response.Code, response.Body.String())
	}
}

func TestWriteReceiptAStoredErrorReplyIsNotAnExpiryAndSurvivesNativeEvidence(t *testing.T) {
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	row := world.due(t)
	response := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/messages/"+world.message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "error": "The host refused this input.",
	})
	if response.Code != http.StatusOK {
		t.Fatalf("refusal: %d %s", response.Code, response.Body.String())
	}
	if err := world.server.reconcileWriteReceipt(t.Context(), row, true); err != nil {
		t.Fatal(err)
	}
	world.accept(t, "written")
	if got := world.read(t); got.State != "failed" || deref(got.Error) != "The host refused this input." || deref(got.WriteReceipt) == "unconfirmed" {
		t.Fatalf("host refusal was replaced: %+v", got)
	}
}

func TestWriteReceiptRecoveryKeepsAStoredReplyOrHostErrorAuthoritative(t *testing.T) {
	for _, outcome := range []map[string]any{{"body": "The session's durable refusal."}, {"error": "The host refused this input."}} {
		t.Run(fmt.Sprint(outcome), func(t *testing.T) {
			world := newWriteReceiptWorld(t)
			world.accept(t, "required")
			outcome["actor"] = map[string]any{"kind": "session", "id": "s1"}
			outcome["attempt"] = 1
			posted := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/messages/"+world.message.ID+"/reply", outcome)
			if posted.Code != http.StatusCreated && posted.Code != http.StatusOK {
				t.Fatalf("store outcome: %d %s", posted.Code, posted.Body.String())
			}
			path := fmt.Sprintf("/api/v1/messages/%s/deliveries/1/accept?write_receipt=recover", world.message.ID)
			response := bearerRequest(t, world.handler, http.MethodPost, path, map[string]any{
				"actor": map[string]any{"kind": "session", "id": "s1"},
			})
			if response.Code != http.StatusOK {
				t.Fatalf("recover outcome: %d %s", response.Code, response.Body.String())
			}
			if got := decodeBody[acceptedDelivery](t, response); !got.Answered {
				t.Fatalf("stored outcome authorized a second host turn: %+v", got)
			}
		})
	}
}

func TestCodexSlashProcessDeathExpiresAndRecoversItsRefusal(t *testing.T) {
	world := newWriteReceiptWorld(t)
	world.server.deps.DeliveryGoneHorizon = 20 * time.Millisecond
	var hold atomic.Bool
	hold.Store(true)
	posting := make(chan struct{}, 1)
	releaseHeld := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseHeld) })
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/messages/"+world.message.ID+"/reply" && hold.Load() {
			select {
			case posting <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-releaseHeld:
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		world.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)
	t.Cleanup(release)
	driver, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "claude-envoy", "tests", "codex-slash-process-death.ts"))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "turns.json")
	var output bytes.Buffer
	child := exec.CommandContext(t.Context(), "bun", driver, proxy.URL, world.message.ID, file, "start")
	child.Env = append(os.Environ(), "TEST_DISPATCH_TOKEN=agent-token")
	child.Stdout, child.Stderr = &output, &output
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill() })
	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()
	ready := make(chan error, 1)
	go func() {
		select {
		case <-posting:
			ready <- nil
		case err := <-exited:
			ready <- fmt.Errorf("Codex router exited before its refusal post: %v", err)
		case <-t.Context().Done():
			ready <- t.Context().Err()
		}
	}()
	if err := testwait.Receive(t, "the real Codex slash prepare branch to post its refusal", ready); err != nil {
		t.Fatalf("%v\n%s", err, output.String())
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the Codex router process to die", exited); err == nil {
		t.Fatal("the process survived SIGKILL")
	}
	release()
	if got := world.read(t); got.ReplyID != nil || deref(got.WriteReceipt) != "pending" {
		t.Fatalf("the killed refusal committed: %+v\n%s", got, output.String())
	}
	world.listener.Store(0)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan struct{})
	go func() { defer close(stopped); world.server.runWriteReceipts(ctx, nil) }()
	testwait.Eventually(t, "Dispatch itself to expire the killed Codex refusal", func() bool {
		return deref(world.read(t).WriteReceipt) == "unconfirmed"
	})
	cancel()
	testwait.Receive(t, "the Codex receipt deadline worker to stop", stopped)
	hold.Store(false)
	world.listener.Store(1)
	resume := exec.CommandContext(t.Context(), "bun", driver, proxy.URL, world.message.ID, file, "recover")
	resume.Env = child.Env
	if result, err := resume.CombinedOutput(); err != nil {
		t.Fatalf("resume real Codex router: %v\n%s", err, result)
	}
	got := world.read(t)
	if got.ReplyID == nil || got.State != "sent" {
		t.Fatalf("resumed Codex did not store its missing refusal: %+v", got)
	}
	var body string
	if err := world.database.Pool.QueryRow(t.Context(), `select body from messages where id = $1`, *got.ReplyID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if body == "" {
		t.Fatal("the resumed Codex refusal had no stored body")
	}
	again := exec.CommandContext(t.Context(), "bun", driver, proxy.URL, world.message.ID, file, "recover")
	again.Env = child.Env
	if result, err := again.CombinedOutput(); err != nil {
		t.Fatalf("second resume: %v\n%s", err, result)
	}
	var replies int
	if err := world.database.Pool.QueryRow(t.Context(), `select count(*) from messages where in_reply_to = $1`, world.message.ID).Scan(&replies); err != nil {
		t.Fatal(err)
	}
	if replies != 1 {
		t.Fatalf("Codex recovery posted %d refusals, want one", replies)
	}
}
