package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	testcleanup.Add(t, listener.Close)
	world.handler, world.database, _, world.server = newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	created := postAgentMessage(t, world.handler, "s1", map[string]any{"body": "/unknown-command", "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create direct Send: %d %s", created.Code, created.Body.String())
	}
	world.message = decodeBody[model.Message](t, created)
	world.message.Deliveries[0] = relayUntilSettled(t, world.server, world.database, world.message.ID, 1)
	return world
}

// relayUntilSettled runs a relay-only outbox beside served until attempt of the message messageID has
// settled, and stops it: a create or a Retry commits its delivery intent and sends nothing
// itself. The world then runs no outbox, so no event it compares is published behind it.
func relayUntilSettled(t *testing.T, served *server, database *store.Store, messageID string, attempt int) model.MessageDelivery {
	t.Helper()
	requireRelay(t, served)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: database, Broker: events.NewBroker(), Listen: database.Pool.Listener,
			Intents: served.background().RelayIntent, Clock: clocktest.New(time.Now()),
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	return testwait.Until(t, fmt.Sprintf("the relay to settle attempt %d of %s", attempt, messageID), func() (model.MessageDelivery, bool) {
		delivery := readMessageDelivery(t, database, messageID, attempt)
		return delivery, delivery.State != model.DeliveryStatePending
	})
}

func (world *writeReceiptWorld) accept(t *testing.T, receipt string) acceptedDelivery {
	t.Helper()
	path := fmt.Sprintf("/api/v1/messages/%s/deliveries/1/accept", world.message.ID)
	switch receipt {
	case "recover":
		path = fmt.Sprintf("/api/v2/messages/%s/deliveries/1/recover", world.message.ID)
	case "written":
		path = fmt.Sprintf("/api/v2/messages/%s/deliveries/1/write-receipts", world.message.ID)
	case "required":
		path += "?write_receipt=required"
	case "handoff":
		path += "?write_receipt=required&handoff=required"
	case "handoffs":
		path = fmt.Sprintf("/api/v2/messages/%s/deliveries/1/handoffs", world.message.ID)
	case "handoff-clears":
		path = fmt.Sprintf("/api/v2/messages/%s/deliveries/1/handoff-clears", world.message.ID)
	}
	response := bearerRequest(t, world.handler, http.MethodPost, path, map[string]any{
		"actor": map[string]any{"kind": "session", "id": world.message.Deliveries[0].SessionID},
	})
	if response.Code != http.StatusOK {
		t.Fatalf("accept %s: %d %s", receipt, response.Code, response.Body.String())
	}
	return decodeBody[acceptedDelivery](t, response)
}

func (world *writeReceiptWorld) due(t *testing.T) dueWriteReceipt {
	t.Helper()
	var due time.Time
	if err := world.database.Pool.QueryRow(t.Context(), `update message_deliveries
		set write_receipt_due_at = now() - interval '1 second' where message_id = $1
		returning write_receipt_due_at`, world.message.ID).Scan(&due); err != nil {
		t.Fatal(err)
	}
	return dueWriteReceipt{message: world.message.ID, attempt: 1, session: world.message.Deliveries[0].SessionID, due: due, gone: true}
}

func (world *writeReceiptWorld) read(t *testing.T) model.MessageDelivery {
	t.Helper()
	return readMessageDelivery(t, world.database, world.message.ID, 1)
}

// deadline is attempt 1's write_receipt_due_at, nil where it has none.
func (world *writeReceiptWorld) deadline(t *testing.T) *time.Time {
	t.Helper()
	var due *time.Time
	if err := world.database.Pool.QueryRow(t.Context(), `select write_receipt_due_at from message_deliveries
		where message_id = $1 and attempt = 1`, world.message.ID).Scan(&due); err != nil {
		t.Fatal(err)
	}
	return due
}

func TestWriteReceiptDeadlineFindsAGoneSessionWithoutAnyHostOrSendSweep(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.server.deps.DeliveryGoneHorizon = 20 * time.Millisecond
	accepted := world.accept(t, "required")
	if deref(accepted.WriteReceipt) != "pending" || accepted.WrittenAt != nil {
		t.Fatalf("reservation = %+v", accepted)
	}
	reportAttemptHeld(t, world, 1, "record_unsaved")
	held := world.read(t)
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
	if got := world.read(t); got.State != "failed" || deref(got.Error) != unconfirmedWriteError || got.ReplyID != nil ||
		got.WriteReceiptExpiredAt == nil || deref(got.HeldReason) != "record_unsaved" || got.HeldAt == nil ||
		held.HeldAt == nil || !got.HeldAt.Equal(*held.HeldAt) {
		t.Fatalf("outcome = %+v", got)
	}
	read := bearerRequest(t, world.handler, http.MethodGet, "/api/v1/messages/"+world.message.ID+"?session=s1", nil)
	if read.Code != http.StatusOK {
		t.Fatalf("consumer read: %d %s", read.Code, read.Body.String())
	}
	if got := decodeBody[messageRead](t, read).Message.Deliveries[0]; deref(got.WriteReceipt) != "unconfirmed" || got.State != "failed" ||
		got.WriteReceiptExpiredAt == nil || deref(got.HeldReason) != "record_unsaved" || got.HeldAt == nil ||
		held.HeldAt == nil || !got.HeldAt.Equal(*held.HeldAt) {
		t.Fatalf("consumer outcome = %+v", got)
	}
	// The conversation a person reads carries the same expiry fact on the attempt.
	conversation := decodeBody[[]messageRead](t, dispatchRequest(t, world.handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, "alice"))
	index := slices.IndexFunc(conversation, func(entry messageRead) bool { return entry.Message.ID == world.message.ID })
	if index < 0 || len(conversation[index].Message.Deliveries) != 1 || conversation[index].Message.Deliveries[0].WriteReceiptExpiredAt == nil ||
		deref(conversation[index].Message.Deliveries[0].HeldReason) != "record_unsaved" || conversation[index].Message.Deliveries[0].HeldAt == nil ||
		held.HeldAt == nil || !conversation[index].Message.Deliveries[0].HeldAt.Equal(*held.HeldAt) {
		t.Fatalf("conversation read of the expired Send = %+v", conversation)
	}
}

func TestWriteReceiptKeepsALongLiveOrUnresponsiveTurnAndAnUnansweredLookup(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	reportAttemptHeld(t, world, 1, "record_unsaved")
	held := world.read(t)
	if held.HeldAt == nil {
		t.Fatal("held attempt has no hold timestamp")
	}
	session := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/agents/s1/held-reports", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "count": 7, "reason": "output_unsaved",
	})
	if session.Code != http.StatusOK {
		t.Fatalf("session output hold: %d %s", session.Code, session.Body.String())
	}
	assertSessionHeld := func() {
		t.Helper()
		if got := heldAgentRead(t, world); got["held_count"] != float64(7) || got["held_reason"] != "output_unsaved" {
			t.Fatalf("receipt evidence changed the session output hold: %+v", got)
		}
	}
	assertAttemptHeld := func(stage string, got model.MessageDelivery) {
		t.Helper()
		if deref(got.HeldReason) != "record_unsaved" || got.HeldAt == nil || !got.HeldAt.Equal(*held.HeldAt) {
			t.Fatalf("%s changed the unresolved attempt's hold: before=%+v after=%+v", stage, held, got)
		}
		assertSessionHeld()
	}
	row := world.due(t)
	if err := world.server.reconcileWriteReceipt(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	if got := world.read(t); deref(got.WriteReceipt) != "unconfirmed" || got.WriteReceiptExpiredAt == nil {
		t.Fatalf("before resume = %+v", got)
	}
	assertAttemptHeld("expiry", world.read(t))
	recovered := world.accept(t, "recover")
	if recovered.Answered || recovered.WriteReceiptExpiredAt == nil {
		t.Fatalf("recovery of Dispatch's own expiry = %+v, want it unsettled with its expiry fact", recovered)
	}
	assertAttemptHeld("recovery answer", recovered.MessageDelivery)
	assertAttemptHeld("stored recovery", world.read(t))
	written := world.accept(t, "written")
	if deref(written.WriteReceipt) != "written" || written.WrittenAt == nil || written.State != "sent" || written.Error != nil ||
		written.WriteReceiptExpiredAt != nil || written.Answered || written.HeldReason != nil || written.HeldAt != nil {
		t.Fatalf("late native write = %+v", written)
	}
	if got := world.read(t); got.State != "sent" || got.WriteReceiptExpiredAt != nil || got.HeldReason != nil || got.HeldAt != nil {
		t.Fatalf("late native write left expiry or held metadata stored: %+v", got)
	}
	assertSessionHeld()
	again := world.accept(t, "written")
	if !again.WrittenAt.Equal(*written.WrittenAt) || again.HeldReason != nil || again.HeldAt != nil {
		t.Fatalf("duplicate receipt moved native write time: %+v", again)
	}
	if err := world.server.reconcileWriteReceipt(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	if got := world.read(t); deref(got.WriteReceipt) != "written" || got.State != "sent" || got.WriteReceiptExpiredAt != nil ||
		got.HeldReason != nil || got.HeldAt != nil {
		t.Fatalf("stale expiry overwrote native evidence or restored a hold: %+v", got)
	}
	assertSessionHeld()
}

func TestWriteReceiptLegacyAcceptNeverBecomesNewlyMissing(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	row := world.due(t)
	var wg sync.WaitGroup
	errors := make(chan error, 1)
	wg.Add(1)
	go func() { defer wg.Done(); errors <- world.server.reconcileWriteReceipt(context.Background(), row) }()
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
	t.Parallel()
	world := newWriteReceiptWorld(t)
	response := bearerRequest(t, world.handler, http.MethodPost,
		fmt.Sprintf("/api/v2/messages/%s/deliveries/1/recover", world.message.ID),
		map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}})
	if response.Code != http.StatusConflict || responseCode(t, response) != "RECOVER_NO_ACCEPTANCE" {
		t.Fatalf("unaccepted recovery = %d %s, want 409 RECOVER_NO_ACCEPTANCE", response.Code, response.Body.String())
	}
	assertNothingAccepted(t, world.database, world.message.ID, 1, 0)
	if got := world.read(t); got.WriteReceipt != nil || got.WrittenAt != nil {
		t.Fatalf("unaccepted recovery wrote receipt evidence: %+v", got)
	}
	var hasDeadline bool
	if err := world.database.Pool.QueryRow(t.Context(), `select write_receipt_due_at is not null
		from message_deliveries where message_id = $1 and attempt = 1`, world.message.ID).Scan(&hasDeadline); err != nil {
		t.Fatal(err)
	}
	if hasDeadline {
		t.Fatal("unaccepted recovery created a receipt deadline")
	}

	accepted := world.accept(t, "required")
	if accepted.AcceptedAt == nil || deref(accepted.AcceptedAs) != acceptedAsUserTurn ||
		deref(accepted.WriteReceipt) != model.WriteReceiptPending || accepted.Answered {
		t.Fatalf("fresh accept after no acceptance = %+v", accepted)
	}
	var due time.Time
	if err := world.database.Pool.QueryRow(t.Context(), `select write_receipt_due_at
		from message_deliveries where message_id = $1 and attempt = 1`, world.message.ID).Scan(&due); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"required", "recover", "required", "recover"} {
		got := world.accept(t, mode)
		if got.AcceptedAt == nil || !got.AcceptedAt.Equal(*accepted.AcceptedAt) ||
			got.Attempt != accepted.Attempt || got.SessionID != accepted.SessionID ||
			got.Body != accepted.Body || deref(got.AcceptedAs) != acceptedAsUserTurn ||
			deref(got.WriteReceipt) != model.WriteReceiptPending || got.WrittenAt != nil || got.Answered {
			t.Fatalf("idempotent %s after no acceptance = %+v, first %+v", mode, got, accepted)
		}
	}
	var nextDue time.Time
	if err := world.database.Pool.QueryRow(t.Context(), `select write_receipt_due_at
		from message_deliveries where message_id = $1 and attempt = 1`, world.message.ID).Scan(&nextDue); err != nil {
		t.Fatal(err)
	}
	if !nextDue.Equal(due) || len(acceptedEvents(t, world.database, world.message.ID)) != 1 {
		t.Fatalf("repeated accept or recovery changed the reservation: first deadline %v, now %v", due, nextDue)
	}
}

func TestWriteReceiptRecoveryDistinguishesAnotherAcceptedAttempt(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	accepted := world.accept(t, "required")
	retried := retryDelivery(t, world.handler, world.message.ID, "steer", "alice")
	if retried.Code != http.StatusCreated {
		t.Fatalf("retry: %d %s", retried.Code, retried.Body.String())
	}
	for _, endpoint := range []string{
		"/api/v2/messages/%s/deliveries/2/recover", "/api/v1/messages/%s/deliveries/2/accept?write_receipt=required",
	} {
		response := bearerRequest(t, world.handler, http.MethodPost, fmt.Sprintf(endpoint, world.message.ID),
			map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}})
		if response.Code != http.StatusConflict || responseCode(t, response) != "ACCEPT_ALREADY_ACCEPTED" {
			t.Fatalf("%s with another accepted attempt = %d %s, want 409 ACCEPT_ALREADY_ACCEPTED", endpoint, response.Code, response.Body.String())
		}
		assertNothingAccepted(t, world.database, world.message.ID, 2, 1)
	}
	if _, err := world.database.Pool.Exec(t.Context(), `update message_deliveries
		set created_at = now() - interval '2 minutes' where message_id = $1 and attempt = 1`, world.message.ID); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"required", "recover"} {
		got := world.accept(t, mode)
		if got.AcceptedAt == nil || !got.AcceptedAt.Equal(*accepted.AcceptedAt) || got.Attempt != 1 {
			t.Fatalf("%s lost the same session's older acceptance: %+v", mode, got)
		}
	}
	if len(acceptedEvents(t, world.database, world.message.ID)) != 1 {
		t.Fatal("a repeated accept or recovery appended another acceptance")
	}
}

func TestWriteReceiptRecoveryKeepsEligibilityRefusalPrecedence(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, session, attempt, prepare, code string
		status                                int
	}{
		{
			name: "missing attempt", session: "s1", attempt: "2",
			status: http.StatusNotFound, code: "MESSAGE_NOT_FOUND",
		},
		{
			name: "another session before mode", session: "s2", attempt: "1",
			prepare: `update message_deliveries set delivery = 'btw' where message_id = $1`,
			status:  http.StatusForbidden, code: "ACCEPT_FORBIDDEN",
		},
		{
			name: "indirect message before no acceptance", session: "s1", attempt: "1",
			prepare: `update messages set target = 'session:s2' where id = $1`,
			status:  http.StatusConflict, code: "ACCEPT_NOT_DIRECT",
		},
		{
			name: "other mode before no acceptance", session: "s1", attempt: "1",
			prepare: `update message_deliveries set delivery = 'btw' where message_id = $1`,
			status:  http.StatusConflict, code: "ACCEPT_NOT_ASIDE_OR_STEER",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			world := newWriteReceiptWorld(t)
			if test.prepare != "" {
				if _, err := world.database.Pool.Exec(t.Context(), test.prepare, world.message.ID); err != nil {
					t.Fatal(err)
				}
			}
			response := bearerRequest(t, world.handler, http.MethodPost,
				fmt.Sprintf("/api/v2/messages/%s/deliveries/%s/recover", world.message.ID, test.attempt),
				map[string]any{"actor": map[string]any{"kind": "session", "id": test.session}})
			if response.Code != test.status || responseCode(t, response) != test.code {
				t.Fatalf("recover = %d %s, want %d %s", response.Code, response.Body.String(), test.status, test.code)
			}
			assertNothingAccepted(t, world.database, world.message.ID, 1, 0)
		})
	}
}

func TestWriteReceiptAStoredErrorReplyIsNotAnExpiryAndSurvivesNativeEvidence(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	row := world.due(t)
	response := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/messages/"+world.message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "error": "The host refused this input.",
	})
	if response.Code != http.StatusOK {
		t.Fatalf("refusal: %d %s", response.Code, response.Body.String())
	}
	if err := world.server.reconcileWriteReceipt(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	world.accept(t, "written")
	if got := world.read(t); got.State != "failed" || deref(got.Error) != "The host refused this input." || deref(got.WriteReceipt) == "unconfirmed" {
		t.Fatalf("host refusal was replaced: %+v", got)
	}
}

func TestWriteReceiptRecoveryKeepsAStoredReplyOrHostErrorAuthoritative(t *testing.T) {
	t.Parallel()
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
			path := fmt.Sprintf("/api/v2/messages/%s/deliveries/1/recover", world.message.ID)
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

func TestWriteReceiptHostErrorRemainsAuthoritativeInEitherReceiptOrder(t *testing.T) {
	t.Parallel()
	for _, receiptFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("receipt_first=%t", receiptFirst), func(t *testing.T) {
			world := newWriteReceiptWorld(t)
			world.accept(t, "required")
			stale := world.due(t)
			var writtenAt *time.Time
			if receiptFirst {
				writtenAt = world.accept(t, "written").WrittenAt
				if writtenAt == nil {
					t.Fatal("positive native receipt recorded no written_at")
				}
			}
			const hostError = "The host refused this input."
			response := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/messages/"+world.message.ID+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "error": hostError,
			})
			if response.Code != http.StatusOK {
				t.Fatalf("host refusal: %d %s", response.Code, response.Body.String())
			}
			wantReceipt := model.WriteReceiptPending
			if receiptFirst {
				wantReceipt = model.WriteReceiptWritten
			}
			if got := decodeBody[model.MessageDelivery](t, response); got.State != "failed" ||
				deref(got.Error) != hostError || deref(got.WriteReceipt) != wantReceipt || got.ReplyID != nil ||
				(got.WrittenAt == nil) != (writtenAt == nil) ||
				writtenAt != nil && !got.WrittenAt.Equal(*writtenAt) {
				t.Fatalf("host refusal outcome = %+v, native write at %v", got, writtenAt)
			}
			if err := world.server.reconcileWriteReceipt(t.Context(), stale); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if got := world.accept(t, "recover"); !got.Answered {
					t.Fatalf("host refusal authorized another handoff: %+v", got)
				}
				got := world.accept(t, "written")
				if got.WrittenAt == nil {
					t.Fatal("late native evidence was lost")
				}
				if writtenAt == nil {
					writtenAt = got.WrittenAt
				}
				if !got.WrittenAt.Equal(*writtenAt) || got.State != "failed" ||
					deref(got.Error) != hostError || deref(got.WriteReceipt) != model.WriteReceiptWritten {
					t.Fatalf("native receipt replaced the host refusal: %+v", got)
				}
			}
			if err := world.server.reconcileWriteReceipt(t.Context(), stale); err != nil {
				t.Fatal(err)
			}
			if got := world.accept(t, "required"); !got.Answered {
				t.Fatalf("repeated acceptance authorized another handoff: %+v", got)
			}
			world.listener.Store(0)
			if next, err := world.server.writeReceiptPass(t.Context()); err != nil || !next.IsZero() {
				t.Fatalf("settled refusal still has deadline work: next %v, error %v", next, err)
			}
			response = bearerRequest(t, world.handler, http.MethodGet, "/api/v1/messages/"+world.message.ID+"?session=s1", nil)
			if response.Code != http.StatusOK {
				t.Fatalf("consumer read: %d %s", response.Code, response.Body.String())
			}
			if got := decodeBody[messageRead](t, response).Message.Deliveries[0]; got.State != "failed" ||
				deref(got.Error) != hostError || deref(got.WriteReceipt) != model.WriteReceiptWritten || got.ReplyID != nil ||
				got.WrittenAt == nil || !got.WrittenAt.Equal(*writtenAt) {
				t.Fatalf("consumer lost the authoritative refusal or native evidence: %+v", got)
			}
		})
	}
}

func TestWriteReceiptLegacyHostErrorKeepsNullReceiptMetadata(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "")
	response := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/messages/"+world.message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "error": "Legacy host refusal.",
	})
	if response.Code != http.StatusOK {
		t.Fatalf("legacy refusal: %d %s", response.Code, response.Body.String())
	}
	if got := decodeBody[model.MessageDelivery](t, response); got.State != "failed" ||
		deref(got.Error) != "Legacy host refusal." || got.WriteReceipt != nil || got.WrittenAt != nil {
		t.Fatalf("legacy refusal acquired receipt metadata: %+v", got)
	}
	if got := world.accept(t, "recover"); !got.Answered || got.WriteReceipt != nil || got.WrittenAt != nil {
		t.Fatalf("legacy recovery changed: %+v", got)
	}
}

func TestWriteReceiptExplicitStopSettlesRecoveryAndCancelsItsDeadline(t *testing.T) {
	t.Parallel()
	for _, receipt := range []string{"pending", "written", "legacy"} {
		t.Run(receipt, func(t *testing.T) {
			stream := agentstream.NewMemory()
			world := &writeReceiptWorld{}
			world.handler, world.database, _, world.server = newRegisteredTestServer(t, testServerOptions{
				agentStream: stream, envoyURL: withdrawalListenerURL(t),
			})
			world.message = sendWithdrawalMessage(t, world.handler, "", interruptTestSession)
			mode := "required"
			if receipt == "legacy" {
				mode = ""
			}
			before := world.accept(t, mode)
			if before.AcceptedAt == nil {
				t.Fatal("the real accept route recorded no reservation")
			}
			var stale dueWriteReceipt
			if receipt != "legacy" {
				stale = world.due(t)
			}
			if receipt == "written" {
				before = world.accept(t, "written")
				if before.WrittenAt == nil {
					t.Fatal("positive receipt recorded no native-write evidence")
				}
			}
			setStopped(t, stream, interruptTestSession, world.message.ID)
			expectInterrupt(t, postInterrupt(t, world.handler, "stop-receipt"), "stop-receipt",
				agentstream.Stopped, []string{world.message.ID}, "")
			got := world.read(t)
			if got.WithdrawnAt == nil || got.State != before.State || got.Error != nil || got.ReplyID != nil ||
				deref(got.WriteReceipt) != deref(before.WriteReceipt) ||
				(got.WriteReceipt == nil) != (before.WriteReceipt == nil) ||
				(got.WrittenAt == nil) != (before.WrittenAt == nil) ||
				before.WrittenAt != nil && !got.WrittenAt.Equal(*before.WrittenAt) ||
				got.AcceptedAt == nil || !got.AcceptedAt.Equal(*before.AcceptedAt) {
				t.Fatalf("Stop fabricated or erased delivery evidence: before %+v, after %+v", before, got)
			}
			var deadline *time.Time
			if err := world.database.Pool.QueryRow(t.Context(), `select write_receipt_due_at
				from message_deliveries where message_id = $1 and attempt = 1`, world.message.ID).Scan(&deadline); err != nil {
				t.Fatal(err)
			}
			if deadline != nil {
				t.Fatalf("committed Stop left a native-write deadline: %v", deadline)
			}
			for range 2 {
				if recovered := world.accept(t, "recover"); !recovered.Answered || recovered.WithdrawnAt == nil {
					t.Fatalf("withdrawn Send authorized another host handoff: %+v", recovered)
				}
			}
			if receipt != "legacy" {
				if err := world.server.reconcileWriteReceipt(t.Context(), stale); err != nil {
					t.Fatal(err)
				}
			}
			if next, err := world.server.writeReceiptPass(t.Context()); err != nil || !next.IsZero() {
				t.Fatalf("withdrawn Send still has deadline work: next %v, error %v", next, err)
			}
			after := readWithdrawnMessage(t, world.handler, world.message.ID).Deliveries[0]
			if after.WithdrawnAt == nil || !after.WithdrawnAt.Equal(*got.WithdrawnAt) ||
				after.State != before.State || after.Error != nil ||
				deref(after.WriteReceipt) != deref(before.WriteReceipt) ||
				(after.WriteReceipt == nil) != (before.WriteReceipt == nil) ||
				(after.WrittenAt == nil) != (before.WrittenAt == nil) ||
				before.WrittenAt != nil && !after.WrittenAt.Equal(*before.WrittenAt) {
				t.Fatalf("stale expiry or recovery changed the withdrawn outcome: %+v", after)
			}
			if receipt == "pending" {
				native := world.accept(t, "written")
				if native.WrittenAt == nil || native.WithdrawnAt == nil ||
					!native.WithdrawnAt.Equal(*got.WithdrawnAt) || native.State != before.State ||
					deref(native.WriteReceipt) != "written" || native.Error != nil {
					t.Fatalf("real native evidence after Stop changed the withdrawal: %+v", native)
				}
				if recovered := world.accept(t, "recover"); !recovered.Answered {
					t.Fatalf("late native evidence reauthorized a withdrawn Send: %+v", recovered)
				}
			}
			if events := withdrawalEvents(t, world.database); len(events) != 1 ||
				events[0].Payload.MessageID != world.message.ID || events[0].Payload.TurnID != "stop-receipt" {
				t.Fatalf("committed Stop receipts = %+v", events)
			}
		})
	}
}

// TestWriteReceiptLateNativeEvidenceKeepsTheExpiryOfAWithdrawnSend: a Stop that withdraws a Send
// Dispatch already expired settles it, so native evidence arriving after both records the write
// and corrects nothing: the attempt stays failed with the expiry's notice. The expiry fact stays
// beside that failure on the live row, the late receipt's answer and the receipt it appends, which
// a past-time read projects; without it the failure reads as the session's own refusal.
func TestWriteReceiptLateNativeEvidenceKeepsTheExpiryOfAWithdrawnSend(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	world := &writeReceiptWorld{}
	world.handler, world.database, _, world.server = newRegisteredTestServer(t, testServerOptions{
		agentStream: stream, envoyURL: withdrawalListenerURL(t),
	})
	world.message = sendWithdrawalMessage(t, world.handler, "", interruptTestSession)
	world.accept(t, "required")
	if err := world.server.reconcileWriteReceipt(t.Context(), world.due(t)); err != nil {
		t.Fatal(err)
	}
	expired := world.read(t)
	if expired.State != model.DeliveryStateFailed || deref(expired.Error) != unconfirmedWriteError || expired.WriteReceiptExpiredAt == nil {
		t.Fatalf("Dispatch's expiry = %+v", expired)
	}
	setStopped(t, stream, interruptTestSession, world.message.ID)
	expectInterrupt(t, postInterrupt(t, world.handler, "stop-expired"), "stop-expired",
		agentstream.Stopped, []string{world.message.ID}, "")
	if withdrawn := world.read(t); withdrawn.WithdrawnAt == nil || withdrawn.WriteReceiptExpiredAt == nil ||
		!withdrawn.WriteReceiptExpiredAt.Equal(*expired.WriteReceiptExpiredAt) {
		t.Fatalf("the Stop of the expired Send = %+v, want it withdrawn with its expiry fact", withdrawn)
	}
	keeps := func(what string, got model.MessageDelivery) {
		t.Helper()
		if got.WithdrawnAt == nil || got.State != model.DeliveryStateFailed || deref(got.Error) != unconfirmedWriteError ||
			deref(got.WriteReceipt) != model.WriteReceiptWritten || got.WrittenAt == nil ||
			got.WriteReceiptExpiredAt == nil || !got.WriteReceiptExpiredAt.Equal(*expired.WriteReceiptExpiredAt) {
			t.Fatalf("%s = %+v, want the withdrawn expiry with native evidence and its expiry fact %v",
				what, got, expired.WriteReceiptExpiredAt)
		}
	}
	written := world.accept(t, "written")
	if !written.Answered {
		t.Fatalf("late native evidence reopened the withdrawn Send: %+v", written)
	}
	keeps("the late receipt's answer", written.MessageDelivery)
	keeps("the stored attempt", world.read(t))
	keeps("the consumer read", readWithdrawnMessage(t, world.handler, world.message.ID).Deliveries[0])
	after := databaseClock(t, world.database)
	keeps("a read at a cut after the late receipt",
		readWithdrawnMessage(t, world.handler, world.message.ID+"?as_of="+after.UTC().Format(time.RFC3339Nano)).Deliveries[0])
}

// TestWriteReceiptExpiryKeepsTheReachedSessionInTheStoreCensus: the listener took the Send, so
// its settle recorded the session it reached (graphstore.QueueReached). Dispatch's later expiry
// of the native write fails the attempt, and the session was reached all the same: a node is
// history, so the store census still holds that session to the node the settle wrote, whose
// receipt the log keeps.
func TestWriteReceiptExpiryKeepsTheReachedSessionInTheStoreCensus(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	if accepted := world.accept(t, "required"); accepted.State != model.DeliveryStateSent {
		t.Fatalf("the accepted Send = %+v, want the attempt the listener took", accepted)
	}
	requireStoreCensusZero(t, world.database, "after the listener took the Send")
	if err := world.server.reconcileWriteReceipt(t.Context(), world.due(t)); err != nil {
		t.Fatal(err)
	}
	if got := world.read(t); got.State != model.DeliveryStateFailed || got.WriteReceiptExpiredAt == nil {
		t.Fatalf("Dispatch's expiry = %+v", got)
	}
	requireStoreCensusZero(t, world.database, "after Dispatch expired the Send's native write")
}

func TestWriteReceiptLookupsRunConcurrentlyWithinABoundAndReconcileInDueOrder(t *testing.T) {
	t.Parallel()
	for _, cancelPass := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancelPass), func(t *testing.T) {
			const count = writeReceiptLookupWorkers + 1
			started := make(chan int, count)
			release := make([]chan struct{}, count)
			for index := range release {
				release[index] = make(chan struct{})
			}
			var holding atomic.Bool
			var mu sync.Mutex
			calls, active, peak := 0, 0, 0
			live, sent := true, []map[string]any{}
			base := sessionListenerHandler(t, &live, &sent)
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				session, registry := strings.CutPrefix(r.URL.Path, "/v1/registry/")
				if r.Method != http.MethodGet || !registry {
					base(w, r)
					return
				}
				if !holding.Load() {
					WriteJSON(w, http.StatusOK, map[string]any{
						"session_id": session, "capabilities": []string{"aside", "btw", "steer"},
					})
					return
				}
				mu.Lock()
				index := calls
				calls++
				active++
				peak = max(peak, active)
				mu.Unlock()
				defer func() {
					mu.Lock()
					active--
					mu.Unlock()
				}()
				if index >= count {
					t.Errorf("unexpected lookup %d", index)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				started <- index
				select {
				case <-release[index]:
					w.WriteHeader(http.StatusNotFound)
				case <-r.Context().Done():
				case <-t.Context().Done():
				}
			}))
			testcleanup.Add(t, listener.Close)
			world := &writeReceiptWorld{}
			world.handler, world.database, _, world.server = newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.URL, clock: clocktest.Held(),
			})
			// One more attempt shares the first session. It needs the same result, not
			// another lookup, and must still reconcile after every earlier-due attempt.
			want := make([]string, 0, count+1)
			due := make([]dueWriteReceipt, 0, count+1)
			for index := range count + 1 {
				session := fmt.Sprintf("receipt-session-%d", index%count)
				response := postAgentMessage(t, world.handler, session, map[string]any{
					"body": fmt.Sprintf("Concurrent receipt %d", index), "delivery": "steer",
				}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("create Send: %d %s", response.Code, response.Body.String())
				}
				world.message = decodeBody[model.Message](t, response)
				world.message.Deliveries[0] = relayUntilSettled(t, world.server, world.database, world.message.ID, 1)
				world.accept(t, "required")
				row := dueWriteReceipt{message: world.message.ID, attempt: 1, session: session}
				if err := world.database.Pool.QueryRow(t.Context(), `update message_deliveries
					set write_receipt_due_at = now() - interval '1 hour' + $2::int * interval '1 second'
					where message_id = $1 returning write_receipt_due_at`, world.message.ID, index).Scan(&row.due); err != nil {
					t.Fatal(err)
				}
				want = append(want, world.message.ID)
				due = append(due, row)
			}
			holding.Store(true)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			type result struct {
				next time.Time
				err  error
			}
			done := make(chan result, 1)
			go func() {
				next, err := world.server.writeReceiptPass(ctx)
				done <- result{next, err}
			}()
			// All four requests must arrive while held. The held server clock means
			// a serial lookup cannot get here by timing out and moving to the next.
			first := make([]int, 0, writeReceiptLookupWorkers)
			for range writeReceiptLookupWorkers {
				first = append(first, testwait.Receive(t, "the bounded receipt lookups to reach the listener together", started))
			}
			close(release[first[len(first)-1]])
			last := testwait.Receive(t, "the next lookup to use the released slot while the others stay held", started)
			if cancelPass {
				cancel()
			} else {
				// Finish the remaining requests in a different order from their arrival.
				close(release[last])
				for index := len(first) - 2; index >= 0; index-- {
					close(release[first[index]])
				}
			}
			outcome := testwait.Receive(t, "the receipt pass to finish with no held lookup left behind", done)
			if cancelPass {
				if !errors.Is(outcome.err, context.Canceled) {
					t.Fatalf("canceled pass = %+v", outcome)
				}
			} else if outcome.err != nil || !outcome.next.IsZero() {
				t.Fatalf("reconciled pass = %+v", outcome)
			}
			mu.Lock()
			gotCalls, gotPeak := calls, peak
			mu.Unlock()
			if gotCalls != count || gotPeak != writeReceiptLookupWorkers {
				t.Fatalf("lookup calls %d, peak %d; want %d calls bounded at %d", gotCalls, gotPeak, count, writeReceiptLookupWorkers)
			}
			for _, row := range due {
				got := readMessageDelivery(t, world.database, row.message, row.attempt)
				if cancelPass {
					var deadline time.Time
					if err := world.database.Pool.QueryRow(t.Context(), `select write_receipt_due_at
						from message_deliveries where message_id = $1 and attempt = 1`, row.message).Scan(&deadline); err != nil {
						t.Fatal(err)
					}
					if got.State != "sent" || deref(got.WriteReceipt) != "pending" || !deadline.Equal(row.due) {
						t.Fatalf("canceled lookup reconciled a deadline: %+v, due %v, want %v", got, deadline, row.due)
					}
				} else if got.State != "failed" || deref(got.WriteReceipt) != "unconfirmed" || deref(got.Error) != unconfirmedWriteError ||
					got.WriteReceiptExpiredAt == nil {
					t.Fatalf("gone lookup lost its due outcome: %+v", got)
				}
			}
			var reconciled []string
			if err := world.database.Pool.QueryRow(t.Context(), `select array_agg(payload ->> 'message_id' order by id)
				from events where type = 'message.delivery' and payload ->> 'state' = 'failed'`).Scan(&reconciled); err != nil {
				t.Fatal(err)
			}
			if cancelPass {
				if len(reconciled) != 0 {
					t.Fatalf("canceled pass published outcomes: %v", reconciled)
				}
			} else if !slices.Equal(reconciled, want) {
				t.Fatalf("reconciliation order = %v, want original due order %v", reconciled, want)
			}
		})
	}
}

func TestWriteReceiptAlreadyAnsweredAcceptanceCreatesNoDeadline(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	if response := replyTo(t, world.handler, world.message.ID, "Already answered."); response.Code != http.StatusCreated {
		t.Fatalf("store reply: %d %s", response.Code, response.Body.String())
	}
	if accepted := world.accept(t, "required"); !accepted.Answered || accepted.ReplyID == nil {
		t.Fatalf("answered acceptance = %+v", accepted)
	}
	var deadline *time.Time
	if err := world.database.Pool.QueryRow(t.Context(), `select write_receipt_due_at
		from message_deliveries where message_id = $1 and attempt = 1`, world.message.ID).Scan(&deadline); err != nil {
		t.Fatal(err)
	}
	if deadline != nil {
		t.Fatalf("answered acceptance acquired a deadline: %v", deadline)
	}
	world.listener.Store(0)
	if next, err := world.server.writeReceiptPass(t.Context()); err != nil || !next.IsZero() {
		t.Fatalf("answered acceptance schedules work: next %v, error %v", next, err)
	}
}

func TestWriteReceiptRolledDeployOutcomesNeitherSpinNorStarveNewlyDueWork(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	if response := replyTo(t, world.handler, world.message.ID, "Stored before the new build returned."); response.Code != http.StatusCreated {
		t.Fatalf("store old reply: %d %s", response.Code, response.Body.String())
	}
	reply := world.read(t).ReplyID
	// Earlier builds store replies and host errors without clearing a new build's deadline.
	// A full page of obsolete deadlines must not hide a newly due acceptance behind it.
	if _, err := world.database.Pool.Exec(t.Context(), `
		with copied as (
			insert into messages (id, author, body, target, created_at)
			select gen_random_uuid(), author, body, target, now()
			from messages cross join generate_series(1, 100) where id = $1
			returning id
		), numbered as (select id, row_number() over (order by id) as n from copied)
		insert into message_deliveries (message_id, attempt, delivery, session_id, state,
			reply_id, error, accepted_at, accepted_as, requested_by, write_receipt, written_at,
			withdrawn_at, write_receipt_due_at)
		select id, 1, 'steer', 's1', case when n % 4 = 2 then 'failed' else 'sent' end,
			case when n % 4 = 1 then $2::uuid end,
			case when n % 4 = 2 then 'The old host refused this input.' end,
			now(), 'user_turn', '{"kind":"user","id":"alice"}'::jsonb,
			case when n % 4 = 0 then 'written' else 'pending' end,
			case when n % 4 = 0 then now() end,
			case when n % 4 = 3 then now() end, now() - interval '1 hour'
		from numbered`, world.message.ID, reply); err != nil {
		t.Fatal(err)
	}
	created := postAgentMessage(t, world.handler, "s1", map[string]any{"body": "Newly due Send.", "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create new Send: %d %s", created.Code, created.Body.String())
	}
	world.message = decodeBody[model.Message](t, created)
	world.message.Deliveries[0] = relayUntilSettled(t, world.server, world.database, world.message.ID, 1)
	world.accept(t, "required")
	world.due(t)
	world.listener.Store(0)
	for range 2 {
		if next, err := world.server.writeReceiptPass(t.Context()); err != nil || !next.IsZero() {
			t.Fatalf("obsolete deadline schedules another pass: next %v, error %v", next, err)
		}
	}
	if got := world.read(t); deref(got.WriteReceipt) != model.WriteReceiptUnconfirmed || deref(got.Error) != unconfirmedWriteError ||
		got.WriteReceiptExpiredAt == nil {
		t.Fatalf("newly due Send was starved: %+v", got)
	}
	var refusals int
	if err := world.database.Pool.QueryRow(t.Context(), `select count(*) from message_deliveries
		where state = 'failed' and error = 'The old host refused this input.'`).Scan(&refusals); err != nil {
		t.Fatal(err)
	}
	if refusals != 25 {
		t.Fatalf("old host refusals replaced: retained %d, want 25", refusals)
	}
}

func TestWriteReceiptLockedReconciliationCancelsOnlyItsObsoleteDeadline(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"reply", "host error", "written", "withdrawn", "new deadline"} {
		t.Run(outcome, func(t *testing.T) {
			world := newWriteReceiptWorld(t)
			world.accept(t, "required")
			row := world.due(t)
			switch outcome {
			case "reply":
				if response := replyTo(t, world.handler, world.message.ID, "A rolled-build reply."); response.Code != http.StatusCreated {
					t.Fatalf("store reply: %d %s", response.Code, response.Body.String())
				}
			case "host error":
				if _, err := world.database.Pool.Exec(t.Context(), `update message_deliveries
					set state = 'failed', error = 'A rolled-build host refusal.' where message_id = $1`, world.message.ID); err != nil {
					t.Fatal(err)
				}
			case "written":
				world.accept(t, "written")
			case "withdrawn":
				if _, err := world.database.Pool.Exec(t.Context(), `update message_deliveries
					set withdrawn_at = now() where message_id = $1`, world.message.ID); err != nil {
					t.Fatal(err)
				}
			}
			deadline := row.due
			if outcome == "new deadline" {
				deadline = deadline.Add(time.Hour)
			}
			if _, err := world.database.Pool.Exec(t.Context(), `update message_deliveries
				set write_receipt_due_at = $2 where message_id = $1`, world.message.ID, deadline); err != nil {
				t.Fatal(err)
			}
			before := world.read(t)
			if err := world.server.reconcileWriteReceipt(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			after := world.read(t)
			if after.State != before.State || deref(after.Error) != deref(before.Error) ||
				deref(after.ReplyID) != deref(before.ReplyID) || deref(after.WriteReceipt) != deref(before.WriteReceipt) ||
				(after.WithdrawnAt == nil) != (before.WithdrawnAt == nil) ||
				(after.WrittenAt == nil) != (before.WrittenAt == nil) || after.WriteReceiptExpiredAt != nil {
				t.Fatalf("obsolete reconciliation replaced %s: before %+v, after %+v", outcome, before, after)
			}
			var remaining *time.Time
			if err := world.database.Pool.QueryRow(t.Context(), `select write_receipt_due_at
				from message_deliveries where message_id = $1`, world.message.ID).Scan(&remaining); err != nil {
				t.Fatal(err)
			}
			if outcome == "new deadline" {
				if remaining == nil || !remaining.Equal(deadline) {
					t.Fatalf("stale reconciliation canceled newer deadline: %v, want %v", remaining, deadline)
				}
			} else if remaining != nil {
				t.Fatalf("obsolete %s deadline retained: %v", outcome, remaining)
			}
		})
	}
}

func TestWriteReceiptNativeConfirmationPreservesThePendingSettleAndRecordsALateSession(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"sent", "duplicate", "expired", "listener failure"} {
		t.Run(outcome, func(t *testing.T) {
			world := &writeReceiptWorld{}
			received := make(chan string, 1)
			var notify sync.Once
			release := make(chan struct{})
			releaseSend := sync.OnceFunc(func() { close(release) })
			live, sent := true, []map[string]any{}
			base := sessionListenerHandler(t, &live, &sent)
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
					base(w, r)
					return
				}
				var request struct {
					Payload string `json:"payload"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				var frame struct {
					Event struct {
						Payload struct {
							ID string `json:"id"`
						} `json:"payload"`
					} `json:"event"`
				}
				if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				notify.Do(func() { received <- frame.Event.Payload.ID })
				select {
				case <-release:
					if outcome == "listener failure" {
						// The listener's own 500, which the relay settles at once; an outage status
						// such as a 503 it tries again (retryableDeliveryFailure).
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					WriteJSON(w, http.StatusOK, map[string]any{
						"event_id": "receipt-envelope", "recipient": "s1", "duplicate": outcome == "duplicate",
					})
				case <-r.Context().Done():
				}
			}))
			testcleanup.Add(t, listener.Close)
			testcleanup.Add(t, releaseSend)
			options := testServerOptions{envoyURL: listener.URL, relay: true}
			if outcome != "listener failure" {
				options.clock = clocktest.Held()
			}
			world.handler, world.database, _, world.server = newRegisteredTestServer(t, options)
			finished := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				finished <- postAgentMessage(t, world.handler, "s1", map[string]any{"body": "Confirm before settle.", "delivery": "steer"}, "alice")
			}()
			id := testwait.Receive(t, "the pending attempt to reach its host before settle", received)
			world.message = model.Message{ID: id, Deliveries: []model.MessageDelivery{{SessionID: "s1"}}}
			world.accept(t, "required")
			requireNoSessionNode(t, world.database, "s1", "the delivery sender still owns its pending attempt")
			if outcome == "expired" {
				if err := world.server.reconcileWriteReceipt(t.Context(), world.due(t)); err != nil {
					t.Fatal(err)
				}
			}
			written := world.accept(t, "written")
			wantState := model.DeliveryStatePending
			if outcome == "expired" {
				wantState = model.DeliveryStateSent
			}
			if written.State != wantState || deref(written.WriteReceipt) != model.WriteReceiptWritten || written.WrittenAt == nil {
				t.Fatalf("native confirmation before settle = %+v, want %s with native evidence", written, wantState)
			}
			if outcome != "expired" {
				requireNoSessionNode(t, world.database, "s1", "native evidence leaves the pending send's graph write to settle")
			}
			// A cut between the native write and the sender's settle, which is stamped after it.
			between := databaseClock(t, world.database)
			awaitDatabasePast(t, world.database, between)
			releaseSend()
			response := testwait.Receive(t, "the original sender to settle its listener answer", finished)
			if response.Code != http.StatusCreated {
				t.Fatalf("create direct Send: %d %s", response.Code, response.Body.String())
			}
			settled := settledMessageDelivery(t, world.database, id, 1)
			if settled.State != model.DeliveryStateSent || deref(settled.WriteReceipt) != model.WriteReceiptWritten {
				t.Fatalf("settled native outcome = %+v", settled)
			}
			if outcome != "expired" {
				if settled.Duplicate != (outcome == "duplicate") ||
					outcome == "sent" && deref(settled.EnvelopeID) != "receipt-envelope" ||
					outcome == "duplicate" && settled.EnvelopeID != nil {
					t.Fatalf("native evidence stole the listener's envelope or duplicate result: %+v", settled)
				}
				if receipts := messageDeliveryReceiptRows(t, world.database, id); len(receipts) != 1 ||
					receipts[0] != (deliveryReceipt{Attempt: 1, State: "sent"}) {
					t.Fatalf("pending native confirmation emitted a nonsettled or extra receipt: %+v", receipts)
				}
			}
			// A read at that cut answers the receipt the row held then: written, beside its
			// written_at, as the live row never held a pending receipt with a write time.
			atCut := readWithdrawnMessage(t, world.handler, id+"?as_of="+between.UTC().Format(time.RFC3339Nano)).Deliveries
			if len(atCut) != 1 || deref(atCut[0].WriteReceipt) != model.WriteReceiptWritten || atCut[0].WrittenAt == nil ||
				!atCut[0].WrittenAt.Equal(*written.WrittenAt) {
				t.Fatalf("the attempt at a cut between the native write and the settle = %+v, want the receipt written beside written_at %v",
					atCut, written.WrittenAt)
			}
			var cause int64
			var receipt, writtenAt string
			if err := world.database.Pool.QueryRow(t.Context(), `select id, payload ->> 'write_receipt', payload ->> 'written_at' from events
				where type = 'message.delivery' and payload ->> 'message_id' = $1
				and payload ->> 'state' = 'sent' order by id desc limit 1`, id).Scan(&cause, &receipt, &writtenAt); err != nil {
				t.Fatal(err)
			}
			if receipt != model.WriteReceiptWritten || writtenAt == "" {
				t.Fatalf("settled event lost the pending native evidence: receipt %q, written_at %q", receipt, writtenAt)
			}
			requireSessionStatedUnder(t, world.database, "s1", cause)
		})
	}
}

func TestWriteReceiptReplyAndHostFailurePreserveExpiryEvidenceUntilNativeConfirmation(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"body", "error"} {
		t.Run(kind, func(t *testing.T) {
			world := newWriteReceiptWorld(t)
			world.accept(t, "required")
			if err := world.server.reconcileWriteReceipt(t.Context(), world.due(t)); err != nil {
				t.Fatal(err)
			}
			const answer = "The session refused this input."
			response := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/messages/"+world.message.ID+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, kind: answer,
			})
			wantStatus := http.StatusCreated
			if kind == "error" {
				wantStatus = http.StatusOK
			}
			if response.Code != wantStatus {
				t.Fatalf("store %s: %d %s", kind, response.Code, response.Body.String())
			}
			// The receipt evidence stays unconfirmed, and the outcome is now the session's own: the
			// expiry fact is gone, so recovery reads the attempt settled.
			if got := world.read(t); deref(got.WriteReceipt) != model.WriteReceiptUnconfirmed || got.WrittenAt != nil ||
				got.WriteReceiptExpiredAt != nil {
				t.Fatalf("%s rewrote independent expiry evidence or kept Dispatch's expiry: %+v", kind, got)
			}
			if recovered := world.accept(t, "recover"); !recovered.Answered || recovered.WriteReceiptExpiredAt != nil {
				t.Fatalf("stored %s authorized another host turn: %+v", kind, recovered)
			}
			written := world.accept(t, "written")
			if deref(written.WriteReceipt) != model.WriteReceiptWritten || written.WrittenAt == nil || !written.Answered {
				t.Fatalf("positive native evidence after %s = %+v", kind, written)
			}
			if kind == "error" {
				if written.State != model.DeliveryStateFailed || deref(written.Error) != answer || written.ReplyID != nil {
					t.Fatalf("positive evidence replaced the host refusal: %+v", written)
				}
			} else if written.State != model.DeliveryStateSent || written.Error != nil || written.ReplyID == nil {
				t.Fatalf("positive evidence replaced the stored reply: %+v", written)
			}
		})
	}
}

// TestWriteReceiptAHostErrorAfterAnExpiryClearsTheExpiryAndSettlesTheAttempt: Dispatch's expiry is
// its own outcome and a host error stored after it is the session's. The error clears the expiry
// fact, so recovery reads the attempt settled, neither the deadline worker nor a stale locked
// reconciliation fails it again, and a read at a cut between the two still shows the expiry the
// receipt of that time recorded.
func TestWriteReceiptAHostErrorAfterAnExpiryClearsTheExpiryAndSettlesTheAttempt(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	if err := world.server.reconcileWriteReceipt(t.Context(), world.due(t)); err != nil {
		t.Fatal(err)
	}
	if expired := world.accept(t, "recover"); expired.Answered || expired.WriteReceiptExpiredAt == nil ||
		deref(expired.WriteReceipt) != model.WriteReceiptUnconfirmed {
		t.Fatalf("recovery of Dispatch's own expiry = %+v, want it unsettled with its expiry fact", expired)
	}
	between := databaseClock(t, world.database)
	awaitDatabasePast(t, world.database, between)
	const hostError = "The host refused this input."
	response := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/messages/"+world.message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "error": hostError,
	})
	if response.Code != http.StatusOK {
		t.Fatalf("host error: %d %s", response.Code, response.Body.String())
	}
	if got := decodeBody[model.MessageDelivery](t, response); got.State != model.DeliveryStateFailed ||
		deref(got.Error) != hostError || got.WriteReceiptExpiredAt != nil {
		t.Fatalf("host error after the expiry = %+v, want the host's failure without the expiry fact", got)
	}
	if recovered := world.accept(t, "recover"); !recovered.Answered || recovered.WriteReceiptExpiredAt != nil {
		t.Fatalf("recovery after the host error = %+v, want the attempt settled", recovered)
	}
	// A deadline left on the row, as a build that knew none leaves it, brings it back neither to
	// the worker's pass nor to a reconciliation that locked it before the host error landed.
	stale := world.due(t)
	world.listener.Store(0)
	if next, err := world.server.writeReceiptPass(t.Context()); err != nil || !next.IsZero() {
		t.Fatalf("the deadline worker still has work for the host's failure: next %v, error %v", next, err)
	}
	if err := world.server.reconcileWriteReceipt(t.Context(), stale); err != nil {
		t.Fatal(err)
	}
	if got := world.read(t); got.State != model.DeliveryStateFailed || deref(got.Error) != hostError ||
		got.WriteReceiptExpiredAt != nil || deref(got.WriteReceipt) != model.WriteReceiptUnconfirmed {
		t.Fatalf("the deadline work replaced the host's failure: %+v", got)
	}
	after := databaseClock(t, world.database)
	for _, read := range []struct {
		cut     time.Time
		expired bool
	}{{between, true}, {after, false}} {
		got := readWithdrawnMessage(t, world.handler, world.message.ID+"?as_of="+read.cut.UTC().Format(time.RFC3339Nano)).Deliveries
		if len(got) != 1 || (got[0].WriteReceiptExpiredAt != nil) != read.expired {
			t.Fatalf("delivery at %v = %+v, want the expiry fact %t", read.cut, got, read.expired)
		}
	}
}

// TestWriteReceiptSettlednessIsTheExpiryFactNotTheErrorText: whether a failed attempt is settled
// is the expiry fact and never its text. A host failure worded as the expiry's notice is the
// session's own settled outcome, which recovery, the deadline worker and a late receipt all
// leave alone; an expiry whose notice reads otherwise, as one stored under another wording would,
// is still Dispatch's, which recovery leaves open and a late receipt corrects.
func TestWriteReceiptSettlednessIsTheExpiryFactNotTheErrorText(t *testing.T) {
	t.Parallel()
	t.Run("a host failure in the expiry's words", func(t *testing.T) {
		t.Parallel()
		world := newWriteReceiptWorld(t)
		world.accept(t, "required")
		response := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/messages/"+world.message.ID+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "error": unconfirmedWriteError,
		})
		if response.Code != http.StatusOK {
			t.Fatalf("host error: %d %s", response.Code, response.Body.String())
		}
		if recovered := world.accept(t, "recover"); !recovered.Answered || recovered.WriteReceiptExpiredAt != nil {
			t.Fatalf("recovery of the host's failure = %+v, want it settled", recovered)
		}
		// The receipt is still pending, so only settledness keeps the worker off the row.
		world.due(t)
		world.listener.Store(0)
		if next, err := world.server.writeReceiptPass(t.Context()); err != nil || !next.IsZero() {
			t.Fatalf("the deadline worker took the host's failure for an expiry: next %v, error %v", next, err)
		}
		if got := world.read(t); deref(got.WriteReceipt) != model.WriteReceiptPending || got.WriteReceiptExpiredAt != nil {
			t.Fatalf("the deadline worker expired the host's failure: %+v", got)
		}
		written := world.accept(t, "written")
		if !written.Answered || written.State != model.DeliveryStateFailed || deref(written.Error) != unconfirmedWriteError ||
			deref(written.WriteReceipt) != model.WriteReceiptWritten {
			t.Fatalf("a late receipt replaced the host's failure: %+v", written)
		}
	})
	t.Run("an expiry in other words", func(t *testing.T) {
		t.Parallel()
		world := newWriteReceiptWorld(t)
		world.accept(t, "required")
		if err := world.server.reconcileWriteReceipt(t.Context(), world.due(t)); err != nil {
			t.Fatal(err)
		}
		if _, err := world.database.Pool.Exec(t.Context(), `update message_deliveries
			set error = 'An earlier wording of the expiry notice.' where message_id = $1`, world.message.ID); err != nil {
			t.Fatal(err)
		}
		if recovered := world.accept(t, "recover"); recovered.Answered || recovered.WriteReceiptExpiredAt == nil {
			t.Fatalf("recovery of the reworded expiry = %+v, want it unsettled", recovered)
		}
		written := world.accept(t, "written")
		if written.Answered || written.State != model.DeliveryStateSent || written.Error != nil ||
			written.WriteReceiptExpiredAt != nil || deref(written.WriteReceipt) != model.WriteReceiptWritten {
			t.Fatalf("a late receipt of the reworded expiry = %+v, want it sent without the expiry", written)
		}
	})
}

func TestWriteReceiptObsoleteAcceptModesCannotSpendANewReservation(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	for _, mode := range []string{"recover", "written", "unknown"} {
		response := bearerRequest(t, world.handler, http.MethodPost,
			fmt.Sprintf("/api/v1/messages/%s/deliveries/1/accept?write_receipt=%s", world.message.ID, mode),
			map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}})
		if response.Code != http.StatusBadRequest || world.read(t).AcceptedAt != nil {
			t.Fatalf("obsolete accept mode %s spent a reservation: %d %s", mode, response.Code, response.Body.String())
		}
	}
}

// TestWriteReceiptRecoveryAndReceiptAreServedAtV2Alone: the recovery and the write receipt are
// /api/v2 routes, and no /api/v1 path serves either, nor any path named written, so a request to
// one of those paths changes nothing; the /api/v2 paths answer.
func TestWriteReceiptRecoveryAndReceiptAreServedAtV2Alone(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	for _, gone := range []string{
		"/api/v1/messages/%s/deliveries/1/recover",
		"/api/v1/messages/%s/deliveries/1/write-receipts",
		"/api/v1/messages/%s/deliveries/1/written",
		"/api/v2/messages/%s/deliveries/1/written",
	} {
		path := fmt.Sprintf(gone, world.message.ID)
		response := bearerRequest(t, world.handler, http.MethodPost, path,
			map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}})
		if response.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d %s, want 404, a path no route serves", path, response.Code, response.Body.String())
		}
	}
	if got := world.read(t); got.WrittenAt != nil || deref(got.WriteReceipt) != model.WriteReceiptPending {
		t.Fatalf("a path no route serves changed the reservation: %+v", got)
	}
	if recovered := world.accept(t, "recover"); recovered.Answered || deref(recovered.WriteReceipt) != model.WriteReceiptPending {
		t.Fatalf("the /api/v2 recovery = %+v, want the pending acceptance", recovered)
	}
	if written := world.accept(t, "written"); deref(written.WriteReceipt) != model.WriteReceiptWritten || written.WrittenAt == nil {
		t.Fatalf("the /api/v2 write receipt = %+v, want the receipt written", written)
	}
}

func TestWriteReceiptNativeConfirmationDistinguishesMissingMessageFromUnavailableRead(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	// The route's decoder has read the body before its handler runs.
	request := func(id string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set("Authorization", "Bearer agent-token")
		r.SetPathValue("id", id)
		r.SetPathValue("attempt", "1")
		return withDecodedV2(r.WithContext(context.WithValue(t.Context(), resolvedCallerKey{}, resolvedCaller{
			actor: model.Actor{Kind: "session", ID: "s1"},
		})), &v2Request{body: writtenInput{}, bodyRead: true})
	}
	missing := httptest.NewRecorder()
	world.server.writtenDelivery(missing, request("11111111-1111-4111-8111-111111111111"))
	if missing.Code != http.StatusNotFound || decodeBody[struct {
		Code string `json:"code"`
	}](t, missing).Code != "MESSAGE_NOT_FOUND" {
		t.Fatalf("missing native confirmation message: %d %s", missing.Code, missing.Body.String())
	}
	r := request(world.message.ID)
	ctx, cancel := context.WithCancel(r.Context())
	cancel()
	unavailable := httptest.NewRecorder()
	// Bypass the keyed middleware so the unavailable read is the confirmation's own.
	world.server.writtenDelivery(unavailable, r.WithContext(ctx))
	if unavailable.Code < http.StatusInternalServerError {
		t.Fatalf("an unavailable native confirmation read became a final refusal: %d %s", unavailable.Code, unavailable.Body.String())
	}
	if got := world.read(t); deref(got.WriteReceipt) != model.WriteReceiptPending || got.WrittenAt != nil {
		t.Fatalf("an unavailable confirmation changed the reservation: %+v", got)
	}
}

// TestWriteReceiptNativeConfirmationRefusesACallerWithoutABearerBeforeAnyRead holds the write
// receipt to the refusal accept and recover make: a caller with no Authorization header, a
// person's browser among them, is 403 ACCEPT_FORBIDDEN before the route reads the message or the
// attempt, so a message that does not exist is not what refuses it and a database that cannot
// answer is never asked.
func TestWriteReceiptNativeConfirmationRefusesACallerWithoutABearerBeforeAnyRead(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	browser := dispatchRequest(t, world.handler, http.MethodPost,
		"/api/v2/messages/11111111-1111-4111-8111-111111111111/deliveries/1/write-receipts",
		map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}}, "alice")
	if browser.Code != http.StatusForbidden || responseCode(t, browser) != "ACCEPT_FORBIDDEN" {
		t.Fatalf("a browser's native confirmation of a missing message = %d %s, want 403 ACCEPT_FORBIDDEN before the read",
			browser.Code, browser.Body.String())
	}
	for _, authorization := range []string{"", " \t "} {
		r := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{"actor":{"kind":"session","id":"s1"}}`))
		r.Header.Set("Content-Type", "application/json")
		if authorization != "" {
			r.Header.Set("Authorization", authorization)
		}
		r.SetPathValue("id", world.message.ID)
		r.SetPathValue("attempt", "1")
		// The session the body names is resolved and the database is out of reach, so a route that
		// read before it refused would answer 5xx.
		ctx, cancel := context.WithCancel(context.WithValue(t.Context(), resolvedCallerKey{}, resolvedCaller{
			actor: model.Actor{Kind: "session", ID: "s1"},
		}))
		cancel()
		direct := httptest.NewRecorder()
		world.server.writtenDelivery(direct, r.WithContext(ctx))
		if direct.Code != http.StatusForbidden || responseCode(t, direct) != "ACCEPT_FORBIDDEN" {
			t.Fatalf("native confirmation with Authorization %q = %d %s, want 403 ACCEPT_FORBIDDEN before any read",
				authorization, direct.Code, direct.Body.String())
		}
	}
	if got := world.read(t); deref(got.WriteReceipt) != model.WriteReceiptPending || got.WrittenAt != nil {
		t.Fatalf("a caller without a bearer changed the reservation: %+v", got)
	}
}

// relaySend settles attempt claim.attempt of the world's message as the message relay does once
// the listener answered its send with outcome for session: it holds the attempt's delivery intent
// pending under the claim and settles it (settleRelayIntent).
func (w *writeReceiptWorld) relaySend(t *testing.T, claim attemptClaim, session string, outcome sendOutcome) {
	t.Helper()
	intent := model.DeliveryIntent{PostKind: model.IntentPostMessage, PostID: w.message.ID, Target: deref(w.message.Target), Attempt: claim.attempt}
	if err := w.database.Pool.QueryRow(t.Context(), `
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, claimed_at)
		values ($1, $2, $3, $4, $5, $6, 'steer', $7, $8)
		on conflict (post_kind, post_id, target, attempt)
		do update set state = 'pending', settled_at = null, last_error = null, claimed_at = excluded.claimed_at
		returning id::text
	`, intent.PostKind, intent.PostID, intent.Target, intent.Attempt, session, model.IntentReasonDirect,
		fmt.Sprintf("relay-send-%s-%d", w.message.ID, claim.attempt), claim.claimedAt).Scan(&intent.ID); err != nil {
		t.Fatalf("hold the attempt's delivery intent pending: %v", err)
	}
	in := relaySettle{claim: claim, intentState: intentStateForOutcome(outcome), updateAttempt: true, answered: &listenerAnswered{sessionID: &session}}
	in.attemptState, in.failure = deliveryOutcome(outcome.failure, outcome.queued)
	in.envelopeID, in.duplicate = outcome.envelopeID, outcome.duplicate
	relay := &messageRelay{s: w.server, intent: intent, message: w.message, actor: model.Actor{Kind: "user", ID: "alice"}}
	if _, err := w.server.settleRelayIntent(t.Context(), intent, relay, in, model.Fence{}); err != nil {
		t.Fatalf("settle the send: %v", err)
	}
}

func TestWriteReceiptAcceptedTransportFailureRecoversWithoutOverridingAHostOutcome(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"late receipt", "gone", "host error before settle", "host error after settle"} {
		t.Run(outcome, func(t *testing.T) {
			world := newWriteReceiptWorld(t)
			var claimedAt time.Time
			if err := world.database.Pool.QueryRow(t.Context(), `update message_deliveries
				set state = 'pending', envelope_id = null, claimed_at = now()
				where message_id = $1 and attempt = 1 returning claimed_at`, world.message.ID).Scan(&claimedAt); err != nil {
				t.Fatal(err)
			}
			world.accept(t, "required")
			stale := world.due(t)
			// The same text may describe a failed listener call or the session's own refusal.
			const failure = "The input was not accepted."
			refuse := func() {
				response := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/messages/"+world.message.ID+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "error": failure,
				})
				if response.Code != http.StatusOK {
					t.Fatalf("host refusal: %d %s", response.Code, response.Body.String())
				}
			}
			if outcome == "host error before settle" {
				refuse()
			}
			world.relaySend(t, attemptClaim{attempt: 1, claimedAt: claimedAt}, "s1", sendOutcome{failure: failure})
			if outcome == "host error after settle" {
				refuse()
			}
			if outcome == "host error before settle" || outcome == "host error after settle" {
				if recovered := world.accept(t, "recover"); !recovered.Answered || deref(recovered.Error) != failure {
					t.Fatalf("the listener answer replaced the host refusal: %+v", recovered)
				}
				written := world.accept(t, "written")
				if !written.Answered || written.State != model.DeliveryStateFailed || deref(written.Error) != failure ||
					deref(written.WriteReceipt) != model.WriteReceiptWritten || written.WrittenAt == nil {
					t.Fatalf("native evidence replaced the host refusal: %+v", written)
				}
			} else {
				if recovered := world.accept(t, "recover"); recovered.Answered || deref(recovered.WriteReceipt) != model.WriteReceiptPending {
					t.Fatalf("the listener failure suppressed the unwritten Send: %+v", recovered)
				}
				if outcome == "gone" {
					world.listener.Store(0)
					if next, err := world.server.writeReceiptPass(t.Context()); err != nil || !next.IsZero() {
						t.Fatalf("reconcile the listener failure: next %v, error %v", next, err)
					}
					if expired := world.read(t); deref(expired.WriteReceipt) != model.WriteReceiptUnconfirmed ||
						deref(expired.Error) != unconfirmedWriteError || expired.WriteReceiptExpiredAt == nil {
						t.Fatalf("the failed listener answer lost its receipt deadline: %+v", expired)
					}
				}
				written := world.accept(t, "written")
				if written.Answered || written.State != model.DeliveryStateSent || written.Error != nil ||
					deref(written.WriteReceipt) != model.WriteReceiptWritten || written.WrittenAt == nil {
					t.Fatalf("late native evidence did not confirm the accepted Send: %+v", written)
				}
			}
			if err := world.server.reconcileWriteReceipt(t.Context(), stale); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWriteReceiptPastCutsDoNotReadFutureNativeEvidence(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	before := databaseClock(t, world.database)
	awaitDatabasePast(t, world.database, before)
	written := world.accept(t, "written")
	if written.WrittenAt == nil || !written.WrittenAt.After(before) {
		t.Fatalf("native confirmation = %+v, want a write after %v", written, before)
	}
	for _, boundary := range []struct {
		name    string
		cut     time.Time
		receipt string
		written bool
	}{
		{name: "before the write", cut: before, receipt: model.WriteReceiptPending},
		{name: "at written_at", cut: *written.WrittenAt, receipt: model.WriteReceiptWritten, written: true},
	} {
		t.Run(boundary.name, func(t *testing.T) {
			got := readWithdrawnMessage(t, world.handler,
				world.message.ID+"?as_of="+boundary.cut.UTC().Format(time.RFC3339Nano)).Deliveries
			if len(got) != 1 || deref(got[0].WriteReceipt) != boundary.receipt ||
				(got[0].WrittenAt != nil) != boundary.written ||
				boundary.written && !got[0].WrittenAt.Equal(*written.WrittenAt) {
				t.Fatalf("attempt at %v = %+v, want %s with written_at present=%t",
					boundary.cut, got, boundary.receipt, boundary.written)
			}
		})
	}
}

func TestWriteReceiptReschedulingRechecksTheLockedDeadlineAndOutcome(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"still pending", "host error", "written", "withdrawn", "new deadline"} {
		t.Run(outcome, func(t *testing.T) {
			world := newWriteReceiptWorld(t)
			world.accept(t, "required")
			row := world.due(t)
			row.gone = false
			callStore, pid := oneConnectionStore(t, world.server.deps)
			worker := &server{deps: world.server.deps}
			worker.deps.Store = callStore
			hold, err := world.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer hold.Rollback(t.Context())
			if _, err := hold.Exec(t.Context(), `select from message_deliveries
				where message_id = $1 and attempt = 1 for update`, world.message.ID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- worker.reconcileWriteReceipt(t.Context(), row) }()
			if err, early := storetest.WaitForQueuedBehind(t, hold, pid, done); early {
				t.Fatalf("reconciliation answered before waiting on the attempt row: %v", err)
			}
			switch outcome {
			case "host error":
				_, err = hold.Exec(t.Context(), `update message_deliveries
					set state = 'failed', error = 'A concurrent host refusal.' where message_id = $1`, world.message.ID)
			case "written":
				_, err = hold.Exec(t.Context(), `update message_deliveries
					set write_receipt = 'written', written_at = now() where message_id = $1`, world.message.ID)
			case "withdrawn":
				_, err = hold.Exec(t.Context(), `update message_deliveries
					set withdrawn_at = now() where message_id = $1`, world.message.ID)
			case "new deadline":
				_, err = hold.Exec(t.Context(), `update message_deliveries
					set write_receipt_due_at = $2 where message_id = $1`, world.message.ID, row.due.Add(time.Hour))
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := scanMessageDelivery(hold.QueryRow(t.Context(), `select `+messageDeliveryColumns+`
				from message_deliveries where message_id = $1 and attempt = 1`, world.message.ID))
			if err != nil {
				t.Fatal(err)
			}
			if err := hold.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the receipt worker to reconcile the committed row", done); err != nil {
				t.Fatal(err)
			}
			if after := world.read(t); !reflect.DeepEqual(after, before) {
				t.Fatalf("rescheduling replaced %s: before %+v, after %+v", outcome, before, after)
			}
			var deadline *time.Time
			if err := world.database.Pool.QueryRow(t.Context(), `select write_receipt_due_at
				from message_deliveries where message_id = $1 and attempt = 1`, world.message.ID).Scan(&deadline); err != nil {
				t.Fatal(err)
			}
			switch outcome {
			case "still pending":
				if deadline == nil || !deadline.After(row.due) {
					t.Fatalf("pending deadline was not rescheduled: %v, was %v", deadline, row.due)
				}
			case "new deadline":
				if deadline == nil || !deadline.Equal(row.due.Add(time.Hour)) {
					t.Fatalf("rescheduling replaced the concurrent deadline: %v, want %v", deadline, row.due.Add(time.Hour))
				}
			default:
				if deadline != nil {
					t.Fatalf("rescheduling retained an obsolete %s deadline: %v", outcome, deadline)
				}
			}
			if receipts := messageDeliveryReceiptRows(t, world.database, world.message.ID); len(receipts) != 1 ||
				receipts[0] != (deliveryReceipt{Attempt: 1, State: model.DeliveryStateSent}) {
				t.Fatalf("rescheduling appended a receipt: %+v", receipts)
			}
		})
	}
}

// A gone session's attempt whose handoff the session recorded may still be held by that session,
// so the deadline leaves it unfailed, with its pending receipt and no deadline; one whose handoff
// the session records but never recorded was never handed over, and fails unconfirmed as an
// attempt of a session that records no handoff does.
func TestWriteReceiptDeadlineFailsOnlyAGoneAttemptWhoseHandoffIsNotRecorded(t *testing.T) {
	t.Parallel()
	for _, recorded := range []bool{true, false} {
		t.Run(map[bool]string{true: "recorded", false: "never recorded"}[recorded], func(t *testing.T) {
			world := newWriteReceiptWorld(t)
			if accepted := world.accept(t, "handoff"); deref(accepted.Handoff) != model.HandoffPending || accepted.HandedOverAt != nil {
				t.Fatalf("handoff-recording accept = %+v", accepted)
			}
			if recorded {
				world.accept(t, "handoffs")
			}
			world.listener.Store(0)
			if err := world.server.reconcileWriteReceipt(t.Context(), world.due(t)); err != nil {
				t.Fatal(err)
			}
			got := world.read(t)
			var due *time.Time
			if err := world.database.Pool.QueryRow(t.Context(), `select write_receipt_due_at from message_deliveries
				where message_id = $1 and attempt = 1`, world.message.ID).Scan(&due); err != nil {
				t.Fatal(err)
			}
			if recorded {
				if deref(got.WriteReceipt) != model.WriteReceiptPending || got.State == model.DeliveryStateFailed ||
					got.WriteReceiptExpiredAt != nil || got.Error != nil || due != nil || deref(got.Handoff) != model.HandoffRecorded {
					t.Fatalf("a gone session's recorded handoff = %+v, deadline %v; want it pending, unfailed and with no deadline", got, due)
				}
				return
			}
			if deref(got.WriteReceipt) != model.WriteReceiptUnconfirmed || got.State != model.DeliveryStateFailed ||
				got.WriteReceiptExpiredAt == nil || deref(got.Error) != unconfirmedWriteError {
				t.Fatalf("a gone session's handoff never recorded = %+v, want it failed unconfirmed", got)
			}
		})
	}
}

// The handoffs route records the accepting session's handoff once; another session, a cookie
// caller and an attempt nobody accepted are refused, a repeat keeps the first time, and a settled
// attempt is answered as it stands. handoff=required on an accept needs write_receipt=required.
func TestTheHandoffRouteRecordsTheAcceptingSessionsHandoffOnce(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	path := fmt.Sprintf("/api/v2/messages/%s/deliveries/1/handoffs", world.message.ID)
	session := world.message.Deliveries[0].SessionID
	if early := bearerRequest(t, world.handler, http.MethodPost, path, map[string]any{
		"actor": map[string]any{"kind": "session", "id": session},
	}); early.Code != http.StatusForbidden || decodeBody[map[string]any](t, early)["code"] != "ACCEPT_FORBIDDEN" {
		t.Fatalf("handoff of an attempt nobody accepted: %d %s", early.Code, early.Body.String())
	}
	alone := bearerRequest(t, world.handler, http.MethodPost,
		fmt.Sprintf("/api/v1/messages/%s/deliveries/1/accept?handoff=required", world.message.ID),
		map[string]any{"actor": map[string]any{"kind": "session", "id": session}})
	if alone.Code != http.StatusBadRequest || decodeBody[map[string]any](t, alone)["code"] != "MESSAGE_INPUT" {
		t.Fatalf("handoff=required without write_receipt=required: %d %s", alone.Code, alone.Body.String())
	}
	world.accept(t, "handoff")
	if other := bearerRequest(t, world.handler, http.MethodPost, path, map[string]any{
		"actor": map[string]any{"kind": "session", "id": "another-session"},
	}); other.Code != http.StatusForbidden {
		t.Fatalf("handoff by another session: %d %s", other.Code, other.Body.String())
	}
	if cookie := dispatchRequest(t, world.handler, http.MethodPost, path, map[string]any{
		"actor": map[string]any{"kind": "session", "id": session},
	}, "alice"); cookie.Code != http.StatusForbidden {
		t.Fatalf("handoff by a cookie caller: %d %s", cookie.Code, cookie.Body.String())
	}
	first := world.accept(t, "handoffs")
	if deref(first.Handoff) != model.HandoffRecorded || first.HandedOverAt == nil || first.Answered {
		t.Fatalf("recorded handoff = %+v", first)
	}
	again := world.accept(t, "handoffs")
	if again.HandedOverAt == nil || !again.HandedOverAt.Equal(*first.HandedOverAt) {
		t.Fatalf("a repeated handoff moved its time: first %+v, again %+v", first, again)
	}
	if got := world.read(t); deref(got.Handoff) != model.HandoffRecorded || got.HandedOverAt == nil || !got.HandedOverAt.Equal(*first.HandedOverAt) {
		t.Fatalf("stored handoff = %+v", got)
	}
}

// A handoff clear puts a recorded attempt back to a handoff not recorded, so the deadline fails it
// unconfirmed once its session is gone. A clear before the deadline keeps the due time the accept
// set; a clear after a gone session's deadline left the recorded attempt with none sets one at
// once, which the next pass reads.
func TestTheHandoffClearLetsTheDeadlineFailAGoneSessionsAttempt(t *testing.T) {
	t.Parallel()
	for _, lapsed := range []bool{false, true} {
		t.Run(map[bool]string{false: "before the deadline", true: "after the deadline passed"}[lapsed], func(t *testing.T) {
			world := newWriteReceiptWorld(t)
			world.accept(t, "handoff")
			world.accept(t, "handoffs")
			// age moves a due time a day back, as the clock would, and leaves none as none.
			age := func() {
				t.Helper()
				if _, err := world.database.Pool.Exec(t.Context(), `update message_deliveries
					set write_receipt_due_at = write_receipt_due_at - interval '1 day'
					where message_id = $1 and attempt = 1`, world.message.ID); err != nil {
					t.Fatal(err)
				}
			}
			pass := func() {
				t.Helper()
				if _, err := world.server.writeReceiptPass(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if lapsed {
				world.listener.Store(0)
				age()
				pass()
				if got, due := world.read(t), world.deadline(t); deref(got.Handoff) != model.HandoffRecorded ||
					got.State == model.DeliveryStateFailed || due != nil {
					t.Fatalf("the recorded attempt past its gone session's deadline = %+v, deadline %v; want it recorded, unfailed and with no deadline", got, due)
				}
				world.listener.Store(1)
			}
			before := world.deadline(t)
			if !lapsed && before == nil {
				t.Fatal("the accept set no deadline")
			}
			cleared := world.accept(t, "handoff-clears")
			if deref(cleared.Handoff) != model.HandoffPending || cleared.HandedOverAt != nil || cleared.Answered {
				t.Fatalf("the clear answered %+v, want handoff pending with no handed_over_at, unanswered", cleared)
			}
			switch after := world.deadline(t); {
			case after == nil:
				t.Errorf("the clear left the attempt with no deadline (before it: %v)", before)
			case before != nil && !after.Equal(*before):
				t.Errorf("the clear moved the deadline from %v to %v", before, after)
			}
			world.listener.Store(0)
			if !lapsed {
				age()
			}
			pass()
			if got := world.read(t); deref(got.WriteReceipt) != model.WriteReceiptUnconfirmed || got.State != model.DeliveryStateFailed ||
				got.WriteReceiptExpiredAt == nil || deref(got.Error) != unconfirmedWriteError || deref(got.Handoff) != model.HandoffPending {
				t.Fatalf("the cleared attempt past its gone session's deadline = %+v, want it failed unconfirmed", got)
			}
		})
	}
}

// Dispatch refuses a clear where it knows the attempt is past its handoff: a written or taken
// receipt, a stored reply, a withdrawal or a host failure. The clear then answers the attempt as it
// stands, with its record and its deadline kept.
func TestTheHandoffClearAnswersAnAttemptPastItsHandoffAsItStands(t *testing.T) {
	t.Parallel()
	session := map[string]any{"kind": "session", "id": "s1"}
	for _, test := range []struct {
		name     string
		answered bool
		settle   func(t *testing.T, world *writeReceiptWorld)
	}{
		{name: "a written receipt", settle: func(t *testing.T, world *writeReceiptWorld) { world.accept(t, "written") }},
		{name: "a taken receipt", settle: func(t *testing.T, world *writeReceiptWorld) {
			path := fmt.Sprintf("/api/v2/messages/%s/deliveries/1/write-receipts", world.message.ID)
			response := bearerRequest(t, world.handler, http.MethodPost, path, map[string]any{
				"actor": session, "taken": map[string]any{"reason": "row_unsaved"},
			})
			if response.Code != http.StatusOK {
				t.Fatalf("taken report: %d %s", response.Code, response.Body.String())
			}
		}},
		{name: "a stored reply", answered: true, settle: func(t *testing.T, world *writeReceiptWorld) {
			if response := replyTo(t, world.handler, world.message.ID, "Done."); response.Code != http.StatusCreated {
				t.Fatalf("reply: %d %s", response.Code, response.Body.String())
			}
		}},
		{name: "a withdrawal", answered: true, settle: func(t *testing.T, world *writeReceiptWorld) {
			// The columns a Stop's withdrawal writes (recordWithdrawals).
			if _, err := world.database.Pool.Exec(t.Context(), `update message_deliveries
				set withdrawn_at = now(), write_receipt_due_at = null, held_reason = null, held_at = null
				where message_id = $1 and attempt = 1`, world.message.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a host failure", answered: true, settle: func(t *testing.T, world *writeReceiptWorld) {
			response := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/messages/"+world.message.ID+"/reply", map[string]any{
				"actor": session, "attempt": 1, "error": "The host refused this input.",
			})
			if response.Code != http.StatusOK {
				t.Fatalf("host refusal: %d %s", response.Code, response.Body.String())
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			world := newWriteReceiptWorld(t)
			world.accept(t, "handoff")
			recorded := world.accept(t, "handoffs")
			test.settle(t, world)
			before, due := world.read(t), world.deadline(t)
			cleared := world.accept(t, "handoff-clears")
			if deref(cleared.Handoff) != model.HandoffRecorded || cleared.HandedOverAt == nil ||
				!cleared.HandedOverAt.Equal(*recorded.HandedOverAt) || cleared.Answered != test.answered ||
				cleared.State != before.State || deref(cleared.WriteReceipt) != deref(before.WriteReceipt) {
				t.Fatalf("the clear after %s answered %+v, want the attempt as it stands, %+v, with its record and answered=%t",
					test.name, cleared, before, test.answered)
			}
			if after := world.read(t); !reflect.DeepEqual(after, before) {
				t.Fatalf("the clear after %s changed the attempt: before %+v, after %+v", test.name, before, after)
			}
			if after := world.deadline(t); (after == nil) != (due == nil) || after != nil && !after.Equal(*due) {
				t.Fatalf("the clear after %s moved the deadline from %v to %v", test.name, due, after)
			}
		})
	}
}

// The clear route takes only the accepting session's clear: an attempt nobody accepted, another
// session and a cookie caller are 403 ACCEPT_FORBIDDEN and change nothing. A clear of an attempt
// with no record, a session's that records no handoffs among them, and a repeat answer the attempt
// as it stands. A clear appends the attempt's receipt, so an open view reads it, and the next
// record records again.
func TestTheHandoffClearRouteTakesOnlyTheAcceptingSessionsClear(t *testing.T) {
	t.Parallel()
	t.Run("a session that records its handoffs", func(t *testing.T) {
		t.Parallel()
		world := newWriteReceiptWorld(t)
		path := fmt.Sprintf("/api/v2/messages/%s/deliveries/1/handoff-clears", world.message.ID)
		forbidden := func(what string, response *httptest.ResponseRecorder) {
			t.Helper()
			if response.Code != http.StatusForbidden || responseCode(t, response) != "ACCEPT_FORBIDDEN" {
				t.Fatalf("%s: %d %s, want 403 ACCEPT_FORBIDDEN", what, response.Code, response.Body.String())
			}
		}
		forbidden("a clear of an attempt nobody accepted", bearerRequest(t, world.handler, http.MethodPost, path, map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"},
		}))
		world.accept(t, "handoff")
		due := world.deadline(t)
		if unrecorded := world.accept(t, "handoff-clears"); deref(unrecorded.Handoff) != model.HandoffPending ||
			unrecorded.HandedOverAt != nil || unrecorded.Answered {
			t.Fatalf("a clear of an attempt with no record answered %+v, want it as it stands", unrecorded)
		}
		if after := world.deadline(t); due == nil || after == nil || !after.Equal(*due) {
			t.Fatalf("a clear of an attempt with no record moved its deadline from %v to %v", due, after)
		}
		recorded := world.accept(t, "handoffs")
		forbidden("another session's clear", bearerRequest(t, world.handler, http.MethodPost, path, map[string]any{
			"actor": map[string]any{"kind": "session", "id": "another-session"},
		}))
		forbidden("a cookie caller's clear", dispatchRequest(t, world.handler, http.MethodPost, path, map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"},
		}, "alice"))
		if got := world.read(t); deref(got.Handoff) != model.HandoffRecorded || got.HandedOverAt == nil ||
			!got.HandedOverAt.Equal(*recorded.HandedOverAt) {
			t.Fatalf("a refused clear changed the record: %+v", got)
		}
		world.accept(t, "handoff-clears")
		var handoff, handedOverAt *string
		if err := world.database.Pool.QueryRow(t.Context(), `select payload ->> 'handoff', payload ->> 'handed_over_at'
			from events where type = 'message.delivery' and payload ->> 'message_id' = $1
			order by id desc limit 1`, world.message.ID).Scan(&handoff, &handedOverAt); err != nil {
			t.Fatal(err)
		}
		if deref(handoff) != model.HandoffPending || handedOverAt != nil {
			t.Fatalf("the clear's receipt carries handoff %v at %v, want pending with no time", handoff, handedOverAt)
		}
		cleared := world.read(t)
		if again := world.accept(t, "handoff-clears"); deref(again.Handoff) != model.HandoffPending || again.HandedOverAt != nil {
			t.Fatalf("a repeated clear answered %+v", again)
		}
		if got := world.read(t); !reflect.DeepEqual(got, cleared) {
			t.Fatalf("a repeated clear changed the attempt: first %+v, after %+v", cleared, got)
		}
		if again := world.accept(t, "handoffs"); deref(again.Handoff) != model.HandoffRecorded || again.HandedOverAt == nil ||
			again.HandedOverAt.Before(*recorded.HandedOverAt) {
			t.Fatalf("the record after a clear answered %+v, want it recorded again", again)
		}
	})
	t.Run("a session that records no handoffs", func(t *testing.T) {
		t.Parallel()
		world := newWriteReceiptWorld(t)
		world.accept(t, "required")
		if cleared := world.accept(t, "handoff-clears"); cleared.Handoff != nil || cleared.HandedOverAt != nil {
			t.Fatalf("a clear of an attempt whose session records no handoffs answered %+v, want no handoff", cleared)
		}
		if got := world.read(t); got.Handoff != nil {
			t.Fatalf("a clear gave an attempt whose session records no handoffs the handoff %q", *got.Handoff)
		}
	})
}

// A taken report stores write_receipt taken with what the session knows of its take; a malformed
// report is refused and changes nothing; a written receipt replaces the taken one, and a later
// taken report never replaces a written one.
func TestWriteReceiptTakenReportIsReplacedByWrittenAndNeverReplacesIt(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "handoff")
	path := fmt.Sprintf("/api/v2/messages/%s/deliveries/1/write-receipts", world.message.ID)
	actor := map[string]any{"kind": "session", "id": world.message.Deliveries[0].SessionID}
	post := func(taken map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return bearerRequest(t, world.handler, http.MethodPost, path, map[string]any{"actor": actor, "taken": taken})
	}
	for _, bad := range []map[string]any{
		{"reason": "guessed"},
		{"reason": "row_unsaved", "tools": []string{"Bash"}},
		{"reason": "turn_incomplete"},
		{"reason": "turn_incomplete", "tool_record": "named"},
		{"reason": "turn_incomplete", "tool_record": "none", "tools": []string{"Bash"}},
		{"reason": "turn_incomplete", "tool_record": "named", "tools": []string{""}},
	} {
		if response := post(bad); response.Code != http.StatusBadRequest {
			t.Fatalf("malformed taken %v: %d %s", bad, response.Code, response.Body.String())
		}
	}
	if got := world.read(t); deref(got.WriteReceipt) != model.WriteReceiptPending || got.Taken != nil {
		t.Fatalf("a refused taken report changed the attempt: %+v", got)
	}
	incomplete := map[string]any{"reason": "turn_incomplete", "tool_record": "named", "tools": []string{"Bash", "Read"},
		"turn_ended": true, "history_lost": true}
	reported := post(incomplete)
	if reported.Code != http.StatusOK {
		t.Fatalf("taken report: %d %s", reported.Code, reported.Body.String())
	}
	want := model.DeliveryTake{Reason: model.TakenTurnIncomplete, ToolRecord: model.TakenToolsNamed, Tools: []string{"Bash", "Read"},
		TurnEnded: true, HistoryLost: true}
	if got := decodeBody[acceptedDelivery](t, reported); deref(got.WriteReceipt) != model.WriteReceiptTaken ||
		got.WrittenAt != nil || got.Taken == nil || !reflect.DeepEqual(*got.Taken, want) || got.Answered {
		t.Fatalf("taken report answer = %+v", got)
	}
	if got := world.read(t); deref(got.WriteReceipt) != model.WriteReceiptTaken || got.Taken == nil || !reflect.DeepEqual(*got.Taken, want) {
		t.Fatalf("stored taken report = %+v", got)
	}
	written := world.accept(t, "written")
	if deref(written.WriteReceipt) != model.WriteReceiptWritten || written.WrittenAt == nil || written.Taken != nil {
		t.Fatalf("a written receipt after a taken one = %+v", written)
	}
	if late := post(map[string]any{"reason": "row_unsaved"}); late.Code != http.StatusOK {
		t.Fatalf("taken report after written: %d %s", late.Code, late.Body.String())
	}
	if got := world.read(t); deref(got.WriteReceipt) != model.WriteReceiptWritten || got.Taken != nil || got.WrittenAt == nil {
		t.Fatalf("a taken report replaced a written receipt: %+v", got)
	}
}
