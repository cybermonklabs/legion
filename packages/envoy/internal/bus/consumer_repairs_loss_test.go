package bus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A past-end repair (consumerRepairs.repairPastEnd) whose call of the repair bucket reaches the
// server, which answers it, while the hold (testnats.ReplyHold) withholds that answer, and whose
// connection the hold then cuts, refusing every reconnect, ends with ErrRepairStoreFailed, the
// loss (ErrRequestLostWithConnection) under it, within 100 ms of nats.go's report of the drop and
// while the connection is still down. It sends no delete or create of the session's consumer,
// which still stands, and the repair made again once the connection is back, as the session's
// next restart makes it, replaces the consumer at the stream's first sequence. One row loses the
// request of each of the repair store's calls: the bucket's create (repairStore.api), and, on the
// bucket that create made, the read of the claim (repairStore.message) and the claim's write
// (repairStore.write). A lost create or write may have landed: the repair made again finds the
// bucket that create made, and the claim that write made, which is its own and which it renews.
//
//nolint:paralleltest // each row bounds the repair's answer to 100 ms after nats.go reports the drop.
func TestARepairBucketCallLostWithItsConnectionEndsTheRepair(t *testing.T) {
	for _, row := range []struct {
		name string
		// prefix is the subject of the request whose answer the hold withholds.
		prefix string
	}{
		{"repairStore.api: the bucket's create", jsAPI("STREAM.CREATE", repairStream)},
		{"repairStore.message: the claim's read", jsAPI("STREAM.MSG.GET", repairStream)},
		{"repairStore.write: the claim's write", repairSubjectPrefix},
	} {
		t.Run(row.name, func(t *testing.T) {
			uri := testnats.URL(t)
			rig := newRepairRig(t, uri, "ses_repair_lost")
			hold := testnats.StartReplyHold(t, uri)
			t.Cleanup(hold.Restore)
			// The holder's client goes through the hold, and the rig's owner, whose reads judge
			// the consumer, straight to the server, so the cut leaves those reads alone.
			through := *rig
			through.uri = hold.URL()
			h := through.holder(t, "holder", time.Now())
			client := h.repairs.store.client
			pastEnd := rig.pastEnd(t, h)
			calls := rig.restartCalls(t, h)
			var deletes, creates atomic.Int32
			deleteNow, createNow := calls.delete, calls.create
			calls.delete = func(ctx context.Context) error {
				deletes.Add(1)
				return deleteNow(ctx)
			}
			calls.create = func(ctx context.Context) (SessionConsumerStart, error) {
				creates.Add(1)
				return createNow(ctx)
			}

			report := watchDropReport(t, client.Connection())
			ctx, cancel := context.WithTimeout(context.Background(), jetStreamPlaceWait)
			defer cancel()
			held := heldNow(hold, row.prefix)
			var (
				repaired   bool
				answeredAt time.Time
			)
			answers := runHeld(func() error {
				_, ok, err := h.repairs.repairPastEnd(ctx, rig.session, pastEnd, calls)
				repaired, answeredAt = ok, time.Now()
				return err
			})
			awaitWithheld(t, "the repair's request on "+row.prefix, held, withFlush, answers)
			cut := time.Now()
			hold.Cut()
			err := testwait.Receive(t, "the repair's answer after the cut", answers)
			connected := natsReadsConnected(client)
			afterReport := report.since(t, answeredAt)
			t.Logf("answer %s after the cut and %s after nats.go reported the drop: %v", answeredAt.Sub(cut), afterReport, err)
			if !errors.Is(err, ErrRequestLostWithConnection) {
				t.Fatalf("the repair whose request on %s the drop lost answered %v, want ErrRequestLostWithConnection", row.prefix, err)
			}
			requireCause(t, err, ErrRepairStoreFailed, "the repair whose request the drop lost")
			if afterReport > 100*time.Millisecond {
				t.Errorf("the repair answered the loss %s after nats.go reported the drop, want within 100 ms", afterReport)
			}
			if connected {
				t.Error("the repair answered the loss only once the connection was back, want it still down")
			}
			if repaired || deletes.Load() != 0 || creates.Load() != 0 {
				t.Errorf("the repair whose request the drop lost repaired %t after %d deletes and %d creates, want none", repaired, deletes.Load(), creates.Load())
			}
			rig.requireStands(t, pastEnd.Created, "the repair whose request the drop lost removes nothing")

			hold.Restore()
			testwait.Until(t, "the holder's client to reconnect once the hold was restored", func() (string, bool) {
				return client.Connection().Status().String(), natsReadsConnected(client)
			})
			start, again, err := h.repairs.repairPastEnd(testwait.Context(t), rig.session, pastEnd, calls)
			if err != nil || !again || start.StartSeq != 1 {
				t.Fatalf("the repair made again once the connection was back = %+v, %t, %v; want the consumer created again at the stream's first sequence 1", start, again, err)
			}
			rig.requireReplaced(t, pastEnd.Created, "the repair made again once the connection was back")
		})
	}
}
