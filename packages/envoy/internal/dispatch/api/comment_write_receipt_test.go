package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type receiptAttempt struct {
	Attempt        int        `json:"attempt"`
	SessionID      *string    `json:"session_id"`
	State          string     `json:"state"`
	AcceptedAt     *time.Time `json:"accepted_at"`
	WriteReceipt   *string    `json:"write_receipt"`
	WriteReceiptAt *time.Time `json:"write_receipt_at"`
}

func receiptOf(attempt receiptAttempt) string {
	if attempt.WriteReceipt == nil {
		return "<null>"
	}
	return *attempt.WriteReceipt
}

// reportWritten is session's write receipt, under the shared agent token, for attempt of post at
// version.
func (rig *directPostRig) reportWritten(t *testing.T, version, post string, attempt int, session string) *httptest.ResponseRecorder {
	t.Helper()
	return bearerRequest(t, rig.handler, http.MethodPut, fmt.Sprintf("/api/%s/comments/%s/deliveries/%d/state", version, post, attempt),
		map[string]any{"state": "written", "actor": sessionActorOf(session)})
}

// promised is the take's extra member that promises a write receipt.
var promised = map[string]any{"write_receipt": "required"}

// readAttempt is attempt 1 of post as alice reads the post.
func (rig *directPostRig) readAttempt(t *testing.T, post string) receiptAttempt {
	t.Helper()
	read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/comments/"+post, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("alice's read of %s: status=%d body=%s", post, read.Code, read.Body.String())
	}
	deliveries := decodeBody[struct {
		Comment struct {
			Deliveries []receiptAttempt `json:"deliveries"`
		} `json:"comment"`
	}](t, read).Comment.Deliveries
	if len(deliveries) != 1 {
		t.Fatalf("alice's read of %s holds the attempts %+v, want one", post, deliveries)
	}
	return deliveries[0]
}

// A take that promises a receipt holds the attempt pending; the accepting session's receipt then
// records that the post is saved in its conversation, once, and tells the page.
func TestATakeThatPromisesAReceiptIsPendingUntilTheSessionReportsThePostWritten(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.post(t, "v1", directSession, directText("A Send S saves"))

	took := rig.take(t, "v2", post, 1, directSession, promised)
	if took.Code != http.StatusOK {
		t.Fatalf("a take with write_receipt required: status=%d body=%s", took.Code, took.Body.String())
	}
	pending := decodeBody[receiptAttempt](t, took)
	if receiptOf(pending) != "pending" || pending.WriteReceiptAt == nil || pending.AcceptedAt == nil {
		t.Fatalf("the take answered %+v, want it accepted with write_receipt pending and its time", pending)
	}
	if got := rig.readAttempt(t, post); receiptOf(got) != "pending" {
		t.Fatalf("alice reads attempt 1's write_receipt as %s, want pending", receiptOf(got))
	}
	if events := commentEvents(t, rig.database, "comment.written", post); len(events) != 0 {
		t.Fatalf("the take appended comment.written %+v, want none before a receipt", events)
	}

	written := rig.reportWritten(t, "v2", post, 1, directSession)
	if written.Code != http.StatusOK {
		t.Fatalf("S's write receipt: status=%d body=%s", written.Code, written.Body.String())
	}
	stored := decodeBody[receiptAttempt](t, written)
	if receiptOf(stored) != "written" || stored.WriteReceiptAt == nil || stored.WriteReceiptAt.Before(*pending.WriteReceiptAt) ||
		stored.State != pending.State || stored.AcceptedAt == nil || !stored.AcceptedAt.Equal(*pending.AcceptedAt) {
		t.Fatalf("the receipt answered %+v, want write_receipt written at or after %v, state and take unchanged", stored, pending.WriteReceiptAt)
	}
	if got := rig.readAttempt(t, post); receiptOf(got) != "written" || got.WriteReceiptAt == nil ||
		!got.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
		t.Fatalf("alice reads attempt 1 as %+v, want write_receipt written at %v", got, stored.WriteReceiptAt)
	}
	events := commentEvents(t, rig.database, "comment.written", post)
	if len(events) != 1 {
		t.Fatalf("comment.written events = %+v, want one", events)
	}
	if payload := events[0].payload; payload["write_receipt"] != "written" || payload["session_id"] != directSession ||
		payload["attempt"] != float64(1) || payload["target"] != "session:"+directSession ||
		payload["direct_session_id"] != directSession || payload["write_receipt_at"] == nil || events[0].issue != nil {
		t.Fatalf("comment.written = %+v, want attempt 1 of S written with its time, in S's conversation", events[0])
	}

	again := rig.reportWritten(t, "v1", post, 1, directSession)
	if again.Code != http.StatusOK {
		t.Fatalf("the same receipt again at /api/v1: status=%d body=%s, want 200", again.Code, again.Body.String())
	}
	if repeated := decodeBody[receiptAttempt](t, again); receiptOf(repeated) != "written" ||
		repeated.WriteReceiptAt == nil || !repeated.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
		t.Fatalf("the repeat answered %+v, want the first receipt's time %v", repeated, stored.WriteReceiptAt)
	}
	if after := commentEvents(t, rig.database, "comment.written", post); len(after) != 1 {
		t.Fatalf("the repeated receipt left %d comment.written events, want the first one only", len(after))
	}
}

// A plugin that predates receipts takes with no write_receipt member: its attempt stays unknown,
// null, which no reader takes as written or as not written. A repeat of the take that adds the
// promise answers the attempt as stored and writes nothing, so the plugin counts on no receipt. A
// receipt the session sends later is still the truth and is stored.
func TestATakeWithoutTheReceiptMemberLeavesTheReceiptUnknown(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.post(t, "v1", directSession, directText("A Send an older plugin takes"))

	took := rig.take(t, "v1", post, 1, directSession, nil)
	if took.Code != http.StatusOK {
		t.Fatalf("an older plugin's take: status=%d body=%s", took.Code, took.Body.String())
	}
	if attempt := decodeBody[receiptAttempt](t, took); attempt.WriteReceipt != nil || attempt.WriteReceiptAt != nil ||
		attempt.AcceptedAt == nil {
		t.Fatalf("an older plugin's take answered %+v, want it accepted with write_receipt and its time null", attempt)
	}
	before := acceptedOf(t, rig.database, post)
	late := rig.take(t, "v2", post, 1, directSession, promised)
	if late.Code != http.StatusOK {
		t.Fatalf("a repeat that adds the promise: status=%d body=%s, want 200", late.Code, late.Body.String())
	}
	if attempt := decodeBody[receiptAttempt](t, late); attempt.WriteReceipt != nil {
		t.Fatalf("a repeat that adds the promise answered %+v, want write_receipt null as stored", attempt)
	}
	if after := acceptedOf(t, rig.database, post); after != before {
		t.Fatalf("the repeat wrote: before %s, after %s", before, after)
	}
	if got := rig.readAttempt(t, post); got.WriteReceipt != nil || got.WriteReceiptAt != nil {
		t.Fatalf("alice reads attempt 1 as %+v, want write_receipt null", got)
	}
	if events := commentEvents(t, rig.database, "comment.written", post); len(events) != 0 {
		t.Fatalf("a take without a promise appended comment.written %+v", events)
	}

	written := rig.reportWritten(t, "v2", post, 1, directSession)
	if written.Code != http.StatusOK {
		t.Fatalf("a receipt for an attempt taken with no promise: status=%d body=%s, want 200", written.Code, written.Body.String())
	}
	if got := decodeBody[receiptAttempt](t, written); receiptOf(got) != "written" || got.WriteReceiptAt == nil {
		t.Fatalf("the receipt answered %+v, want write_receipt written", got)
	}
}

// Only the session that took the attempt reports its post written, and only after the take; a
// promise names one value, required, and an empty one is not a left-out member.
func TestAReceiptIsRefusedFromAnotherSessionBeforeTheTakeAndForAnUnknownPromise(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.post(t, "v1", directSession, directText("A Send S takes later"))

	for _, version := range []string{"v1", "v2"} {
		early := rig.reportWritten(t, version, post, 1, directSession)
		if early.Code != http.StatusConflict || refusalCode(early.Body.Bytes()) != "WRITE_RECEIPT_UNACCEPTED" {
			t.Fatalf("a receipt at %s before any take: status=%d body=%s, want 409 WRITE_RECEIPT_UNACCEPTED", version, early.Code, early.Body.String())
		}
		for _, promise := range []string{"maybe", ""} {
			refused := rig.take(t, version, post, 1, directSession, map[string]any{"write_receipt": promise})
			if refused.Code != http.StatusBadRequest || refusalCode(refused.Body.Bytes()) != "WRITE_RECEIPT_INPUT" {
				t.Fatalf("a take at %s promising %q: status=%d body=%s, want 400 WRITE_RECEIPT_INPUT", version, promise, refused.Code, refused.Body.String())
			}
		}
	}
	if got := rig.readAttempt(t, post); got.AcceptedAt != nil || got.WriteReceipt != nil {
		t.Fatalf("a refused take or receipt wrote attempt 1: %+v", got)
	}

	if took := rig.take(t, "v2", post, 1, directSession, promised); took.Code != http.StatusOK {
		t.Fatalf("S's take: status=%d body=%s", took.Code, took.Body.String())
	}
	other := rig.reportWritten(t, "v2", post, 1, strangerSession)
	if other.Code != http.StatusForbidden || refusalCode(other.Body.Bytes()) != "ACCEPT_FORBIDDEN" {
		t.Fatalf("T's receipt: status=%d body=%s, want 403 ACCEPT_FORBIDDEN", other.Code, other.Body.String())
	}
	missing := rig.reportWritten(t, "v2", post, 9, directSession)
	if missing.Code != http.StatusNotFound || refusalCode(missing.Body.Bytes()) != "DELIVERY_NOT_FOUND" {
		t.Fatalf("a receipt for an attempt the post does not have: status=%d body=%s, want 404 DELIVERY_NOT_FOUND", missing.Code, missing.Body.String())
	}
	if got := rig.readAttempt(t, post); receiptOf(got) != "pending" {
		t.Fatalf("after the refused receipts attempt 1 reads %s, want pending", receiptOf(got))
	}
	if events := commentEvents(t, rig.database, "comment.written", post); len(events) != 0 {
		t.Fatalf("refused receipts appended comment.written %+v", events)
	}
}

// A receipt only goes forward. A take that promises a receipt again after the session reported the
// post written, as a second build can send during a roll, answers it written and leaves it so.
func TestAReceiptAlreadyWrittenStaysWrittenAfterAnotherPromisingTake(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.post(t, "v1", directSession, directText("A Send S saves once"))

	if took := rig.take(t, "v2", post, 1, directSession, promised); took.Code != http.StatusOK {
		t.Fatalf("S's take: status=%d body=%s", took.Code, took.Body.String())
	}
	written := rig.reportWritten(t, "v2", post, 1, directSession)
	if written.Code != http.StatusOK {
		t.Fatalf("S's receipt: status=%d body=%s", written.Code, written.Body.String())
	}
	stored := decodeBody[receiptAttempt](t, written)

	for _, version := range []string{"v1", "v2"} {
		again := rig.take(t, version, post, 1, directSession, promised)
		if again.Code != http.StatusOK {
			t.Fatalf("a promising take at %s after the receipt: status=%d body=%s, want 200", version, again.Code, again.Body.String())
		}
		if got := decodeBody[receiptAttempt](t, again); receiptOf(got) != "written" || got.WriteReceiptAt == nil ||
			!got.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
			t.Fatalf("a promising take at %s after the receipt answered %+v, want written at %v", version, got, stored.WriteReceiptAt)
		}
	}
	var stepped string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		update comment_deliveries set `+model.WriteReceiptStepSQL("'pending'")+`
		where comment_id = $1 and attempt = 1 returning write_receipt
	`, post).Scan(&stepped); err != nil {
		t.Fatalf("propose pending over written: %v", err)
	}
	if stepped != "written" {
		t.Fatalf("the receipt rule moved written to %q, want written kept", stepped)
	}
	if got := rig.readAttempt(t, post); receiptOf(got) != "written" || !got.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
		t.Fatalf("attempt 1 reads %+v, want written at %v", got, stored.WriteReceiptAt)
	}
	if events := commentEvents(t, rig.database, "comment.written", post); len(events) != 1 {
		t.Fatalf("comment.written events = %d, want the one receipt", len(events))
	}
}

// A post the release before wrote as a message is taken and reported written on its comment like
// any other. The bridge that copies the message's attempt onto the comment's names its columns, so
// a later write of the message's attempt leaves the receipt as it is.
func TestTheReceiptOfACarriedPostOutlastsAWriteOfItsMessage(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.carriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, "session:"+directSession, directSession, "sent",
		directText("A Send the release before wrote"))

	if took := rig.take(t, "v2", post, 1, directSession, promised); took.Code != http.StatusOK {
		t.Fatalf("S's take of the carried post: status=%d body=%s", took.Code, took.Body.String())
	}
	written := rig.reportWritten(t, "v2", post, 1, directSession)
	if written.Code != http.StatusOK {
		t.Fatalf("S's receipt for the carried post: status=%d body=%s", written.Code, written.Body.String())
	}
	stored := decodeBody[receiptAttempt](t, written)
	seedExec(t, rig.database, "write the message's attempt as the release before writes it",
		`update message_deliveries set state = 'sent', error = null, envelope_id = 'envelope-again' where message_id = $1 and attempt = 1`, post)
	if got := rig.readAttempt(t, post); receiptOf(got) != "written" || got.WriteReceiptAt == nil ||
		!got.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
		t.Fatalf("after a write of the message's attempt alice reads %+v, want written at %v", got, stored.WriteReceiptAt)
	}
}

// A receipt for an attempt the relay failed after the take answers with the two times every read
// of that attempt gives, the first receipt and its repeat alike.
func TestTheWrittenAnswerCarriesAFailedAttemptsTimes(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.post(t, "v1", directSession, directText("A Send whose attempt fails"))
	if took := rig.take(t, "v2", post, 1, directSession, promised); took.Code != http.StatusOK {
		t.Fatalf("S's take: status=%d body=%s", took.Code, took.Body.String())
	}
	for _, failed := range []struct{ statement, state string }{
		{`update comment_deliveries set state = $2, error = 'refused' where comment_id = $1 and attempt = 1`, model.DeliveryStateFailed},
		{`update delivery_intents set state = $2, attempt_count = 1, last_error = 'refused',
		         first_tried_at = '2026-01-02T03:04:05Z', settled_at = '2026-01-02T03:04:06Z'
		  where post_id = $1 and attempt = 1`, model.IntentFailed},
	} {
		tag, err := rig.database.Pool.Exec(context.Background(), failed.statement, post, failed.state)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %v, %d rows, want one", failed.statement, err, tag.RowsAffected())
		}
	}
	const want = "first try 2026-01-02T03:04:05Z, stop 2026-01-02T03:04:06Z"
	for _, call := range []string{"the receipt", "the receipt again"} {
		answer := rig.reportWritten(t, "v2", post, 1, directSession)
		if answer.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", call, answer.Code, answer.Body.String())
		}
		if got := attemptTimes(t, decodeBody[map[string]any](t, answer)); got != want {
			t.Fatalf("%s answered %q, want %q", call, got, want)
		}
	}
}
