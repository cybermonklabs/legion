package intake

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A consumer working a backlog takes each message's acknowledgement window for that message's own
// work. JetStream starts that window when it delivers a message, not when the consumer's loop
// reaches it, so a message the client library fetched into its buffer spends the window queued
// behind the ones before it: with the library's default batch of 500, every message past the first
// few is redelivered while the consumer is still working, and each redelivery is prepared again —
// the Dispatch read an unrecorded issue's event makes — and takes the fact lock again before it is
// found already processed. That is work a consumer that is already behind pays instead of draining.
//
// What this row guards, and the only thing it guards, is consumerFetchBatch: it holds the fact
// handler on the first event of a backlog of twelve and, while that fact is in hand, reads what
// JetStream says the consumer owes an acknowledgement for. A consumer that fetches
// consumerFetchBatch messages owes no more than that however long a fact takes, so nothing it
// holds can spend its window behind another message's work.
//
// What becomes of a held backlog afterwards — every event delivered once and prepared once — is
// TestAFactHeldPastItsAcknowledgementWindowIsDeliveredOnceAndPreparedOnce's claim, and counting it
// here as well would say nothing about the fetch batch: once the handler is released the facts
// finish in milliseconds, and a larger batch would pass such a count.
func TestABacklogIsDeliveredOnceWhileEachFactTakesItsAcknowledgementWindow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	feed := newDispatchFeed()
	spec.ReadDispatchEvent = feed.read
	spec.AckWait = testwait.Remaining(t)
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	const backlog = 12
	for i := range backlog {
		key := fmt.Sprintf("CAPTURE-%d", 100+i)
		publish(t, js, "notifications.dispatch.issue."+key+".issue.updated", feed.published(t,
			fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":1,"notify":true,"type":"issue.updated","actor":{"kind":"user","id":"someone"},`+
				`"payload":{"key":%q,"status":"backlog","title":"a backlog event","parent":null,"rank":"A","labels":[],"resolved_repo":"sjawhar/legion"}}`, i+1, key, key)))
	}

	held := newHeldOnce()
	defer runConsumers(t, consumers, handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		held.hold(ctx)
		return Result{}, nil
	}))()
	select {
	case <-held.entered:
	case <-time.After(testwait.Remaining(t)):
		t.Fatal("the backlog's first fact never reached the handler")
	}

	read := testwait.Context(t)
	item, err := stream.Consumer(read, dispatchConsumerName(spec.Project))
	if err != nil {
		t.Fatalf("read the Dispatch consumer: %v", err)
	}
	info, err := item.Info(read)
	if err != nil {
		t.Fatalf("read the Dispatch consumer's info: %v", err)
	}
	if info.NumAckPending > 1 {
		t.Fatalf("the Dispatch consumer owes an acknowledgement for %d messages while the handler holds the backlog's first fact, want at most the one it fetches: the rest spend their window queued behind that work",
			info.NumAckPending)
	}
}
