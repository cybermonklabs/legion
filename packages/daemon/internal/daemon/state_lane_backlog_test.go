package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// stateProgressNotices records each publish through the rig's publisher before reporting its
// progress, so a producer can wait for the drain without reading the publisher without its lock.
type stateProgressNotices struct {
	outboxNotices
	afterPublish func(context.Context)
}

func (p *stateProgressNotices) Publish(ctx context.Context, topic, message string, payload any, urgency texts.Urgency, key string) (string, error) {
	id, err := p.outboxNotices.Publish(ctx, topic, message, payload, urgency, key)
	if err == nil {
		p.afterPublish(ctx)
	}
	return id, err
}

// The state lane drains an existing backlog while new transactions commit, publishing every row
// once in contiguous sequence order. Each message keeps one transaction's events in their written
// order; a transaction over stateMessageBound spans consecutive bounded messages with more only
// on its non-final parts. New commits neither hold the backlog nor disappear when a drain ends.
func TestTheStateLaneDrainsABacklogWhileStateIsWritten(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	const backlogTransactions, concurrentTransactions = 1_002, 204
	type transaction struct {
		events    []stateEvent
		ids       []int64
		oversized bool
		messages  int
	}
	transactions := make([]transaction, backlogTransactions+concurrentTransactions)
	var backlogRows, concurrentRows, backlogMessageCount, concurrentMessageCount int
	for i := range transactions {
		want := &transactions[i]
		key := fmt.Sprintf("LEGION-%d", i+1)
		want.oversized = i == backlogTransactions/2 || i == backlogTransactions+concurrentTransactions/2
		want.messages = 1
		if want.oversized {
			// Two blocks fit in a message and a third does not. The issue key identifies the
			// transaction and cap identifies each event's position within it.
			for j := range 4 {
				block, err := json.Marshal(map[string]any{"cap": j + 1, "waiting": slices.Repeat([]string{key}, 25_000)})
				if err != nil {
					t.Fatal(err)
				}
				want.events = append(want.events, stateEvent{Kind: "admission", Admission: block})
			}
			want.messages = 2
		} else {
			for j := range 1 + i%3 {
				old := json.RawMessage(`null`)
				if j > 0 {
					old = json.RawMessage(fmt.Sprintf("%d", j-1))
				}
				want.events = append(want.events, stateEvent{Kind: "change", Issue: key,
					Changes: []record.StateFieldChange{{Field: record.StateFieldSlot, Old: old, New: json.RawMessage(fmt.Sprintf("%d", j))}}})
			}
		}
		if i < backlogTransactions {
			backlogRows += len(want.events)
			backlogMessageCount += want.messages
		} else {
			concurrentRows += len(want.events)
			concurrentMessageCount += want.messages
		}
	}
	writeTransaction := func(want *transaction) stateWrite {
		return func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			for _, event := range want.events {
				var payload record.OutboxPayload
				if want.oversized {
					payload = record.StateAdmission{Project: "LEGION", Run: stateTestRun, Admission: event.Admission}
				} else {
					payload = record.StateChange{Project: "LEGION", Run: stateTestRun, Issue: event.Issue, Changes: event.Changes}
				}
				row, err := record.NewOutboxRow("LEGION", payload, time.Now())
				if err != nil {
					return err
				}
				if err := records.Enqueue(ctx, tx, row); err != nil {
					return err
				}
			}
			return nil
		}
	}
	for i := range backlogTransactions {
		want := &transactions[i]
		want.ids = r.commit(t, r.records, writeTransaction(want))
	}
	if rows := r.stateRows(t); len(rows) != backlogRows || len(rows) < 2_000 {
		t.Fatalf("the initial backlog holds %d state rows, want %d and at least 2,000", len(rows), backlogRows)
	}

	publishedCount := func() int {
		r.publisher.mu.Lock()
		defer r.publisher.mu.Unlock()
		return len(r.publisher.publish)
	}
	publishing := make(chan struct{})
	firstCommit := make(chan struct{})
	committed := make(chan struct{}, 1)
	producerDone := make(chan struct{})
	r.runner.notices = &stateProgressNotices{outboxNotices: r.publisher, afterPublish: func(ctx context.Context) {
		if publishedCount() == 50 {
			close(publishing)
			// Hold this publish until the first live transaction commits, so overlap does not
			// depend on how quickly the scheduler runs the producer.
			select {
			case <-firstCommit:
			case <-producerDone:
			case <-ctx.Done():
			}
		}
	}}
	var publishedAtProducerStart, publishedAtProducerDone, commitsBeforeBacklogDrained int
	var producerErr error
	produce := func() error {
		select {
		case <-publishing:
		case <-ctx.Done():
			return ctx.Err()
		}
		publishedAtProducerStart = publishedCount()
		workerCtx := store.ForConcurrentWorker(ctx)
		for i := backlogTransactions; i < len(transactions); i++ {
			want := &transactions[i]
			ids, err := r.commitIDs(workerCtx, r.records, writeTransaction(want))
			if err != nil {
				return fmt.Errorf("commit concurrent transaction %d: %w", i, err)
			}
			want.ids = ids
			if publishedCount() < backlogMessageCount {
				commitsBeforeBacklogDrained++
			}
			if i == backlogTransactions {
				close(firstCommit)
			}
			select {
			case committed <- struct{}{}:
			default:
			}
		}
		publishedAtProducerDone = publishedCount()
		return nil
	}
	go func() {
		defer close(producerDone)
		producerErr = produce()
	}()
	defer func() {
		cancel()
		<-producerDone
	}()

	started := time.Now()
	producerFinished := false
	for {
		drained, _ := r.runner.drain(store.ForConcurrentWorker(ctx), "LEGION", stateKinds)
		if !drained || ctx.Err() != nil {
			t.Fatalf("the state lane did not drain (%v); log:\n%s", ctx.Err(), r.logged.String())
		}
		if producerFinished {
			if rows := r.stateRows(t); len(rows) != 0 {
				t.Fatalf("state rows left after the producer and final drain = %d, want none", len(rows))
			}
			break
		}
		// A commit may follow the drain's empty read. Wait for that commit or the producer's
		// end, then drain again, including one final drain after observing the producer end.
		select {
		case <-producerDone:
			if producerErr != nil {
				t.Fatal(producerErr)
			}
			producerFinished = true
		case <-committed:
		case <-ctx.Done():
			t.Fatalf("waiting for a concurrent state commit: %v", ctx.Err())
		}
	}
	elapsed := time.Since(started)
	if publishedAtProducerStart <= 0 || publishedAtProducerStart >= backlogMessageCount || commitsBeforeBacklogDrained == 0 {
		t.Fatalf("producer overlap: started at publish %d, finished at %d, committed %d transactions before the backlog's %d messages finished",
			publishedAtProducerStart, publishedAtProducerDone, commitsBeforeBacklogDrained, backlogMessageCount)
	}
	t.Logf("backlog: %d rows / %d messages; concurrent: %d rows / %d messages; publishedAtProducerStart=%d publishedAtProducerDone=%d commitsBeforeBacklogDrained=%d; elapsed drain duration=%s",
		backlogRows, backlogMessageCount, concurrentRows, concurrentMessageCount,
		publishedAtProducerStart, publishedAtProducerDone, commitsBeforeBacklogDrained, elapsed)

	published := statesPublished(t, r.publisher, 0)
	wire := r.publisher.publishes()
	totalRows := backlogRows + concurrentRows
	if totalRows < 2_400 || len(published) < 1_200 || len(published) != backlogMessageCount+concurrentMessageCount {
		t.Fatalf("committed %d rows and published %d messages, want at least 2,400 rows and exactly %d messages (at least 1,200)",
			totalRows, len(published), backlogMessageCount+concurrentMessageCount)
	}
	stateID := published[0].message.StateID
	var previousSeq int64
	var messageIndex, publishedEvents int
	for txIndex, want := range transactions {
		if len(want.ids) != len(want.events) {
			t.Fatalf("transaction %d queued %d rows, want %d events", txIndex, len(want.ids), len(want.events))
		}
		parts := want.messages
		count := len(want.events) / parts
		firstMessage := messageIndex
		var offset int
		var events []json.RawMessage
		for part := range parts {
			state := published[messageIndex]
			message := state.message
			if len(state.events) != count || message.FirstSeq != previousSeq+1 || message.Seq != previousSeq+int64(count) {
				t.Fatalf("transaction %d part %d: message %d carries %d events at %d-%d, want %d at %d-%d",
					txIndex, part, messageIndex, len(state.events), message.FirstSeq, message.Seq, count, previousSeq+1, previousSeq+int64(count))
			}
			if message.Project != "LEGION" || message.Run != stateTestRun || message.StateID != stateID ||
				state.key != record.OutboxKey(want.ids[offset]) || message.At != published[firstMessage].message.At {
				t.Fatalf("transaction %d part %d: project=%q run=%q stateId=%q key=%q at=%q, want LEGION / %s / %s / %s / %s",
					txIndex, part, message.Project, message.Run, message.StateID, state.key, message.At,
					stateTestRun, stateID, record.OutboxKey(want.ids[offset]), published[firstMessage].message.At)
			}
			requireMoreAndBound(t, wire[messageIndex].payload, part == parts-1, fmt.Sprintf("transaction %d part %d", txIndex, part))
			for i, event := range state.events {
				expected := want.events[offset+i]
				expected.Seq = message.FirstSeq + int64(i)
				if event.Seq != message.FirstSeq+int64(i) || !reflect.DeepEqual(event, expected) {
					t.Fatalf("transaction %d event %d at sequence %d differs: got kind=%s issue=%s, want kind=%s issue=%s and its exact field values",
						txIndex, offset+i, expected.Seq, event.Kind, event.Issue, expected.Kind, expected.Issue)
				}
			}
			events = append(events, message.Events...)
			offset += count
			publishedEvents += count
			previousSeq = message.Seq
			messageIndex++
		}
		if want.oversized {
			whole := published[firstMessage].message
			whole.More, whole.Seq, whole.Events = false, previousSeq, events
			encoded, err := json.Marshal(whole)
			if err != nil {
				t.Fatal(err)
			}
			if size := stateCarried(encoded); size <= stateMessageBound {
				t.Fatalf("transaction %d carries %d bytes together, within stateMessageBound=%d: the case splits nothing", txIndex, size, stateMessageBound)
			}
		}
	}
	if publishedEvents != totalRows || previousSeq != int64(totalRows) || messageIndex != len(published) {
		t.Fatalf("published %d events through sequence %d in %d messages, want all %d rows in %d messages",
			publishedEvents, previousSeq, messageIndex, totalRows, len(published))
	}
}
