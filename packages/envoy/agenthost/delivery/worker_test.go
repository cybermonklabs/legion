package delivery

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/agenthost/abi"
)

type gatedSink struct {
	fakeSink
	gate      chan struct{}
	open      sync.Once
	asked     []string
	refusals  int
	withdrawn []withdrawal
}

type withdrawal struct{ id, why string }

func newGatedSink() *gatedSink {
	return &gatedSink{fakeSink: fakeSink{answer: abi.Applied}, gate: make(chan struct{})}
}

func (s *gatedSink) release() { s.open.Do(func() { close(s.gate) }) }

func (s *gatedSink) Deliver(ctx context.Context, m abi.Message, settled func(abi.Evidence)) error {
	s.mu.Lock()
	s.asked = append(s.asked, m.ID)
	s.mu.Unlock()
	<-s.gate
	s.mu.Lock()
	refused := s.refusals > 0
	if refused {
		s.refusals--
	}
	s.mu.Unlock()
	if refused {
		return errors.New("the host refused it for the test")
	}
	return s.fakeSink.Deliver(ctx, m, settled)
}

func (s *gatedSink) Withdraw(id, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.withdrawn = append(s.withdrawn, withdrawal{id, why})
}

func (s *gatedSink) ids() []string {
	var out []string
	for _, m := range s.messages() {
		out = append(out, m.ID)
	}
	return out
}

func receiveAll(engine *Engine, frames ...abi.Frame) <-chan struct{} {
	received := make(chan struct{})
	go func() {
		defer close(received)
		for _, f := range frames {
			engine.Receive(f)
		}
	}()
	return received
}

func TestASlowHostDoesNotHoldTheReceivedRepliesOfLaterFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inbound, sink := newInbound(), newGatedSink()
		defer sink.release()
		engine, err := New(Config{Session: session, Inbound: inbound, Sink: sink, Store: &memStore{}})
		if err != nil {
			t.Fatal(err)
		}
		engine.load(t.Context())
		received := receiveAll(engine,
			frameOf("stream-1", 1, "r1", agentMail("event-1")),
			frameOf("stream-1", 2, "r2", agentMail("event-2")),
			frameOf("stream-1", 3, "r3", agentMail("event-3")),
		)
		synctest.Wait()
		select {
		case <-received:
		default:
			t.Fatal("the frames wait for the host: Receive runs the host's Deliver")
		}
		for _, reply := range []string{"r1", "r2", "r3"} {
			if got := inbound.words(reply); !equal(got, []string{ReplyReceived}) {
				t.Fatalf("%s while the host is slow = %v", reply, got)
			}
		}
		sink.release()
		synctest.Wait()
		if got := sink.ids(); !equal(got, []string{"event-1", "event-2", "event-3"}) {
			t.Fatalf("the host was shown %v; want the order of the frames", got)
		}
		for _, reply := range []string{"r1", "r2", "r3"} {
			if got := inbound.words(reply); !equal(got, []string{ReplyReceived, ReplyDone}) {
				t.Fatalf("%s after the host showed it = %v", reply, got)
			}
		}
	})
}

func TestARefusedLeadNaksAndItsNextCopyTakesItsPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inbound, sink := newInbound(), newGatedSink()
		defer sink.release()
		sink.refusals = 1
		engine, err := New(Config{Session: session, Inbound: inbound, Sink: sink, Store: &memStore{}})
		if err != nil {
			t.Fatal(err)
		}
		engine.load(t.Context())
		copied := agentMail("event-1")
		copied.Topic = "notifications.role.reviewer"
		received := receiveAll(engine,
			frameOf("stream-1", 7, "lead", agentMail("event-1")),
			frameOf("stream-1", 8, "copy", copied),
			frameOf("stream-1", 9, "later", agentMail("event-2")),
		)
		synctest.Wait()
		select {
		case <-received:
		default:
			t.Fatal("the frames wait for the host: Receive runs the host's Deliver")
		}
		sink.release()
		synctest.Wait()
		if got := inbound.words("lead"); !equal(got, []string{ReplyReceived, ReplyNak}) {
			t.Fatalf("the refused lead = %v", got)
		}
		if got := sink.ids(); !equal(got, []string{"event-1", "event-2"}) {
			t.Fatalf("the host was shown %v; want the copy in the lead's place, then the later message", got)
		}
		for _, reply := range []string{"copy", "later"} {
			if got := inbound.words(reply); !equal(got, []string{ReplyReceived, ReplyDone}) {
				t.Fatalf("%s = %v", reply, got)
			}
		}
	})
}
