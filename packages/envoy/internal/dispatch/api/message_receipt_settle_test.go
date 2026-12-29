package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type receiptListener struct {
	mu    sync.Mutex
	state string
}

func (l *receiptListener) set(state string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.state = state
}

func (l *receiptListener) serve(t *testing.T) string {
	live := true
	sent := []map[string]any{}
	delivery := sessionListenerHandler(t, &live, &sent)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/s1" {
			delivery(w, r)
			return
		}
		l.mu.Lock()
		state := l.state
		l.mu.Unlock()
		switch state {
		case "live":
			delivery(w, r)
		case "missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session s1"}`))
		case "down":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"the message bus is down"}`))
		default:
			_, _ = fmt.Fprintf(w, `{"session_id":"s1","title":"planner","dir":"/w/legion","machine_id":"m1","roles":[],"capabilities":["aside"],"last_seen":42,"state":%q}`, state)
		}
	}))
	testcleanup.Add(t, server.Close)
	return server.URL
}

type receiptRig struct {
	handler   http.Handler
	database  *store.Store
	served    *server
	listener  *receiptListener
	messageID string
}

func acceptedWithAPromise(t *testing.T) receiptRig {
	t.Helper()
	listener := &receiptListener{state: "live"}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.serve(t)})
	created := postAgentMessage(t, handler, "s1", map[string]any{"body": "Where is the dashboard?", "delivery": "aside"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
	}
	root := decodeBody[model.Message](t, created)
	awaitIntentsSettled(t, database, root.ID)
	accepted := putDeliveryState(t, handler, root.ID, 1, map[string]any{
		"state": "accepted", "actor": receiptActor("s1"), "write_receipt": "required",
	})
	if accepted.Code != http.StatusOK || receiptOf(decodeBody[receiptAttempt](t, accepted)) != "pending" {
		t.Fatalf("accept with a promise: status=%d body=%s, want write_receipt pending", accepted.Code, accepted.Body.String())
	}
	return receiptRig{handler: handler, database: database, served: served, listener: listener, messageID: root.ID}
}

func (r receiptRig) promisedAnHourAgo(t *testing.T) {
	t.Helper()
	tag, err := r.database.Pool.Exec(context.Background(), `
		update message_deliveries set write_receipt_at = now() - interval '1 hour'
		where message_id = $1 and attempt = 1 and write_receipt is not null
	`, r.messageID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("date the receipt an hour back: %v, %d rows", err, tag.RowsAffected())
	}
}

func (r receiptRig) settle(t *testing.T) {
	t.Helper()
	if err := r.served.settleOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("settle owed deliveries: %v", err)
	}
}

func (r receiptRig) receipt(t *testing.T) string {
	t.Helper()
	return receiptOf(readAttempt(t, r.handler, r.messageID, "s1"))
}

func (r receiptRig) report(t *testing.T, state, session string) receiptAttempt {
	t.Helper()
	answer := putDeliveryState(t, r.handler, r.messageID, 1, map[string]any{"state": state, "actor": receiptActor(session)})
	if answer.Code != http.StatusOK {
		t.Fatalf("the session's %s report: status=%d body=%s", state, answer.Code, answer.Body.String())
	}
	return decodeBody[receiptAttempt](t, answer)
}

func (r receiptRig) receiptEvents(t *testing.T) []string {
	t.Helper()
	events := []string{}
	for _, event := range writtenEvents(t, r.database, r.messageID) {
		events = append(events, fmt.Sprint(event["write_receipt"]))
	}
	return events
}

// The issue's first case: a Send the session accepted and never took, which the session itself
// reports not in its conversation, reads not delivered, and stays so.
func TestAnUntakenSendTheSessionReportsNotWrittenReadsNotDelivered(t *testing.T) {
	t.Parallel()
	rig := acceptedWithAPromise(t)

	refused := putDeliveryState(t, rig.handler, rig.messageID, 1, map[string]any{"state": "not_written", "actor": receiptActor("s2")})
	if refused.Code != http.StatusForbidden || responseCode(t, refused) != "ACCEPT_FORBIDDEN" {
		t.Fatalf("not_written from another session: status=%d body=%s, want 403 ACCEPT_FORBIDDEN", refused.Code, refused.Body.String())
	}
	if got := rig.report(t, "not_written", "s1"); receiptOf(got) != "not_written" || got.WriteReceiptAt == nil {
		t.Fatalf("the not_written report answered %+v, want not_written with its time", got)
	}
	rig.listener.set("gone")
	rig.promisedAnHourAgo(t)
	rig.settle(t)
	if got := rig.report(t, "written", "s1"); receiptOf(got) != "not_written" {
		t.Fatalf("a written report after not_written answered %s, want not_written kept", receiptOf(got))
	}
	if got := rig.receipt(t); got != "not_written" {
		t.Fatalf("the untaken Send reads %s, want not_written", got)
	}
	if events := rig.receiptEvents(t); fmt.Sprint(events) != "[not_written]" {
		t.Fatalf("message.written events = %v, want the one not_written", events)
	}
}

// The issue's second case: a Send the session took, with its receipt stored before the session
// ended, stays delivered after the session is gone.
func TestASendWrittenBeforeTheSessionEndedStaysDelivered(t *testing.T) {
	t.Parallel()
	rig := acceptedWithAPromise(t)
	rig.report(t, "written", "s1")
	rig.listener.set("gone")
	rig.promisedAnHourAgo(t)
	rig.settle(t)
	if got := rig.report(t, "not_written", "s1"); receiptOf(got) != "written" {
		t.Fatalf("a not_written report after written answered %s, want written kept", receiptOf(got))
	}
	if got := rig.receipt(t); got != "written" {
		t.Fatalf("the taken Send reads %s after its session ended, want written", got)
	}
	if events := rig.receiptEvents(t); fmt.Sprint(events) != "[written]" {
		t.Fatalf("message.written events = %v, want the one written", events)
	}
}

// The issue's third case: a session that wrote the row and was killed before its receipt was
// stored leaves the promise open. Dispatch cannot tell that from a Send never taken, so once the
// session is gone the Send reads unconfirmed, never not delivered; while the session may still
// answer, or the listener cannot be asked, nothing is settled. The session's own receipt, when it
// starts again and finds its row, replaces unconfirmed.
func TestAPromiseOpenWhenTheSessionIsGoneReadsUnconfirmedUntilTheSessionReports(t *testing.T) {
	t.Parallel()
	rig := acceptedWithAPromise(t)
	rig.promisedAnHourAgo(t)
	for _, state := range []string{"live", "unresponsive", "down"} {
		rig.listener.set(state)
		rig.settle(t)
		if got := rig.receipt(t); got != "pending" {
			t.Fatalf("with the listener answering %s the Send reads %s, want pending", state, got)
		}
	}
	rig.listener.set("gone")
	rig.settle(t)
	if got := rig.receipt(t); got != "unconfirmed" {
		t.Fatalf("with the session gone the Send reads %s, want unconfirmed", got)
	}
	rig.settle(t)
	if events := rig.receiptEvents(t); fmt.Sprint(events) != "[unconfirmed]" {
		t.Fatalf("message.written events = %v, want one unconfirmed", events)
	}
	if got := rig.report(t, "written", "s1"); receiptOf(got) != "written" {
		t.Fatalf("the restarted session's receipt answered %s, want written", receiptOf(got))
	}
	if events := rig.receiptEvents(t); fmt.Sprint(events) != "[unconfirmed written]" {
		t.Fatalf("message.written events = %v, want unconfirmed then written", events)
	}
}

// The plan's fourth case: a session the listener no longer knows at all reads as gone, a promise
// younger than the grace is left alone, and the session's own not_written report, once it can
// show the Send cannot come back, replaces unconfirmed.
func TestAPromiseOfASessionTheListenerDoesNotKnowIsUnconfirmedAfterTheGrace(t *testing.T) {
	t.Parallel()
	rig := acceptedWithAPromise(t)
	rig.listener.set("missing")
	rig.settle(t)
	if got := rig.receipt(t); got != "pending" {
		t.Fatalf("a promise younger than the grace reads %s after a pass, want pending", got)
	}
	rig.promisedAnHourAgo(t)
	rig.settle(t)
	if got := rig.receipt(t); got != "unconfirmed" {
		t.Fatalf("the Send of a session the listener does not know reads %s, want unconfirmed", got)
	}
	var payload json.RawMessage
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select payload from events where type = 'message.written' and payload ->> 'message_id' = $1
	`, rig.messageID).Scan(&payload); err != nil {
		t.Fatalf("read the unconfirmed event: %v", err)
	}
	var event map[string]any
	if err := json.Unmarshal(payload, &event); err != nil || event["session_id"] != "s1" ||
		event["target"] != "session:s1" || event["write_receipt"] != "unconfirmed" {
		t.Fatalf("the unconfirmed event = %s, want attempt 1 of s1 unconfirmed with the conversation's target", payload)
	}
	if got := rig.report(t, "not_written", "s1"); receiptOf(got) != "not_written" {
		t.Fatalf("the session's not_written report answered %s, want not_written", receiptOf(got))
	}
}
