package intake

import (
	"context"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// JetStream can redeliver a message whose subject does not match an updated consumer filter.
// Intake acknowledges it without decoding its payload, invoking a handler or recording a failure.
// The same consumer still applies a message that matches the filter.
func TestAMessageOutsideItsConsumersFilterIsAcknowledgedUntouched(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	spec, err := normalizedSpec(ConsumerSpec{Project: "CAPTURE", Repositories: capturedRepositories, NakDelay: time.Second,
		Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	if err != nil {
		t.Fatalf("normalizedSpec: %v", err)
	}
	dispatch := tableRow(spec.Project, "dispatch")
	run := consumerRun{spec: spec, consumer: dispatch, repositories: spec.Repositories, pool: pool,
		maxAge: notificationStreamMaxAge, names: &issueNames{}, remade: &remadeFailures{}, dropped: newDroppedSettlements()}
	var calls atomic.Int32
	handler := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		calls.Add(1)
		return Result{}, nil
	})
	const subject = "notifications.dispatch.document.CAPTURE.runbook-md.artifact.version"

	for i, data := range [][]byte{envelopeJSON(t, "outside-filter", "dispatch", `{"type":"artifact.version"}`), []byte(`{`)} {
		delivery := newDelivery(t, dispatch.Name, subject, data, uint64(10+i), time.Now()).deliveredAgain(2)
		if !consumeDelivery(context.Background(), delivery, run, handler) {
			t.Fatal("the Dispatch consumer did not handle the delivery outside its filter")
		}
		if acks, terms, naks := delivery.asked(); acks != 1 || terms != 0 || len(naks) != 0 {
			t.Fatalf("asked %d acks, %d terms and naks %v of JetStream for a message outside the filter, want one acknowledgement", acks, terms, naks)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("the handler ran %d times for messages outside their consumer's filter, want none", calls.Load())
	}
	if events := readAppliedEventIDs(t, pool); len(events) != 0 {
		t.Fatalf("processed_events = %q, want no row: the messages were handled with no transaction", events)
	}
	if records := intakeRecords(t, pool); len(records) != 0 {
		t.Fatalf("intake_failures = %+v, want no record of a message outside its consumer's filter", records)
	}
	if line := logLine(logs.String(), "level=DEBUG", "outside its consumer's filter", "consumer="+dispatch.Name, "filter="+dispatch.Filter, "subject="+subject); line == "" {
		t.Fatalf("no debug line names the message outside its consumer's filter; logs:\n%s", logs)
	}

	consumeDelivery(context.Background(), newDelivery(t, dispatch.Name, publicIssueSubject, capturedIssueUpdatedEnvelope(t), 20, time.Now()),
		run, handler)
	if calls.Load() != 1 || !slices.Equal(readAppliedEventIDs(t, pool), []string{"dispatch-15"}) {
		t.Fatalf("the issue delivery ran the handler %d times and applied %q, want once, dispatch-15", calls.Load(), readAppliedEventIDs(t, pool))
	}
}
