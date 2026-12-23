package store

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A reconciliation which waits for the key's newest entry owns its deadline on the registry's
// timer clock. Passing that deadline ends the read and keeps a row the delete did not remove.
func TestDeleteReconciliationNewestReadWaitRunsOnTheRegistryClock(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, _ := coldRegistry(t, conn)
	const session, machine, topic = "ses_history_clock", "example-host", "notifications.history"
	if _, err := reg.Upsert(Interest{SessionID: session, MachineID: machine}, []string{topic}); err != nil {
		t.Fatalf("seed interest: %v", err)
	}
	base, epoch := reg.watcher.Handle()
	testwait.Bubble(t, func(t testing.TB) {
		fake := clocktest.New(registryClockStart)
		reg.timers = fake
		began := make(chan context.Context, 1)
		// This read stub reads no stream. Keep the real client's refusal notifier outside the bubble.
		kv := bus.NewKeyValue(deleteNewestDeadlineRead{KeyValue: base.Legacy(), began: began}, base.WatchHandle(), nil)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		ended := make(chan struct{})
		go func() {
			reg.reconcileDeleted(ctx, kv, epoch, session, 0, false)
			close(ended)
		}()
		read := testwait.Receive(t, "the delete reconciliation to begin its read of the key's newest entry", began)
		fake.Advance(bus.RequestTimeout)
		// The read's context derives from the clock's. Let cancellation propagate without
		// advancing the bubble's machine clock to the deadline this test must reject.
		synctest.Wait()
		select {
		case <-read.Done():
			if !errors.Is(read.Err(), context.DeadlineExceeded) {
				t.Errorf("the read ended with %v, want the registry clock's deadline", read.Err())
			}
		default:
			t.Error("the read still waits after the registry clock passed its production deadline")
		}
		// End the held read even on the broken implementation, before closing its client.
		cancel()
		testwait.Receive(t, "the delete reconciliation to return after its read ended", ended)
	})
	if got := reg.Match(machine, topic); len(got) != 1 || got[0].SessionID != session {
		t.Fatalf("a read refusal after a delete that removed nothing lost its row: %v", got)
	}
}

// The real bucket and cache remain in use; only this read of the key's newest entry stays
// unanswered until its context ends (bus.LeaderReads, which bus.KeyValue.NewestFromLeader takes
// from the handle's bucket).
type deleteNewestDeadlineRead struct {
	natsgo.KeyValue
	began chan<- context.Context
}

func (r deleteNewestDeadlineRead) NewestFromLeader(ctx context.Context, _ string) (natsgo.KeyValueEntry, error) {
	r.began <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}
