package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// dispatchHistory is a fake Dispatch's event log: each event it makes is stamped with the time it
// is made, as Dispatch stamps an event when it writes it, stored in the feed the read-back reads,
// and served by id from the global log the repair reads (ConsumerSpec.ReadDispatchLog).
type dispatchHistory struct {
	t    *testing.T
	feed *dispatchFeed

	mu     sync.Mutex
	events map[int64]json.RawMessage
	afters []int64
}

// nowStamp is the time now as Dispatch writes an event's created_at: a repair applies no event
// created before its consumer's chain began (record.IntakeEpoch.ChainStartedAt), so a test event
// a repair must apply is stamped when the test makes it, as Dispatch stamps one when it writes it.
func nowStamp() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func newDispatchHistory(t *testing.T) *dispatchHistory {
	t.Helper()
	return &dispatchHistory{t: t, feed: capturedFeed(t), events: map[int64]json.RawMessage{}}
}

// make writes issue event id of key, whose seq is id, and answers its envelope.
func (h *dispatchHistory) make(id int64, key string) []byte {
	h.t.Helper()
	h.feed.renumbered(h.t, capturedIssueUpdatedEnvelope(h.t), id)
	raw, found, err := h.feed.read(context.Background(), "CAPTURE-3", id)
	if err != nil || !found {
		h.t.Fatalf("read the made event %d: found=%t err=%v", id, found, err)
	}
	raw = editedJSON(h.t, raw, func(fields map[string]any) {
		fields["seq"] = id
		fields["issue_key"] = key
		fields["created_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		if payload, ok := fields["payload"].(map[string]any); ok {
			payload["key"] = key
		}
	})
	h.feed.store(key, id, raw)
	h.mu.Lock()
	h.events[id] = raw
	h.mu.Unlock()
	return envelopeJSON(h.t, fmt.Sprintf("dispatch-%d", id), "dispatch", string(raw))
}

// publish makes event id of key and publishes it on key's subject.
func (h *dispatchHistory) publish(js jetstream.JetStream, id int64, key string) *jetstream.PubAck {
	h.t.Helper()
	return publish(h.t, js, "notifications.dispatch.issue."+key+".issue.updated", h.make(id, key))
}

// log is the global log: the events after after, in id order, at most limit.
func (h *dispatchHistory) log(_ context.Context, after int64, limit int) ([]json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.afters = append(h.afters, after)
	ids := make([]int64, 0, len(h.events))
	for id := range h.events {
		if id > after {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	page := []json.RawMessage{}
	for _, id := range ids {
		if len(page) == limit {
			break
		}
		page = append(page, h.events[id])
	}
	return page, nil
}

// reads is the after of every log read made so far.
func (h *dispatchHistory) reads() []int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.afters)
}

// seqWrites records each applied Dispatch issue as its seq, and each foreign issue as foreign-<seq>.
func seqWrites() Handler {
	return handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		var mark string
		switch fact := fact.(type) {
		case DispatchIssue:
			mark = strconv.FormatInt(fact.Seq, 10)
		case ForeignIssue:
			mark = fmt.Sprintf("foreign-%d", fact.Seq)
		default:
			return Result{}, nil
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, mark)
		return Result{}, err
	})
}

// sortedWrites is writeHandlers in numeric order.
func sortedWrites(t *testing.T, pool interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select handler from intake_test_writes`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(got, func(a, b string) int {
		x, errA := strconv.Atoi(a)
		y, errB := strconv.Atoi(b)
		if errA != nil || errB != nil {
			return strings.Compare(a, b)
		}
		return x - y
	})
	return got
}

func numbers(from, to int) []string {
	var out []string
	for n := from; n <= to; n++ {
		out = append(out, strconv.Itoa(n))
	}
	return out
}

// openGaps counts consumer's unresolved coverage gaps.
func openGaps(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, consumer string) int {
	t.Helper()
	var open int
	if err := pool.QueryRow(context.Background(), `select count(*) from intake_epochs
		where consumer = $1 and gap_reason is not null and gap_resolved_at is null`, consumer).Scan(&open); err != nil {
		t.Fatal(err)
	}
	return open
}

// windowSpec is consumerSpec with a short checkpoint period and nak delay, reading Dispatch from h.
func windowSpec(h *dispatchHistory) ConsumerSpec {
	spec := consumerSpec(&lockedBuffer{})
	spec.ReadDispatchEvent = h.feed.read
	spec.CheckpointEvery = 100 * time.Millisecond
	spec.NakDelay = 100 * time.Millisecond
	spec.AckWait = time.Minute
	return spec
}

// Dispatch's outbox publishes the events of different issues out of id order: event 5 (CAPTURE-4)
// reaches the stream before event 4 (CAPTURE-3). Retention takes event 5 alone, so the first
// event the stream still holds after the gap has a lower id than the event it lost. The repair
// reads past that first retained id, and every event applies once.
func TestARepairReadsALostEventWhoseIDIsAboveTheFirstRetainedOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	h := newDispatchHistory(t)
	spec := windowSpec(h)
	name := dispatchConsumerName(spec.Project)
	stop := startConsume(t, js, spec, pool, seqWrites())
	for id := int64(1); id <= 3; id++ {
		h.publish(js, id, "CAPTURE-3")
	}
	waitDelivered(t, stream, name)
	testwait.Eventually(t, "the checkpoint at event 3", func() bool { return storedStreamSeq(t, pool, name) == 3 })
	stop()
	if err := stream.DeleteConsumer(ctx, name); err != nil {
		t.Fatal(err)
	}
	four := h.make(4, "CAPTURE-3")
	five := h.publish(js, 5, "CAPTURE-4")
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", four)
	for id := int64(6); id <= 9; id++ {
		h.publish(js, id, "CAPTURE-3")
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(five.Sequence+1)); err != nil {
		t.Fatal(err)
	}
	spec.ReadDispatchLog = h.log
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer runConsumers(t, consumers, seqWrites())()
	testwait.Eventually(t, "the gap resolved", func() bool { return openGaps(t, pool, name) == 0 })
	waitDelivered(t, stream, name)
	if got := sortedWrites(t, pool); !slices.Equal(got, numbers(1, 9)) {
		t.Fatalf("applied %v, want each of events 1 to 9 once: event 5, lost with an id above the first retained event's, must be re-read", got)
	}
}

// The other end of the same reordering: event 3 (CAPTURE-4) reaches the stream after event 4
// (CAPTURE-3), so the checkpoint's Dispatch id is 4 while event 3 is still to come. Retention takes
// event 3. The repair reads below the checkpoint's id, and every event applies once.
func TestARepairReadsALostEventWhoseIDIsBelowTheCheckpoints(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	h := newDispatchHistory(t)
	spec := windowSpec(h)
	name := dispatchConsumerName(spec.Project)
	stop := startConsume(t, js, spec, pool, seqWrites())
	h.publish(js, 1, "CAPTURE-3")
	h.publish(js, 2, "CAPTURE-3")
	threeEnvelope := h.make(3, "CAPTURE-4")
	h.publish(js, 4, "CAPTURE-3")
	waitDelivered(t, stream, name)
	testwait.Eventually(t, "the checkpoint at event 4, the third message", func() bool {
		var id *int64
		err := pool.QueryRow(ctx, `select checkpoint_dispatch_id from intake_epochs where consumer = $1 order by epoch desc limit 1`, name).Scan(&id)
		return err == nil && id != nil && *id == 4 && storedStreamSeq(t, pool, name) == 3
	})
	stop()
	if err := stream.DeleteConsumer(ctx, name); err != nil {
		t.Fatal(err)
	}
	three := publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.updated", threeEnvelope)
	for id := int64(5); id <= 9; id++ {
		h.publish(js, id, "CAPTURE-3")
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(three.Sequence+1)); err != nil {
		t.Fatal(err)
	}
	spec.ReadDispatchLog = h.log
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer runConsumers(t, consumers, seqWrites())()
	testwait.Eventually(t, "the gap resolved", func() bool { return openGaps(t, pool, name) == 0 })
	waitDelivered(t, stream, name)
	if got := sortedWrites(t, pool); !slices.Equal(got, numbers(1, 9)) {
		t.Fatalf("applied %v, want each of events 1 to 9 once: event 3, lost with an id below the checkpoint's, must be re-read", got)
	}
}

// A consumer created for the first time starts at the next message, and loses its durable before
// it acknowledges anything. The repair of the range it lost reads from the cursor the new consumer
// was given, not from the log's first event: events 1 and 2, published before the consumer
// existed, are history and never apply.
func TestANewConsumerLostBeforeItsFirstAckReplaysNoHistory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	h := newDispatchHistory(t)
	spec := windowSpec(h)
	name := dispatchConsumerName(spec.Project)
	h.publish(js, 1, "CAPTURE-3")
	h.publish(js, 2, "CAPTURE-3")
	startConsume(t, js, spec, pool, seqWrites())()
	if err := stream.DeleteConsumer(ctx, name); err != nil {
		t.Fatal(err)
	}
	var last *jetstream.PubAck
	for id := int64(3); id <= 9; id++ {
		last = h.publish(js, id, "CAPTURE-3")
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(last.Sequence)); err != nil {
		t.Fatal(err)
	}
	spec.ReadDispatchLog = h.log
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer runConsumers(t, consumers, seqWrites())()
	testwait.Eventually(t, "the gap resolved", func() bool { return openGaps(t, pool, name) == 0 })
	waitDelivered(t, stream, name)
	if got := sortedWrites(t, pool); !slices.Equal(got, numbers(3, 9)) {
		t.Fatalf("applied %v, want events 3 to 9 once: events 1 and 2 were published before the consumer existed", got)
	}
	if reads := h.reads(); slices.Contains(reads, 0) {
		t.Fatalf("the repair read the global log from event 0: %v", reads)
	}
}

// A consumer created on a stream that holds no Dispatch message has no Dispatch cursor until it
// acknowledges one. When it loses its durable before that, no range of the global log is known to
// cover what it lost, so the repair reads none: intake stops with an error naming the boot's
// listing and catch-up, which the daemon's restart runs and which resolves the gap.
func TestADispatchGapWithNoCursorStopsIntakeForTheBootCatchUp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	h := newDispatchHistory(t)
	spec := windowSpec(h)
	name := dispatchConsumerName(spec.Project)
	startConsume(t, js, spec, pool, seqWrites())()
	if err := stream.DeleteConsumer(ctx, name); err != nil {
		t.Fatal(err)
	}
	var last *jetstream.PubAck
	for id := int64(1); id <= 9; id++ {
		last = h.publish(js, id, "CAPTURE-3")
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(last.Sequence)); err != nil {
		t.Fatal(err)
	}
	spec.ReadDispatchLog = h.log
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- consumers.Run(runCtx, seqWrites()) }()
	err = testwait.ReceiveWithin(t, 30*time.Second, "Run's error for a Dispatch gap with no cursor",
		"intake must stop for the boot's listing and catch-up instead of reading the global log from its start", done)
	if err == nil || !strings.Contains(err.Error(), "listing and catch-up") {
		t.Fatalf("Run = %v, want an error naming the boot's listing and catch-up", err)
	}
	if reads := h.reads(); len(reads) != 0 {
		t.Fatalf("the repair read the global log after %v, want no read", reads)
	}
	if got := sortedWrites(t, pool); len(got) != 0 {
		t.Fatalf("applied %v, want nothing before the boot's catch-up", got)
	}
}

// The first message the stream holds after a gap does not decode. The live path gives such a
// message up and goes on; the repair does not need it either: the gap resolves, the lost events
// apply, and so does the event after the undecodable one.
func TestAnUndecodableMessageAtTheGapsEdgeDoesNotHoldDispatchIntake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	h := newDispatchHistory(t)
	spec := windowSpec(h)
	name := dispatchConsumerName(spec.Project)
	stop := startConsume(t, js, spec, pool, seqWrites())
	for id := int64(1); id <= 3; id++ {
		h.publish(js, id, "CAPTURE-3")
	}
	waitDelivered(t, stream, name)
	testwait.Eventually(t, "the checkpoint at event 3", func() bool { return storedStreamSeq(t, pool, name) == 3 })
	stop()
	if err := stream.DeleteConsumer(ctx, name); err != nil {
		t.Fatal(err)
	}
	for id := int64(4); id <= 8; id++ {
		h.publish(js, id, "CAPTURE-3")
	}
	poison := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{`))
	h.publish(js, 9, "CAPTURE-3")
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(poison.Sequence)); err != nil {
		t.Fatal(err)
	}
	spec.ReadDispatchLog = h.log
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer runConsumers(t, consumers, seqWrites())()
	testwait.WithinPolling(t, testwait.Bounded(t, time.Minute, 5*time.Second), 50*time.Millisecond,
		"the gap resolved and event 9 applied", func() bool {
			return openGaps(t, pool, name) == 0 && slices.Contains(sortedWrites(t, pool), "9")
		})
	waitDelivered(t, stream, name)
	if got := sortedWrites(t, pool); !slices.Equal(got, numbers(1, 9)) {
		t.Fatalf("applied %v, want each of events 1 to 9 once", got)
	}
}

// A Dispatch repair whose log read keeps failing is given up at the same bound a failed message is:
// the gap resolves with a record of what was given up, and the fetch opens again.
func TestADispatchRepairThatKeepsFailingGivesUpWithARecord(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	h := newDispatchHistory(t)
	spec := windowSpec(h)
	spec.GiveUpDeliveries, spec.GiveUpAfter = 2, time.Nanosecond
	name := dispatchConsumerName(spec.Project)
	stop := startConsume(t, js, spec, pool, seqWrites())
	for id := int64(1); id <= 3; id++ {
		h.publish(js, id, "CAPTURE-3")
	}
	waitDelivered(t, stream, name)
	testwait.Eventually(t, "the checkpoint at event 3", func() bool { return storedStreamSeq(t, pool, name) == 3 })
	stop()
	if err := stream.DeleteConsumer(ctx, name); err != nil {
		t.Fatal(err)
	}
	var last *jetstream.PubAck
	for id := int64(4); id <= 8; id++ {
		last = h.publish(js, id, "CAPTURE-3")
	}
	h.publish(js, 9, "CAPTURE-3")
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(last.Sequence+1)); err != nil {
		t.Fatal(err)
	}
	var reads sync.Mutex
	attempts := 0
	spec.ReadDispatchLog = func(context.Context, int64, int) ([]json.RawMessage, error) {
		reads.Lock()
		defer reads.Unlock()
		attempts++
		return nil, errors.New("Dispatch's log answered 503")
	}
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer runConsumers(t, consumers, seqWrites())()
	testwait.WithinPolling(t, testwait.Bounded(t, time.Minute, 5*time.Second), 50*time.Millisecond,
		"the gap given up and event 9 applied", func() bool {
			return openGaps(t, pool, name) == 0 && slices.Contains(sortedWrites(t, pool), "9")
		})
	var note string
	if err := pool.QueryRow(ctx, `select coalesce(gap_note, '') from intake_epochs where consumer = $1 order by epoch desc limit 1`, name).Scan(&note); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(note, "gave up") || !strings.Contains(note, "503") {
		t.Fatalf("the given-up gap's note = %q, want it to say the repair gave up and why", note)
	}
	reads.Lock()
	defer reads.Unlock()
	if attempts != spec.GiveUpDeliveries {
		t.Fatalf("the repair read the log %d times, want the give-up bound, %d", attempts, spec.GiveUpDeliveries)
	}
}
