package main

import (
	"context"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A session stand-in that its own test closes while it is answering a frame reports nothing: the
// test is over, and the reply has no session left to reach. A frame the listener delivers just as a
// subtest ends meets the cleanup that closes the stand-in's connection, as the kept control send of
// TestADispatchMessageForARoleReachesTheSessionThatTakesTheRole/(9) reaches its holder after the
// subtest's last check; the reply's publish or flush then fails with nats.ErrConnectionClosed, and
// a stand-in that reported that failed a subtest whose checks had all passed. Here the frame's
// answer is held until the stand-in's connection has closed, so the reply always meets it closed.
func TestAStandInClosedWhileItAnswersAFrameReportsNothing(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	const sessionID = "ses_standin_closed_while_answering"
	answering, release := make(chan struct{}), make(chan struct{})
	var standIn *sessionStandIn
	passed := t.Run("the stand-in's own test", func(t *testing.T) {
		// Registered before the stand-in's own cleanup, so it runs after it: once the stand-in's
		// connection is closed, it lets the held answer reply and waits for the frame it answered.
		// A stand-in that never started has no frame to wait for.
		t.Cleanup(func() {
			close(release)
			if standIn == nil {
				return
			}
			testwait.Receive(t, "the stand-in to finish answering the frame", standIn.frames)
		})
		standIn = startSessionStandIn(t, url, sessionID, func(relayedFrame) []string {
			close(answering)
			<-release
			return []string{bus.RelayReplyReceived, bus.RelayReplyDone}
		})
		sender := testnats.Connect(t, url)
		defer sender.Close()
		frame := natsgo.NewMsg(bus.DeliverSubject(sessionID))
		frame.Reply = sender.NewRespInbox()
		frame.Header.Set(relayHeaderStreamSeq, "1")
		frame.Data = []byte("{}")
		if err := sender.PublishMsg(frame); err != nil {
			t.Fatalf("send the stand-in a frame: %v", err)
		}
		testwait.Receive(t, "the stand-in to start answering the frame", answering)
	})
	if !passed {
		t.Fatal("a stand-in its own test closed while it answered a frame failed that test")
	}
}

// A reply flush cancelled after the stand-in is marked closed must not fail its test.
// The proxy holds server replies after the subscription flush completes. Once the reply flush
// calls Done, the test marks shutdown and cancels its context. The connection stays open until
// the reply returns, so cancellation is the only ready outcome.
func TestAStandInClosedWhileAReplysFlushWaitsReportsNothing(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	passed := t.Run("the stand-in's own test", func(t *testing.T) {
		standIn := startSessionStandInOn(t, testnats.Connect(t, proxy.URL()), "ses_standin_flush_cancelled", nil)
		proxy.FreezeServerReplies()
		ctx, cancel := context.WithCancel(standIn.flushes)
		flushes := &askedContext{Context: ctx, asked: make(chan struct{})}
		standIn.flushes = flushes
		replied := make(chan struct{})
		// Cancel and join even if a receive ends the subtest with Fatalf.
		defer func() {
			cancel()
			<-replied
		}()
		go func() {
			defer close(replied)
			standIn.reply(relayedFrame{msg: &natsgo.Msg{Reply: "_INBOX.ses_standin_flush_cancelled"}}, bus.RelayReplyDone)
		}()
		testwait.Receive(t, "the reply's flush to wait on the server's answer", flushes.asked)
		standIn.closed.Store(true)
		cancel()
		testwait.Receive(t, "the reply to return", replied)
		standIn.close()
	})
	if !passed {
		t.Fatal("a stand-in closed while a reply's flush waited failed its test when the flush ended on its cancelled context")
	}
}

// askedContext closes asked on its first Done call. FlushWithContext calls Done after sending
// its PING and before entering its wait select.
type askedContext struct {
	context.Context
	asked chan struct{}
	once  sync.Once
}

func (c *askedContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.asked) })
	return c.Context.Done()
}

// A stand-in accepts only connection closure and context cancellation after explicit shutdown.
// Every live error, and deadline or unrelated errors after shutdown, still fail the test.
func TestAStandInCountsOnlyItsOwnCloseAsTheEndOfAnAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		closed bool
		err    error
		want   bool
	}{
		{"closed: its connection closed", true, natsgo.ErrConnectionClosed, true},
		{"closed: its flushes cancelled", true, context.Canceled, true},
		{"closed: its flushes' deadline passed", true, context.DeadlineExceeded, false},
		{"closed: the server did not answer", true, natsgo.ErrTimeout, false},
		{"live: its connection closed", false, natsgo.ErrConnectionClosed, false},
		{"live: its flushes cancelled", false, context.Canceled, false},
	} {
		standIn := &sessionStandIn{}
		standIn.closed.Store(row.closed)
		if got := standIn.closedUnder(row.err); got != row.want {
			t.Errorf("%s: closedUnder(%v) = %t, want %t", row.name, row.err, got, row.want)
		}
	}
}
