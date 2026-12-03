package intake

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestAMessageWithdrawnOnAnIssueTopicIsNotAWorkflowFactOrGiveUp(t *testing.T) {
	t.Parallel()
	const (
		project = "LEGION"
		key     = "LEGION-7"
		subject = "notifications.dispatch.issue.LEGION-7.message.withdrawn"
		seq     = 40
	)
	event := `{"id":40,"issue_key":"LEGION-7","seq":12,"type":"message.withdrawn","notify":false,"quiet":true,"created_at":"2026-12-01T00:00:00Z","actor":{"kind":"user","id":"alice"},"payload":{"message_id":"11111111-1111-4111-8111-111111111111","attempt":1,"session_id":"session-worker","target":"role:implementer","turn_id":"turn-1"}}`
	data := envelopeJSON(t, "dispatch-40", "dispatch", event)
	decoded, err := decodeMessage(subject, project, nil, data)
	if err != nil || decoded.Fact != nil || len(decoded.Unread) != 0 {
		t.Fatalf("withdrawal from the stream = %#v (%v), want no fact or error", decoded, err)
	}
	if fact, unread, err := DecodeDispatchEvent(project, key, []byte(event)); err != nil || fact != nil || len(unread) != 0 {
		t.Fatalf("withdrawal from the event log = %#v %v (%v), want no fact or error", fact, unread, err)
	}

	pool := migratedPool(t)
	spec, err := normalizedSpec(ConsumerSpec{Project: project})
	if err != nil {
		t.Fatal(err)
	}
	consumer := dispatchConsumerName(project)
	delivery := newDelivery(t, consumer, subject, data, seq, time.Now())
	run := consumerRun{spec: spec, pool: pool, maxAge: notificationStreamMaxAge, names: &issueNames{},
		remade: &remadeFailures{}, dropped: newDroppedSettlements()}
	never := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		t.Error("a withdrawal reached the workflow")
		return Result{}, nil
	})
	consumeDelivery(t.Context(), delivery, run, never)
	if acks, terms, naks := delivery.asked(); acks != 1 || terms != 0 || len(naks) != 0 {
		t.Fatalf("withdrawal delivery asked for %d acks, %d terms, naks %v; want one ack", acks, terms, naks)
	}
	if record, found := intakeRecordOf(t, pool, consumer, seq); found {
		t.Fatalf("withdrawal left an intake failure: %+v", record)
	}
}
