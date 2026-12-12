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

func TestAGapFoundMidRunAppliesItsRepairedEventsFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		setProjects bool
	}{{"case-1-set-rank-projects", true}, {"case-2-fetch-remakes", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testMidRunGap(t, tc.setProjects)
		})
	}
}

func testMidRunGap(t *testing.T, setProjects bool) {
	t.Helper()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	feed := capturedFeed(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.ReadDispatchEvent = feed.read
	spec.CheckpointEvery = 100 * time.Millisecond
	spec.ReceiveHeartbeat = 500 * time.Millisecond
	spec.AckWait = testwait.Remaining(t)
	var eventsMu sync.Mutex
	var events []json.RawMessage
	var envelopes [][]byte
	entered, release := make(chan struct{}), make(chan struct{})
	var seen, released sync.Once
	spec.ReadDispatchLog = func(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
		seen.Do(func() { close(entered) })
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
		}
		eventsMu.Lock()
		defer eventsMu.Unlock()
		page := []json.RawMessage{}
		for i, raw := range events {
			if int64(i+1) > after && len(page) < limit {
				page = append(page, raw)
			}
		}
		return page, nil
	}
	handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		issue, ok := fact.(DispatchIssue)
		if !ok {
			return Result{}, fmt.Errorf("unexpected fact %T", fact)
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, fmt.Sprint(issue.Seq))
		return Result{}, err
	})
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var runErr error
	go func() { runErr = consumers.Run(runCtx, handler); close(done) }()
	defer func() {
		released.Do(func() { close(release) })
		cancel()
		<-done
		if runErr != nil {
			t.Errorf("Run: %v", runErr)
		}
	}()
	for n := 1; n <= 4; n++ {
		feed.renumbered(t, capturedIssueUpdatedEnvelope(t), int64(n))
		raw, found, err := feed.read(ctx, "CAPTURE-3", int64(n))
		if err != nil || !found {
			t.Fatalf("read event %d: found=%t err=%v", n, found, err)
		}
		raw = editedJSON(t, raw, func(fields map[string]any) { fields["seq"], fields["created_at"] = n, nowStamp() })
		feed.store("CAPTURE-3", int64(n), raw)
		eventsMu.Lock()
		events = append(events, raw)
		eventsMu.Unlock()
		envelopes = append(envelopes, envelopeJSON(t, fmt.Sprintf("dispatch-%d", n), "dispatch", string(raw)))
	}
	name := dispatchConsumerName(spec.Project)
	subject := "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	publish(t, js, subject, envelopes[0])
	waitDelivered(t, stream, name)
	testwait.Eventually(t, "the first event was checkpointed", func() bool { return storedStreamSeq(t, pool, name) == 1 })

	// Keep the receiver from remaking the missing durable until the loss is in the stream.
	var setter chan error
	var four uint64
	func() {
		consumers.mu.Lock()
		defer consumers.mu.Unlock()
		if setProjects {
			setter = make(chan error, 1)
			started := make(chan struct{})
			go func() { close(started); setter <- consumers.SetRankProjects(ctx, []string{"OTH"}) }()
			<-started
		}
		if err := stream.DeleteConsumer(ctx, name); err != nil {
			t.Fatal(err)
		}
		publish(t, js, subject, envelopes[1])
		publish(t, js, subject, envelopes[2])
		if err := stream.Purge(ctx, jetstream.WithPurgeSequence(4)); err != nil {
			t.Fatal(err)
		}
		four = publish(t, js, subject, envelopes[3]).Sequence
	}()
	if setter != nil {
		select {
		case err := <-setter:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
			t.Fatal("SetRankProjects did not return")
		}
	}
	select {
	case <-entered:
	case <-done:
		t.Fatalf("Run returned while finding the gap: %v", runErr)
	case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
		t.Fatal("repair did not read the log")
	}
	// The fetch parks on the repair's gate (fetchParkedLine) before the read is released, and
	// from then on nothing is fetched until the repair opens the gate. A fetch that does not wait
	// on the gate delivers event 4 instead; either ends the wait, and the delivery decides.
	delivered := func() uint64 {
		item, err := stream.Consumer(ctx, name)
		if err != nil {
			return 0
		}
		info, err := item.Info(ctx)
		if err != nil {
			return 0
		}
		return info.Delivered.Stream
	}
	testwait.Eventually(t, "the Dispatch fetch parked on the repair's gate, or event 4 delivered", func() bool {
		return logLine(logs.String(), fetchParkedLine, "consumer="+name) != "" || delivered() >= four
	})
	select {
	case <-done:
		t.Fatalf("Run returned while repair was held: %v", runErr)
	default:
	}
	if got := delivered(); got >= four {
		t.Fatalf("event 4 was fetched while repair was held: the durable delivered through stream sequence %d", got)
	}
	released.Do(func() { close(release) })
	testwait.Eventually(t, "events 2 and 3 before event 4", func() bool { return len(writeHandlers(t, pool)) == 4 })
	if got, want := writeHandlers(t, pool), []string{"1", "2", "3", "4"}; !slices.Equal(got, want) {
		t.Fatalf("applied %v, want %v", got, want)
	}
	var epochs int
	if err := pool.QueryRow(ctx, `select count(*) from intake_epochs where consumer = $1`, name).Scan(&epochs); err != nil || epochs != 2 {
		t.Fatalf("epochs=%d err=%v, want two", epochs, err)
	}
	select {
	case <-done:
		t.Fatalf("Run returned after repair: %v", runErr)
	default:
	}
}
