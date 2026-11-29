package intake

import (
	"context"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A consumer narrowed in place delivers the messages it held pending under its earlier filters
// (consumeMessage's step 0): the Dispatch consumer of an earlier release, which held the merge holds
// document's filter, hands over a merge holds event once it filters on the issue family alone. A
// message whose subject its consumer's filter does not hold is acknowledged with no transaction:
// no handler runs, processed_events gains no row, no record is written even for a payload that
// does not decode, and a line at debug names the consumer and its filter. The control is the same
// message delivered by the merge holds consumer, whose filter holds it: its handler runs, once.
func TestAMessageOutsideItsConsumersFilterIsAcknowledgedUntouched(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	spec, err := normalizedSpec(ConsumerSpec{Project: "CAPTURE", Repositories: capturedRepositories, NakDelay: time.Second,
		Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	if err != nil {
		t.Fatalf("normalizedSpec: %v", err)
	}
	dispatch, mergeHolds := tableRow(spec.Project, "dispatch"), tableRow(spec.Project, "merge-holds")
	run := func(consumer string) consumerRun {
		return consumerRun{spec: spec, consumer: tableRow(spec.Project, consumer), repositories: spec.Repositories, pool: pool,
			maxAge: notificationStreamMaxAge, names: &issueNames{}, remade: &remadeFailures{}, dropped: newDroppedSettlements()}
	}
	var calls atomic.Int32
	handler := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		calls.Add(1)
		return Result{}, nil
	})
	subject := documentSubject(spec.Project, record.MergeHoldsDocument, "artifact.version")
	if dispatch.Holds(subject) || !mergeHolds.Holds(subject) {
		t.Fatalf("the Dispatch consumer's filter holds %s: %v, the merge holds consumer's: %v; want the merge holds consumer's alone, so this test shows nothing",
			subject, dispatch.Holds(subject), mergeHolds.Holds(subject))
	}

	for i, data := range [][]byte{documentEnvelope(t, spec.Project, "artifact.version", true), []byte(`{`)} {
		delivery := newDelivery(t, dispatch.Name, subject, data, uint64(10+i), time.Now()).deliveredAgain(2)
		if !consumeDelivery(context.Background(), delivery, run("dispatch"), handler) {
			t.Fatalf("the Dispatch consumer's delivery of a merge holds event was not handled")
		}
		if acks, terms, naks := delivery.asked(); acks != 1 || terms != 0 || len(naks) != 0 {
			t.Fatalf("asked %d acks, %d terms and naks %v of JetStream for a message outside the filter, want one acknowledgement", acks, terms, naks)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("the handler ran %d times for messages outside their consumer's filter, want none", calls.Load())
	}
	if events := appliedEvents(t, pool); len(events) != 0 {
		t.Fatalf("processed_events = %q, want no row: the messages were handled with no transaction", events)
	}
	if records := intakeRecords(t, pool); len(records) != 0 {
		t.Fatalf("intake_failures = %+v, want no record of a message outside its consumer's filter", records)
	}
	if line := logLine(logs.String(), "level=DEBUG", "outside its consumer's filter", "consumer="+dispatch.Name, "filter="+dispatch.Filter, "subject="+subject); line == "" {
		t.Fatalf("no debug line names the message outside its consumer's filter; logs:\n%s", logs)
	}

	consumeDelivery(context.Background(), newDelivery(t, mergeHolds.Name, subject, documentEnvelope(t, spec.Project, "artifact.version", true), 20, time.Now()),
		run("merge-holds"), handler)
	if calls.Load() != 1 || !slices.Equal(appliedEvents(t, pool), []string{"dispatch-71"}) {
		t.Fatalf("the merge holds consumer's delivery ran the handler %d times and applied %q, want once, dispatch-71", calls.Load(), appliedEvents(t, pool))
	}
}
