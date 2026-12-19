package intake

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// A subject is the publisher's text, which Envoy and NATS refuse only whitespace in, and so is an
// envelope's event id. A NUL or a byte that is no UTF-8 in either never keeps a message from its
// record: a message that does not decode is recorded and given up at its first delivery, as the
// daemon before the record terminated it then, and a decoded message whose handling always fails
// is recorded at its first failure and given up at the bound. The record keeps the subject's bytes
// exactly as sent, so a replay decodes the subject the delivery decoded, and the event id as the
// store keeps text; the controller's notice names the subject as the store keeps text, since its
// jsonb row refuses the escape a NUL becomes. A Dispatch envelope whose event id holds a NUL names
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
			now := base
			logs := &lockedBuffer{}
			run := productionRun(t, pool, logs, func() time.Time { return now })
			run.spec.ReadDispatchEvent = feed.read
			seq := uint64(900 + i)
			data := row.data
			if data == nil {
				data = undecodableEnvelope(t, "dispatch")
			}
			first := newDelivery(t, row.consumer, row.subject, data, seq, base.Add(-time.Minute))
			calls := 0
			consumeDelivery(context.Background(), first, run, failingHandler(&calls))

			if string([]rune(row.subject)) != row.subject {
				// No envelope names a subject that is no UTF-8 as its topic, since JSON carries none,
				// so the lane's rule refuses the message before any decode and records nothing.
				if acks, terms, naks := first.asked(); acks != 1 || terms != 0 || len(naks) != 0 || calls != 0 {
					t.Fatalf("the delivery asked %d acks, %d terms and naks %v of JetStream and ran the handler %d times, want it acknowledged with no handler run",
						acks, terms, naks, calls)
				}
				requireLogLine(t, logs, "level=WARN", laneRefusedLine)
				if got, found := intakeRecordOf(t, pool, row.consumer, seq); found {
					t.Fatalf("the record = %+v, want none: the lane's rule refused the message", got)
				}
				return
			}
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
				return
			}
			delivery := first
			if row.eventID != "" {
				open, found := intakeRecordOf(t, pool, row.consumer, seq)
				if !found || open.GivenUp() || open.EndedDelivery != 1 || open.Subject != row.subject || open.EventID != storetext.Text(row.eventID) {
					t.Fatalf("the record after the first failure = %+v (found %t), want an open failure of subject %q and event id %q",
						open, found, row.subject, storetext.Text(row.eventID))
				}
				now = base.Add(time.Hour)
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
			var notices int
			var named string
			if err := pool.QueryRow(context.Background(), `select count(*), coalesce(max(payload->'giveUps'->0->>'subject'), '') from outbox
				where kind = $1 and payload->>'kind' = $2`, string(record.OutboxKindControllerNotice), string(record.IntakeGaveUpNotice)).
				Scan(&notices, &named); err != nil {
				t.Fatalf("read the intake-gave-up notice: %v", err)
			}
			if notices != 1 || named != storetext.Text(row.subject) {
				t.Fatalf("the outbox holds %d intake-gave-up notices naming %q, want one naming %q", notices, named, storetext.Text(row.subject))
			}
		})
	}
}
