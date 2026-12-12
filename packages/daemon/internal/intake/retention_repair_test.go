package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A retained Dispatch event waits until the missing earlier events have been re-read and applied.
func TestRetentionPastTheConsumerRecordsALossAndRepairs(t *testing.T) {
	t.Parallel()
	t.Run("a-retention-repair", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		pool := migratedPool(t)
		createWrites(t, pool)
		js, stream := testJetStream(t)
		feed := capturedFeed(t)
		spec := consumerSpec(&lockedBuffer{})
		spec.ReadDispatchEvent = feed.read
		spec.CheckpointEvery = 100 * time.Millisecond
		spec.NakDelay = 100 * time.Millisecond
		spec.AckWait = testwait.Remaining(t)
		name := dispatchConsumerName(spec.Project)
		handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
			issue, ok := fact.(DispatchIssue)
			if !ok {
				return Result{}, fmt.Errorf("unexpected fact %T", fact)
			}
			_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, fmt.Sprint(issue.Seq))
			return Result{}, err
		})
		stop := startConsume(t, js, spec, pool, handler)
		var events []json.RawMessage
		var envelopes [][]byte
		for n := 1; n <= 9; n++ {
			feed.renumbered(t, capturedIssueUpdatedEnvelope(t), int64(n))
			raw, found, err := feed.read(ctx, "CAPTURE-3", int64(n))
			if err != nil || !found {
				t.Fatalf("read event %d: found=%t err=%v", n, found, err)
			}
			raw = editedJSON(t, raw, func(fields map[string]any) { fields["seq"], fields["created_at"] = n, nowStamp() })
			feed.store("CAPTURE-3", int64(n), raw)
			events = append(events, raw)
			envelopes = append(envelopes, envelopeJSON(t, fmt.Sprintf("dispatch-%d", n), "dispatch", string(raw)))
		}
		for _, envelope := range envelopes[:3] {
			publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", envelope)
		}
		waitDelivered(t, stream, name)
		testwait.Eventually(t, "the first three events were checkpointed", func() bool { return storedStreamSeq(t, pool, name) == 3 })
		stop()
		if err := stream.DeleteConsumer(ctx, name); err != nil {
			t.Fatalf("delete the durable: %v", err)
		}
		for _, envelope := range envelopes[3:] {
			publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", envelope)
		}
		if err := stream.Purge(ctx, jetstream.WithPurgeSequence(9)); err != nil {
			t.Fatalf("purge the lost events: %v", err)
		}
		entered, release := make(chan struct{}), make(chan struct{})
		var seen, released sync.Once
		spec.ReadDispatchLog = func(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
			seen.Do(func() { close(entered) })
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
			}
			var page []json.RawMessage
			for i, event := range events {
				if int64(i+1) > after && len(page) < limit {
					page = append(page, event)
				}
			}
			return page, nil
		}
		consumers, err := OpenConsumers(ctx, js, pool, spec)
		if err != nil {
			t.Fatalf("reopen consumers: %v", err)
		}
		position, err := consumers.DispatchPosition(ctx)
		if err != nil || !position.Gap || position.Reached(9) || position.Reached(0) {
			t.Fatalf("position with unresolved gap = %+v, %v; want gap and neither Reached(9) nor Reached(0)", position, err)
		}
		var from, to int64
		var reason string
		if err := pool.QueryRow(ctx, `select gap_from, gap_to, gap_reason from intake_epochs where consumer = $1 order by epoch desc limit 1`, name).Scan(&from, &to, &reason); err != nil || from != 4 || to != 8 || reason != "retention" {
			t.Fatalf("gap = %d–%d %q, %v; want retention 4–8", from, to, reason, err)
		}
		defer runConsumers(t, consumers, handler)()
		defer released.Do(func() { close(release) })
		select {
		case <-entered:
		case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
			t.Fatal("repair did not read the Dispatch log")
		}
		current, err := stream.Consumer(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		info, err := current.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if info.Delivered.Stream >= 9 {
			t.Fatalf("retained event 9 was fetched during repair: delivered=%d", info.Delivered.Stream)
		}
		released.Do(func() { close(release) })
		waitDelivered(t, stream, name)
		testwait.Eventually(t, "the repaired gap resolved", func() bool {
			position, err := consumers.DispatchPosition(ctx)
			return err == nil && !position.Gap && position.Reached(9)
		})
		want := []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}
		if got := writeHandlers(t, pool); !slices.Equal(got, want) {
			t.Fatalf("applied %v, want %v in order", got, want)
		}
	})
	retentionRepairCases(t)
}
