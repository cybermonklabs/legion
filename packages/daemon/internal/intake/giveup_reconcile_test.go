package intake

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A message of the Dispatch consumer the intake gives up tells the daemon's issue reconcile the key
// of the issue it was about, once the give-up commits (ConsumerSpec.DispatchGivenUp), so the
// reconcile reads that issue from Dispatch at once in place of the event given up: one whose
// handling failed to the bound, one that does not decode, and one whose subject names the issue in
// either form, read by the one reader the decoder reads a subject by (subjectforms.IssueEventKey).
// A message of the GitHub consumer given up tells nothing: no issue's status, label or parent rides
// on it. A give-up whose transaction does not commit tells nothing either.
func TestADispatchGiveUpTellsTheIssueReconcileItsIssueOnceItCommits(t *testing.T) {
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
		told     []string
	}{
		{name: "a Dispatch event whose handling failed to the bound", consumer: dispatchConsumerName("CAPTURE"),
			subject: "notifications.dispatch.issue.CAPTURE-3.issue.updated", data: capturedIssueUpdatedEnvelope(t), seq: 9101, told: []string{"CAPTURE-3"}},
		{name: "a Dispatch message that does not decode", consumer: dispatchConsumerName("CAPTURE"),
			subject: "notifications.dispatch.issue.CAPTURE-3.issue.updated", data: []byte(`{`), seq: 9102, told: []string{"CAPTURE-3"}},
		{name: "a Dispatch event whose subject names the issue under its project", consumer: dispatchConsumerName("CAPTURE"),
			subject: "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated", data: capturedIssueUpdatedEnvelope(t), seq: 9105, told: []string{"CAPTURE-3"}},
		{name: "a GitHub message that does not decode", consumer: githubConsumerName("CAPTURE"),
			subject: "notifications.github.sjawhar.legion.pr.42", data: []byte(`{`), seq: 9103},
	} {
		t.Run(row.name, func(t *testing.T) {
			var mu sync.Mutex
			var told []string
			run := boundRun(t, pool, &lockedBuffer{}, clocktest.New(now))
			run.spec.DispatchGivenUp = func(issue string) {
				mu.Lock()
				defer mu.Unlock()
				told = append(told, issue)
			}
			delivery := newDelivery(t, row.consumer, row.subject, row.data, row.seq, now.Add(-time.Minute))
			consumeDelivery(context.Background(), delivery, run, fails)
			if f, ok := intakeRecordOf(t, pool, row.consumer, row.seq); !ok || !f.GivenUp() {
				t.Fatalf("the record of message %d = %+v (found %t), want it given up", row.seq, f, ok)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(told, row.told) {
				t.Fatalf("the give-up told the issue reconcile %v, want %v", told, row.told)
			}
		})
	}

	t.Run("a give-up whose transaction does not commit", func(t *testing.T) {
		var told atomic.Int64
		refusing := &failingRecordPool{TxPool: testpg.ForProject(pool)}
		refusing.refuseNextCommit.Store(true)
		run := boundRun(t, refusing, &lockedBuffer{}, clocktest.New(now))
		run.spec.DispatchGivenUp = func(string) { told.Add(1) }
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

// The Dispatch durable created where its stream may have passed events it never delivered tells
// the daemon (ConsumerSpec.DispatchGap), which then reads every issue of its project from Dispatch:
// created at the next message, as the consumer's first epoch, and created past a gap, its last
// epoch's checkpoint beyond what the stream holds. One created after a checkpoint the stream still
// holds, and one found in place, tell nothing; nor does the GitHub durable created past a gap,
// whose events move no issue's status, label or parent.
func TestTheDispatchConsumerCreatedPastAGapTellsTheDaemon(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// checkpoint is the stream sequence of the opened epoch the pool keeps for consumer before
		// the open, none where consumer is empty.
		consumer   string
		checkpoint uint64
		// exists opens the consumers once before the open the row counts.
		exists bool
		told   int64
	}{
		{name: "created at the next message, as the consumer's first epoch", told: 1},
		{name: "created past a gap: its checkpoint is beyond the stream's last message", consumer: dispatchConsumerName("CAPTURE"), checkpoint: 100, told: 1},
		{name: "created after a checkpoint the stream still holds", consumer: dispatchConsumerName("CAPTURE"), checkpoint: 1},
		{name: "found in place", exists: true},
		{name: "the GitHub durable created past a gap, the Dispatch durable in place", consumer: githubConsumerName("CAPTURE"), checkpoint: 100, exists: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			js, stream := testJetStream(t)
			spec := consumerSpec(&lockedBuffer{})
			if row.exists {
				if _, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec); err != nil {
					t.Fatalf("OpenConsumers before the counted open: %v", err)
				}
				if row.consumer != "" {
					if err := stream.DeleteConsumer(context.Background(), row.consumer); err != nil {
						t.Fatalf("delete %s: %v", row.consumer, err)
					}
				}
			}
			publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
			if row.consumer != "" {
				if _, err := pool.Exec(context.Background(), `insert into intake_epochs (consumer, epoch, start_seq, checkpoint_seq, checkpoint_time, opened_at)
					values ($1, coalesce((select max(epoch) from intake_epochs where consumer = $1), 0) + 1, 1, $2, now(), now())`,
					row.consumer, int64(row.checkpoint)); err != nil {
					t.Fatalf("store the epoch of %s: %v", row.consumer, err)
				}
			}
			var told atomic.Int64
			spec.DispatchGap = func() { told.Add(1) }
			if _, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec); err != nil {
				t.Fatalf("OpenConsumers: %v", err)
			}
			if got := told.Load(); got != row.told {
				t.Fatalf("the open told the daemon of a gap %d times, want %d", got, row.told)
			}
		})
	}
}
