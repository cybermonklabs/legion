package intake

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// A subject is the publisher's text, which Envoy and NATS refuse only whitespace in, and so is an
// envelope's event id. A NUL or a byte that is no UTF-8 in either never keeps a message from its
// record: a message that does not decode is recorded and given up at its first delivery, as the
// daemon before the record terminated it then, and a decoded message whose handling always fails
// is recorded at its first failure and given up at the bound. The record keeps the subject's bytes
// exactly as sent, so a replay decodes the subject the delivery decoded, and the event id as the
// store keeps text. Fault evidence sanitizes the subject for JSONB, which cannot store a NUL.
// A Dispatch envelope whose event id holds a NUL names
// no event Dispatch stores (dispatch-<n>), so it is dropped before any handler, with the line that
// says so, acknowledged and recorded nowhere; a GitHub envelope's event id keeps the NUL to its
// record.
func TestAMessageWhoseSubjectOrEventIDIsNoStorableTextIsRecordedAndGivenUp(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	dispatch, github := dispatchConsumerName("CAPTURE"), githubConsumerName("CAPTURE")
	captured := capturedIssueUpdatedEnvelope(t)
	// The fake Dispatch the Dispatch rows' facts are read back from: the decoded row on a subject
	// that is no UTF-8 stores its event there.
	feed := capturedFeed(t)
	for i, row := range []struct {
		name     string
		consumer string
		subject  string
		// data is the message; a message that does not decode where it is nil.
		data []byte
		// eventID is the envelope's event id of a decoded message, whose handler always fails;
		// empty for a message that does not decode.
		eventID string
		// dropped is a Dispatch envelope whose event id names no Dispatch event: it is
		// acknowledged before any handler, with no record.
		dropped bool
	}{
		{name: "a message that does not decode, with a NUL in its subject", consumer: dispatch,
			subject: "notifications.dispatch.issue.CAPTURE-3.issue.updated\x00"},
		{name: "a message that does not decode, with a byte that is no UTF-8 in its subject", consumer: dispatch,
			subject: "notifications.dispatch.issue.CAPTURE-3.issue.\xffupdated"},
		{name: "a Dispatch envelope with a NUL in its event id, dropped before any handler", consumer: dispatch,
			subject: "notifications.dispatch.issue.CAPTURE-3.issue.updated", data: envelopeWithID(t, captured, "dispatch-\x00-untrusted"),
			eventID: "dispatch-\x00-untrusted", dropped: true},
		{name: "a decoded message whose handling fails, with a NUL in its event id", consumer: github,
			subject: "notifications.github.sjawhar.legion.pr.42", data: envelopeWithID(t, capturedGitHubEnvelope(t, "pr-opened.json"), "github-\x00-untrusted"),
			eventID: "github-\x00-untrusted"},
		{name: "a decoded message whose handling fails, with a byte that is no UTF-8 in its subject", consumer: dispatch,
			subject: "notifications.dispatch.issue.CAPTURE-3.issue.\xffupdated", data: feed.renumbered(t, captured, 4500),
			eventID: "dispatch-4500"},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
			registerCaptureController(t, pool)
			clock := clocktest.New(base)
			logs := &lockedBuffer{}
			run := productionRun(t, pool, logs, clock)
			run.spec.ReadDispatchEvent = feed.read
			seq := uint64(900 + i)
			data := row.data
			if data == nil {
				data = []byte(`{`)
			}
			first := newDelivery(t, row.consumer, row.subject, data, seq, base.Add(-time.Minute))
			calls := 0
			consumeDelivery(context.Background(), first, run, failingHandler(&calls))

			if row.dropped {
				if acks, terms, naks := first.asked(); acks != 1 || terms != 0 || len(naks) != 0 || calls != 0 {
					t.Fatalf("the delivery asked %d acks, %d terms and naks %v of JetStream and ran the handler %d times, want it acknowledged with no handler run",
						acks, terms, naks, calls)
				}
				requireLogLine(t, logs, "level=WARN", DispatchEventNotStoredLine)
				if got, found := intakeRecordOf(t, pool, row.consumer, seq); found {
					t.Fatalf("the record = %+v, want none: a Dispatch envelope whose event id names no Dispatch event is recorded nowhere", got)
				}
				if notices, _ := giveUpNotices(t, pool); notices != 0 {
					t.Fatalf("the outbox holds %d intake-gave-up notices, want none", notices)
				}
				if batches, count := intakeFaultBatches(t, pool); batches != 0 || count != 0 {
					t.Fatalf("a dropped envelope opened %d fault batches counting %d failures", batches, count)
				}
				return
			}
			delivery := first
			if row.eventID != "" {
				open, found := intakeRecordOf(t, pool, row.consumer, seq)
				if !found || open.GivenUp() || open.EndedDelivery != 1 || open.Subject != row.subject || open.EventID != storetext.Text(row.eventID) {
					t.Fatalf("the record after the first failure = %+v (found %t), want an open failure of subject %q and event id %q",
						open, found, row.subject, storetext.Text(row.eventID))
				}
				clock.Advance(time.Hour)
				delivery = first.deliveredAgain(21)
				consumeDelivery(context.Background(), delivery, run, failingHandler(&calls))
			}
			if acks, terms, naks := delivery.asked(); acks != 0 || terms != 1 || len(naks) != 0 {
				t.Fatalf("the deciding delivery asked %d acks, %d terms and naks %v of JetStream, want the message terminated", acks, terms, naks)
			}
			given, found := intakeRecordOf(t, pool, row.consumer, seq)
			want := record.GiveUpUndecodable
			if row.eventID != "" {
				want = record.GiveUpBound
			}
			if !found || given.GiveUpReason != want || given.Subject != row.subject || given.EventID != storetext.Text(row.eventID) {
				t.Fatalf("the record = %+v (found %t), want it given up for %q with the subject %q byte for byte and event id %q",
					given, found, want, row.subject, storetext.Text(row.eventID))
			}
			if copies, _ := giveUpNotices(t, pool); copies != 0 || given.NoticeID != 0 {
				t.Fatalf("the give-up linked to notice %d and queued %d controller copies", given.NoticeID, copies)
			}
			var faults int
			var named string
			if err := pool.QueryRow(context.Background(), `select count(*), coalesce(max(evidence->'giveUps'->0->>'subject'), '')
				from operator_faults where kind = 'intake-gave-up'`).Scan(&faults, &named); err != nil {
				t.Fatalf("read intake-gave-up fault evidence: %v", err)
			}
			if faults != 1 || named != storetext.Text(row.subject) {
				t.Fatalf("operator faults = %d naming %q, want one naming %q", faults, named, storetext.Text(row.subject))
			}
		})
	}
}
