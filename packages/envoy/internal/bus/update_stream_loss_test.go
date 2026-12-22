package bus

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// readsWhileDown counts the reads of a stream (StreamInfo) made while conn is not connected: the
// reads a step sends while nats.go reconnects conn, which nats.go refuses at once.
type readsWhileDown struct {
	nats.JetStreamContext
	conn *nats.Conn
	down atomic.Int32
}

func (r *readsWhileDown) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if !r.conn.IsConnected() {
		r.down.Add(1)
	}
	return r.JetStreamContext.StreamInfo(stream, opts...)
}

// An update whose answer the drop of its connection lost
// (ErrRequestLostWithConnection) is read back once the connection is back (updateStream,
// awaitReconnect), and the step succeeds on the stream that holds the update. The update reaches
// the server, which takes it and answers it, and the hold withholds that answer; the cut then
// drops the connection and refuses every reconnect until the row restores it, so the client's
// JetStream context answers the update the loss while the connection is down. A read of the
// stream made then is refused at once (ErrReconnecting), which is an answer, so a step that read
// back at once ended on an update that had landed. The row keeps the connection down until the
// step's wait for the reconnect has armed its RequestTimeout cap on the step's wait clock, a fake
// nothing moves: the step is then parked in that wait, and only the connection's return ends it.
// It counts the reads made while the connection was down.
//
// The control is updateStream without the wait for the reconnect: its read is made while the
// connection is down, the step answers the update's loss and the read's ErrReconnecting, and the
// row fails at its wait for the cap, the step having answered first.
func TestAnUpdateStreamWhoseAckTheDropLostWaitsForReconnectBeforeReadingBack(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := ConnectOwningStream([]string{hold.URL()}, answered(t, WithReplicas(1),
		WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour), WithReconnectWait(10*time.Millisecond))...)
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	js, err := JetStreamOn(conn, nats.MaxWait(jetStreamPlaceWait))
	if err != nil {
		t.Fatal(err)
	}
	const name = "UPDATE_LOSS"
	info, err := js.AddStream(&nats.StreamConfig{Name: name, Subjects: []string{"update.loss.>"}, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the row's stream: %v", err)
	}
	const description = "the update whose answer the drop lost"
	describe := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		update := current.Config
		update.Description = description
		return update, true
	}
	reads := &readsWhileDown{JetStreamContext: js, conn: conn}
	waits := clocktest.New(time.Now())
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	ctx = withReadLimit(withWaitClock(ctx, waits))

	held := hold.Hold(jsAPI("STREAM.UPDATE", name))
	answered := make(chan error, 1)
	go func() {
		_, err := updateStream(ctx, client.logger, reads, info, describe, func(again *nats.StreamInfo) bool { return again.Config.Description == description })
		answered <- err
	}()
	testwait.Receive(t, "the hold to withhold the update's answer", held.Withheld())
	reconnectCap := waits.Now().Add(RequestTimeout)
	hold.Cut()
	testwait.Until(t, "nats.go to read the connection down through the cut", func() (bool, bool) {
		connected := conn.IsConnected()
		return connected, !connected
	})
	testwait.UntilBeforeAnswer(t, "the step's wait for the reconnect to arm its cap on the step's clock", "the update step", answered, func() ([]time.Time, bool) {
		armed := waits.Armed()
		return armed, slices.ContainsFunc(armed, reconnectCap.Equal)
	})
	hold.Restore()

	if err := testwait.Receive(t, "the step's answer once the connection was back", answered); err != nil {
		t.Fatalf("the update whose answer the drop lost answered %v, want nil: the update landed, and a read after the reconnect finds it", err)
	}
	if down := reads.down.Load(); down != 0 {
		t.Fatalf("%d reads of the stream were made while the connection was down, want none: the step reads the update back only once the connection is back", down)
	}
	stored, err := js.StreamInfo(name)
	if err != nil {
		t.Fatalf("read the row's stream: %v", err)
	}
	if stored.Config.Description != description {
		t.Fatalf("the stream's description is %q, want %q: the update the step read back did not land", stored.Config.Description, description)
	}
}
