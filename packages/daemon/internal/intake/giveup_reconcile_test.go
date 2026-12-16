package intake

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A message of the Dispatch consumer the intake gives up tells the daemon's issue reconcile once
// the give-up commits (ConsumerSpec.DispatchGivenUp), so the reconcile reads Dispatch's listing at
// once in place of the event given up: one whose handling failed to the bound, and one that does
// not decode. A message of the GitHub consumer given up tells it nothing: no issue's status, label
// or parent rides on it. A give-up whose transaction does not commit tells nothing either.
func TestADispatchGiveUpTellsTheIssueReconcileOnceItCommits(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	now := time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
	fails := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errors.New("the handler fails") })
	for _, row := range []struct {
		name     string
		consumer string
		subject  string
		data     []byte
		seq      uint64
		told     int64
	}{
		{name: "a Dispatch event whose handling failed to the bound", consumer: dispatchConsumerName("CAPTURE"),
			subject: "notifications.dispatch.issue.CAPTURE-3.issue.updated", data: capturedIssueUpdatedEnvelope(t), seq: 9101, told: 1},
		{name: "a Dispatch message that does not decode", consumer: dispatchConsumerName("CAPTURE"),
			subject: "notifications.dispatch.issue.CAPTURE-3.issue.updated", data: []byte(`{`), seq: 9102, told: 1},
		{name: "a GitHub message that does not decode", consumer: githubConsumerName("CAPTURE"),
			subject: "notifications.github.sjawhar.legion.pr.42", data: []byte(`{`), seq: 9103},
	} {
		t.Run(row.name, func(t *testing.T) {
			var told atomic.Int64
			run := boundRun(t, pool, &lockedBuffer{}, func() time.Time { return now })
			run.spec.DispatchGivenUp = func() { told.Add(1) }
			delivery := newDelivery(t, row.consumer, row.subject, row.data, row.seq, now.Add(-time.Minute))
			consumeDelivery(context.Background(), delivery, run, fails)
			if f, ok := intakeRecordOf(t, pool, row.consumer, row.seq); !ok || !f.GivenUp() {
				t.Fatalf("the record of message %d = %+v (found %t), want it given up", row.seq, f, ok)
			}
			if got := told.Load(); got != row.told {
				t.Fatalf("the give-up told the issue reconcile %d times, want %d", got, row.told)
			}
		})
	}

	t.Run("a give-up whose transaction does not commit", func(t *testing.T) {
		var told atomic.Int64
		refusing := &failingRecordPool{TxPool: pool}
		refusing.refuseNextCommit.Store(true)
		run := boundRun(t, refusing, &lockedBuffer{}, func() time.Time { return now })
		run.spec.DispatchGivenUp = func() { told.Add(1) }
		delivery := newDelivery(t, dispatchConsumerName("CAPTURE"), "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t), 9104, now.Add(-time.Minute))
		consumeDelivery(context.Background(), delivery, run, fails)
		if refused := refusing.commitsRefused.Load(); refused != 1 {
			t.Fatalf("%d commits were refused, want the give-up's: the case cannot fail", refused)
		}
		if got := told.Load(); got != 0 {
			t.Fatalf("a give-up that did not commit told the issue reconcile %d times, want none", got)
		}
	})
}
