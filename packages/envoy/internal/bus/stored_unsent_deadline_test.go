package bus

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldDeadline is a context whose deadline the row ends (end), at a moment the row picks rather
// than one a clock picks: Err answers context.DeadlineExceeded from then on, as an ended deadline
// does, and a context made from it ends with it.
type heldDeadline struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func newHeldDeadline() *heldDeadline {
	return &heldDeadline{Context: context.Background(), done: make(chan struct{})}
}

func (d *heldDeadline) Done() <-chan struct{} { return d.done }

func (d *heldDeadline) Err() error {
	select {
	case <-d.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (d *heldDeadline) end() { d.once.Do(func() { close(d.done) }) }

// A stored publish made under no lock whose connection drops between the publish's wait for its
// connection (publishStoredEnvelope) and its send, and whose deadline ends while the send waits
// for the connection to come back (RequestOnConnection, connForRequest), was never sent: it
// answers the loss, unsent (ErrRequestLostWithConnection, RequestUnsent), and not
// ErrUnacknowledged, since the stream cannot hold what was never sent, so a caller that counts
// what it stored (cmd/listener's sender limit) counts nothing for it. The row's seam
// (withBeforeStoredSend) runs once the publish's own wait has read the connection connected and
// its send is due: it cuts the connection, refusing every reconnect (testnats.ReplyHold.Cut), and
// returns once nats.go reads the connection down. The deadline ends at the first pass of a wait
// for the reconnect after that (WithReconnectWaitTick).
//
// The control is sendStored reading ctx as live for that send, as it is read before the send's
// wait: the deadline's end reads as a send nothing answered, and the publish's error wraps
// ErrUnacknowledged.
func TestAStoredPublishWhoseDeadlineEndsInItsReconnectWaitIsTheUnsentLoss(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	ctx := newHeldDeadline()
	var armed, cut, ended atomic.Bool
	var client *Client
	client, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1),
		withBeforeStoredSend(func(resend bool) {
			if resend || !armed.CompareAndSwap(true, false) {
				return
			}
			hold.Cut()
			testwait.Eventually(t, "nats.go to read the cut connection down", func() bool { return !natsReadsConnected(client) })
			cut.Store(true)
		}),
		WithReconnectWaitTick(func() {
			if cut.Load() && ended.CompareAndSwap(false, true) {
				ctx.end()
			}
		}))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(hold.Restore)
	subject := contracts.AgentSubject(contracts.NoProject, "ses_stored_unsent_deadline")
	armed.Store(true)
	_, err = client.PublishStoredAck(ctx, subject, contracts.Envelope{Topic: subject, Source: "test", DedupeKey: "stored-unsent-deadline"}, "stored-unsent-deadline")
	if !ended.Load() {
		t.Fatalf("the publish answered %v before its deadline ended in a wait for the reconnect, so the row shows nothing", err)
	}
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("a publish whose deadline ended while its send waited for the reconnect answered %v (unsent: %t), want ErrRequestLostWithConnection, unsent, and no ErrUnacknowledged: it was never sent", err, RequestUnsent(err))
	}
}
