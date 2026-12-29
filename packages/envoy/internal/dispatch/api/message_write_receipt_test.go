package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type receiptAttempt struct {
	Attempt        int        `json:"attempt"`
	SessionID      string     `json:"session_id"`
	State          string     `json:"state"`
	AcceptedAt     *time.Time `json:"accepted_at"`
	WriteReceipt   *string    `json:"write_receipt"`
	WriteReceiptAt *time.Time `json:"write_receipt_at"`
}

func putDeliveryState(t *testing.T, handler http.Handler, messageID string, attempt int, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return bearerRequest(t, handler, http.MethodPut, fmt.Sprintf("/api/v2/messages/%s/deliveries/%d/state", messageID, attempt), body)
}

func receiptActor(session string) map[string]any {
	return map[string]any{"kind": "session", "id": session}
}

func readAttempt(t *testing.T, handler http.Handler, messageID string, session string) receiptAttempt {
	t.Helper()
	read := bearerRequest(t, handler, http.MethodGet, "/api/v1/messages/"+messageID+"?session="+session, nil)
	var thread struct {
		Message struct {
			Deliveries []receiptAttempt `json:"deliveries"`
		} `json:"message"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &thread); err != nil || len(thread.Message.Deliveries) != 1 {
		t.Fatalf("thread read: status=%d body=%s", read.Code, read.Body.String())
	}
	return thread.Message.Deliveries[0]
}

func writtenEvents(t *testing.T, database *store.Store, messageID string) []map[string]any {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select payload from events where type = 'message.written' and payload ->> 'message_id' = $1 order by id
	`, messageID)
	if err != nil {
		t.Fatalf("read message.written events: %v", err)
	}
	defer rows.Close()
	events := []map[string]any{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan message.written event: %v", err)
		}
		event := map[string]any{}
		if err := json.Unmarshal(payload, &event); err != nil {
			t.Fatalf("decode message.written payload: %v", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read message.written events: %v", err)
	}
	return events
}

func receiptOf(attempt receiptAttempt) string {
	if attempt.WriteReceipt == nil {
		return "<null>"
	}
	return *attempt.WriteReceipt
}

// An accept that promises a receipt holds the attempt pending; the accepting session's receipt
// then records that the message's row is saved in its conversation, once, and tells the page.
func TestAnAcceptThatPromisesAReceiptIsPendingUntilTheSessionReportsTheRowWritten(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := directConversationFrom(t, "alice")

	accepted := putDeliveryState(t, handler, root.ID, 1, map[string]any{
		"state": "accepted", "actor": receiptActor("s1"), "write_receipt": "required",
	})
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept with write_receipt required: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	pending := decodeBody[receiptAttempt](t, accepted)
	if receiptOf(pending) != "pending" || pending.WriteReceiptAt == nil || pending.State != "sent" {
		t.Fatalf("the accept answered %+v, want write_receipt pending with its time, the attempt still sent", pending)
	}
	if got := readAttempt(t, handler, root.ID, "s1"); receiptOf(got) != "pending" {
		t.Fatalf("the thread reads attempt 1's write_receipt as %s, want pending", receiptOf(got))
	}
	if events := writtenEvents(t, database, root.ID); len(events) != 0 {
		t.Fatalf("the accept appended message.written %v, want none before a receipt", events)
	}

	written := putDeliveryState(t, handler, root.ID, 1, map[string]any{"state": "written", "actor": receiptActor("s1")})
	if written.Code != http.StatusOK {
		t.Fatalf("the session's written receipt: status=%d body=%s", written.Code, written.Body.String())
	}
	stored := decodeBody[receiptAttempt](t, written)
	if receiptOf(stored) != "written" || stored.WriteReceiptAt == nil || stored.WriteReceiptAt.Before(*pending.WriteReceiptAt) ||
		stored.State != "sent" || stored.AcceptedAt == nil || !stored.AcceptedAt.Equal(*pending.AcceptedAt) {
		t.Fatalf("the receipt answered %+v, want write_receipt written at or after %v, state and accept unchanged", stored, pending.WriteReceiptAt)
	}
	if got := readAttempt(t, handler, root.ID, "s1"); receiptOf(got) != "written" || got.WriteReceiptAt == nil ||
		!got.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
		t.Fatalf("the thread reads attempt 1 as %+v, want write_receipt written at %v", got, stored.WriteReceiptAt)
	}
	events := writtenEvents(t, database, root.ID)
	if len(events) != 1 {
		t.Fatalf("message.written events = %v, want one", events)
	}
	if events[0]["write_receipt"] != "written" || events[0]["session_id"] != "s1" || events[0]["attempt"] != float64(1) ||
		events[0]["target"] != "session:s1" || events[0]["write_receipt_at"] == nil {
		t.Fatalf("message.written = %v, want attempt 1 of s1 written, with its time and the conversation's target", events[0])
	}

	again := putDeliveryState(t, handler, root.ID, 1, map[string]any{"state": "written", "actor": receiptActor("s1")})
	if again.Code != http.StatusOK {
		t.Fatalf("the same receipt again: status=%d body=%s, want 200", again.Code, again.Body.String())
	}
	if repeated := decodeBody[receiptAttempt](t, again); receiptOf(repeated) != "written" ||
		repeated.WriteReceiptAt == nil || !repeated.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
		t.Fatalf("the repeat answered %+v, want the first receipt's time %v, unwritten", repeated, stored.WriteReceiptAt)
	}
	if after := writtenEvents(t, database, root.ID); len(after) != 1 {
		t.Fatalf("the repeated receipt left %d message.written events, want the first one only", len(after))
	}
}

// A plugin that predates receipts accepts with no write_receipt member: its attempt stays
// unknown, null, which no reader takes as written or as not written. A repeat that adds the
// promise is refused and leaves it null. A receipt the session sends later is still the truth
// and is stored.
func TestAnAcceptWithoutTheReceiptMemberLeavesTheReceiptUnknown(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := directConversationFrom(t, "alice")

	accepted := acceptDelivery(t, handler, root.ID, 1, "s1")
	if accepted.Code != http.StatusOK {
		t.Fatalf("an older plugin's accept: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	if attempt := decodeBody[receiptAttempt](t, accepted); attempt.WriteReceipt != nil || attempt.WriteReceiptAt != nil ||
		attempt.AcceptedAt == nil {
		t.Fatalf("an older plugin's accept answered %+v, want it accepted with write_receipt and its time null", attempt)
	}
	if got := readAttempt(t, handler, root.ID, "s1"); got.WriteReceipt != nil || got.WriteReceiptAt != nil {
		t.Fatalf("the thread reads attempt 1 as %+v, want write_receipt null", got)
	}
	if events := writtenEvents(t, database, root.ID); len(events) != 0 {
		t.Fatalf("an accept without a promise appended message.written %v", events)
	}
	late := putDeliveryState(t, handler, root.ID, 1, map[string]any{
		"state": "accepted", "actor": receiptActor("s1"), "write_receipt": "required",
	})
	if late.Code != http.StatusConflict || responseCode(t, late) != "ACCEPT_ALREADY_ACCEPTED" {
		t.Fatalf("a repeat that adds the promise: status=%d body=%s, want 409 ACCEPT_ALREADY_ACCEPTED", late.Code, late.Body.String())
	}
	if got := readAttempt(t, handler, root.ID, "s1"); got.WriteReceipt != nil {
		t.Fatalf("a refused repeat that adds the promise left attempt 1 as %+v, want write_receipt null", got)
	}

	written := putDeliveryState(t, handler, root.ID, 1, map[string]any{"state": "written", "actor": receiptActor("s1")})
	if written.Code != http.StatusOK {
		t.Fatalf("a receipt for an attempt accepted with no promise: status=%d body=%s, want 200", written.Code, written.Body.String())
	}
	if got := decodeBody[receiptAttempt](t, written); receiptOf(got) != "written" || got.WriteReceiptAt == nil {
		t.Fatalf("the receipt answered %+v, want write_receipt written", got)
	}
}

// The plugins accept through the /api/v1 route, which takes the same promise.
func TestTheV1AcceptTakesTheReceiptPromise(t *testing.T) {
	t.Parallel()
	handler, _, root, _, _ := directConversationFrom(t, "alice")

	accepted := bearerRequest(t, handler, http.MethodPost, fmt.Sprintf("/api/v1/messages/%s/deliveries/1/accept", root.ID), map[string]any{
		"actor": receiptActor("s1"), "write_receipt": "required",
	})
	if accepted.Code != http.StatusOK {
		t.Fatalf("a v1 accept with write_receipt required: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	if got := decodeBody[receiptAttempt](t, accepted); receiptOf(got) != "pending" || got.WriteReceiptAt == nil {
		t.Fatalf("the v1 accept answered %+v, want write_receipt pending", got)
	}
}

// Only the session that accepted the attempt reports its row, and only after the accept; a
// promise names one value, required.
func TestAReceiptIsRefusedFromAnotherSessionBeforeTheAcceptAndForAnUnknownPromise(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := directConversationFrom(t, "alice")

	early := putDeliveryState(t, handler, root.ID, 1, map[string]any{"state": "written", "actor": receiptActor("s1")})
	if early.Code != http.StatusConflict || responseCode(t, early) != "WRITE_RECEIPT_UNACCEPTED" {
		t.Fatalf("a receipt before any accept: status=%d body=%s, want 409 WRITE_RECEIPT_UNACCEPTED", early.Code, early.Body.String())
	}
	for _, accept := range []struct {
		name string
		path string
		body map[string]any
	}{
		{"v2", fmt.Sprintf("/api/v2/messages/%s/deliveries/1/state", root.ID),
			map[string]any{"state": "accepted", "actor": receiptActor("s1"), "write_receipt": "maybe"}},
		{"v1", fmt.Sprintf("/api/v1/messages/%s/deliveries/1/accept", root.ID),
			map[string]any{"actor": receiptActor("s1"), "write_receipt": "maybe"}},
	} {
		method := http.MethodPut
		if accept.name == "v1" {
			method = http.MethodPost
		}
		refused := bearerRequest(t, handler, method, accept.path, accept.body)
		if refused.Code != http.StatusBadRequest || responseCode(t, refused) != "WRITE_RECEIPT_INPUT" {
			t.Fatalf("a %s accept promising %q: status=%d body=%s, want 400 WRITE_RECEIPT_INPUT",
				accept.name, accept.body["write_receipt"], refused.Code, refused.Body.String())
		}
	}
	if got := readAttempt(t, handler, root.ID, "s1"); got.AcceptedAt != nil {
		t.Fatalf("a refused accept accepted attempt 1: %+v", got)
	}

	accepted := putDeliveryState(t, handler, root.ID, 1, map[string]any{
		"state": "accepted", "actor": receiptActor("s1"), "write_receipt": "required",
	})
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	other := putDeliveryState(t, handler, root.ID, 1, map[string]any{"state": "written", "actor": receiptActor("s2")})
	if other.Code != http.StatusForbidden || responseCode(t, other) != "ACCEPT_FORBIDDEN" {
		t.Fatalf("another session's receipt: status=%d body=%s, want 403 ACCEPT_FORBIDDEN", other.Code, other.Body.String())
	}
	if got := readAttempt(t, handler, root.ID, "s1"); receiptOf(got) != "pending" {
		t.Fatalf("after the refused receipts attempt 1 reads %s, want pending", receiptOf(got))
	}
	if events := writtenEvents(t, database, root.ID); len(events) != 0 {
		t.Fatalf("refused receipts appended message.written %v", events)
	}
}

// The v2 accept repeated with the same promise answers the stored attempt and writes nothing.
func TestTheV2AcceptRepeatedWithItsPromiseChangesNothing(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := directConversationFrom(t, "alice")
	body := map[string]any{"state": "accepted", "actor": receiptActor("s1"), "write_receipt": "required"}

	first := putDeliveryState(t, handler, root.ID, 1, body)
	if first.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", first.Code, first.Body.String())
	}
	stored := decodeBody[receiptAttempt](t, first)
	again := putDeliveryState(t, handler, root.ID, 1, body)
	if again.Code != http.StatusOK {
		t.Fatalf("the same accept again: status=%d body=%s, want 200", again.Code, again.Body.String())
	}
	if repeated := decodeBody[receiptAttempt](t, again); receiptOf(repeated) != "pending" ||
		repeated.WriteReceiptAt == nil || !repeated.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
		t.Fatalf("the repeat answered %+v, want the first accept's pending receipt at %v", repeated, stored.WriteReceiptAt)
	}
	if n := len(acceptedEvents(t, database, root.ID)); n != 1 {
		t.Fatalf("the repeat left %d message.accepted events, want one", n)
	}
}

// An empty promise is not a left-out member. An accept repeated without the member after the
// session reported the row written answers the stored attempt and writes nothing.
func TestTheV2AcceptRepeatedWithoutTheMemberAfterTheReceiptChangesNothing(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := directConversationFrom(t, "alice")
	empty := putDeliveryState(t, handler, root.ID, 1, map[string]any{"state": "accepted", "actor": receiptActor("s1"), "write_receipt": ""})
	if empty.Code != http.StatusBadRequest || responseCode(t, empty) != "WRITE_RECEIPT_INPUT" {
		t.Fatalf("an accept with an empty write_receipt: status=%d body=%s, want 400 WRITE_RECEIPT_INPUT", empty.Code, empty.Body.String())
	}
	body := map[string]any{"state": "accepted", "actor": receiptActor("s1")}
	if first := putDeliveryState(t, handler, root.ID, 1, body); first.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", first.Code, first.Body.String())
	}
	written := putDeliveryState(t, handler, root.ID, 1, map[string]any{"state": "written", "actor": receiptActor("s1")})
	if written.Code != http.StatusOK {
		t.Fatalf("receipt: status=%d body=%s", written.Code, written.Body.String())
	}
	stored := decodeBody[receiptAttempt](t, written)
	again := putDeliveryState(t, handler, root.ID, 1, body)
	if again.Code != http.StatusOK {
		t.Fatalf("the same accept after the receipt: status=%d body=%s, want 200", again.Code, again.Body.String())
	}
	if repeated := decodeBody[receiptAttempt](t, again); receiptOf(repeated) != "written" ||
		repeated.WriteReceiptAt == nil || !repeated.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
		t.Fatalf("the repeat answered %+v, want the receipt written at %v", repeated, stored.WriteReceiptAt)
	}
	if n := len(acceptedEvents(t, database, root.ID)); n != 1 {
		t.Fatalf("the repeat left %d message.accepted events, want one", n)
	}
}

// A receipt only goes forward. An accept that promises a receipt again after the session reported
// the row written, as a second build can send during a roll, leaves it written.
func TestAReceiptAlreadyWrittenStaysWrittenAfterAnotherPromisingAccept(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := directConversationFrom(t, "alice")
	promise := map[string]any{"state": "accepted", "actor": receiptActor("s1"), "write_receipt": "required"}

	if accepted := putDeliveryState(t, handler, root.ID, 1, promise); accepted.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	written := putDeliveryState(t, handler, root.ID, 1, map[string]any{"state": "written", "actor": receiptActor("s1")})
	if written.Code != http.StatusOK {
		t.Fatalf("receipt: status=%d body=%s", written.Code, written.Body.String())
	}
	stored := decodeBody[receiptAttempt](t, written)

	for _, again := range []struct {
		route string
		code  string
		got   *httptest.ResponseRecorder
	}{
		{"v2", "", putDeliveryState(t, handler, root.ID, 1, promise)},
		{"v1", "ACCEPT_ALREADY_ACCEPTED", bearerRequest(t, handler, http.MethodPost, fmt.Sprintf("/api/v1/messages/%s/deliveries/1/accept", root.ID), map[string]any{
			"actor": receiptActor("s1"), "write_receipt": "required",
		})},
	} {
		if again.code == "" && again.got.Code != http.StatusOK ||
			again.code != "" && (again.got.Code != http.StatusConflict || responseCode(t, again.got) != again.code) {
			t.Fatalf("a promising %s accept after the receipt: status=%d body=%s, want %q (empty is 200)", again.route, again.got.Code, again.got.Body.String(), again.code)
		}
		if got := readAttempt(t, handler, root.ID, "s1"); receiptOf(got) != "written" || got.WriteReceiptAt == nil ||
			!got.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
			t.Fatalf("after another promising accept attempt 1 reads %+v, want written at %v", got, stored.WriteReceiptAt)
		}
	}
	var stepped string
	if err := database.Pool.QueryRow(context.Background(), `
		update message_deliveries set `+model.WriteReceiptStepSQL("'pending'")+`
		where message_id = $1 and attempt = 1 returning write_receipt
	`, root.ID).Scan(&stepped); err != nil {
		t.Fatalf("propose pending over written: %v", err)
	}
	if stepped != "written" {
		t.Fatalf("the receipt rule moved written to %q, want written kept", stepped)
	}
	if events := writtenEvents(t, database, root.ID); len(events) != 1 {
		t.Fatalf("message.written events = %d, want the one receipt", len(events))
	}
}

// A receipt for an attempt the relay failed after the accept answers with the two times every
// read of that attempt gives, the first receipt and its repeat alike.
func TestTheWrittenAnswerCarriesAFailedAttemptsTimes(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := directConversationFrom(t, "alice")
	accepted := putDeliveryState(t, handler, root.ID, 1, map[string]any{
		"state": "accepted", "actor": receiptActor("s1"), "write_receipt": "required",
	})
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	for _, failed := range []struct{ statement, state string }{
		{`update message_deliveries set state = $2, error = 'refused' where message_id = $1 and attempt = 1`, model.DeliveryStateFailed},
		{`update delivery_intents set state = $2, attempt_count = 1, last_error = 'refused',
		         first_tried_at = '2026-01-02T03:04:05Z', settled_at = '2026-01-02T03:04:06Z'
		  where post_id = $1 and attempt = 1`, model.IntentFailed},
	} {
		tag, err := database.Pool.Exec(context.Background(), failed.statement, root.ID, failed.state)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %v, %d rows, want one", failed.statement, err, tag.RowsAffected())
		}
	}
	const want = "first try 2026-01-02T03:04:05Z, stop 2026-01-02T03:04:06Z"
	for _, call := range []string{"the receipt", "the receipt again"} {
		answer := putDeliveryState(t, handler, root.ID, 1, map[string]any{"state": "written", "actor": receiptActor("s1")})
		if answer.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", call, answer.Code, answer.Body.String())
		}
		if got := attemptTimes(t, decodeBody[map[string]any](t, answer)); got != want {
			t.Fatalf("%s answered %q, want %q", call, got, want)
		}
	}
}

// writeReceiptPromise reads a null promise as the member left out, so both accept bodies say that
// null is taken beside required.
func TestTheAcceptBodiesTakeANullWriteReceipt(t *testing.T) {
	t.Parallel()
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		var document map[string]any
		if err := json.Unmarshal(renderOpenAPI(t, version), &document); err != nil {
			t.Fatalf("read the emitted /api/v%d document: %v", version, err)
		}
		found := 0
		walkOpenAPI(document, "", func(path string, schema map[string]any) {
			member := openAPIAt(schema, "properties", "write_receipt")
			enum, _ := member["enum"].([]any)
			if !slices.Contains(enum, any(writeReceiptRequired)) {
				return
			}
			found++
			if !openAPITypeHolds(member["type"], "null") || !slices.Contains(enum, nil) {
				t.Errorf("%s/properties/write_receipt = %v, want null taken beside required", path, member)
			}
		})
		if found == 0 {
			t.Fatalf("the /api/v%d document declares no write_receipt promise", version)
		}
	})
}
