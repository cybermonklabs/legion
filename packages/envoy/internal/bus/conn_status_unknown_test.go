package bus

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A stored publish by a caller that holds no lock, made while a write holds nats.go's connection
// lock past ConnLockWait on a connection that stays connected, is stored: its wait for the
// connection (connForRequest) is ensureConnWithContext's, which reads the connection's status
// within the publish's own context, so it waits for nats.go's own answer, which reads the
// connection connected once the write lets the lock go. The write is the fixture's
// (HoldWriteLockUnfrozen), as a write that a loaded box keeps under the lock. The row lets the lock
// go only once a read within ConnLockWait, begun after the publish's own read, has ended
// (ConnectionUp), so a publish whose read had that bound would have answered by then; that later
// read's answer comes from the status record, as a request under a lock reads it.
//
// The control is connForRequest bounding the wait of a caller that holds no lock by ConnLockWait:
// the publish answers ErrReconnecting while the write holds the lock, and stores nothing.
func TestASlowReadWithNoLockHeldWaitsForTheRealAnswerAndThePublishIsStored(t *testing.T) {
	t.Parallel()
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1), WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(hold.Restore)
	conn := client.Connection()
	release := hold.HoldWriteLockUnfrozen(t, conn)
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	subject := contracts.AgentSubject(contracts.NoProject, "ses_slow_read_no_lock")
	type answer struct {
		ack StoredAck
		err error
	}
	publisher := make(chan uint64, 1)
	answered := make(chan answer, 1)
	go func() {
		publisher <- goroutinetest.ID()
		ack, err := client.PublishStoredAck(ctx, subject, contracts.Envelope{Topic: subject, Source: "test", DedupeKey: "slow-read-no-lock"}, "slow-read-no-lock")
		answered <- answer{ack, err}
	}()
	id := testwait.Receive(t, "the publish's goroutine to start", publisher)
	testwait.Until(t, "the publish to read its connection's status in its wait for the connection, or to answer", func() (string, bool) {
		if len(answered) > 0 {
			return "answered", true
		}
		trace, live := goroutinetest.Trace(id)
		return trace, live && strings.Contains(trace, "(*Client).ensureConnWithContext(") && strings.Contains(trace, ".readWithin[")
	})
	if !ConnectionUp(conn) {
		t.Fatal("a read within ConnLockWait made while the write held the lock read the connection down, though it stays connected: the row proves nothing")
	}
	select {
	case got := <-answered:
		t.Fatalf("the publish with no lock answered %v (ack %+v) while the write held nats.go's lock past ConnLockWait, want it waiting for nats.go's own answer", got.err, got.ack)
	default:
	}
	release()
	got := testwait.Receive(t, "the publish's answer once the write let the lock go", answered)
	if got.err != nil || got.ack.Sequence == 0 {
		t.Fatalf("the publish with no lock made while the write held the lock answered %v (ack %+v), want the stream's acknowledgement of its stored copy", got.err, got.ack)
	}
}
