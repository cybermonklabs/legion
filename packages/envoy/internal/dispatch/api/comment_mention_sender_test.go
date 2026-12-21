package api

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// mentionSendStandIn is a mention sender's send and release for a row with no database: send
// records each send that reaches it and holds the first until the row lets it go (letGo); release
// records every claim the sender gives back.
type mentionSendStandIn struct {
	started, finish chan struct{}
	letGo           func()

	mu       sync.Mutex
	sent     []string
	released []mentionClaim
}

// newMentionSenderOnStandIn is a mention sender on the test's context, whose send and release are
// a stand-in's. The test's cleanup lets the held send go and waits for the sender, a second wait
// when the row waited already, which joins the first.
func newMentionSenderOnStandIn(t *testing.T) (*mentionSender, *mentionSendStandIn) {
	t.Helper()
	stand := &mentionSendStandIn{started: make(chan struct{}), finish: make(chan struct{})}
	stand.letGo = sync.OnceFunc(func() { close(stand.finish) })
	sender := newMentionSender(t.Context(), nil, time.Hour, stand.send,
		func(context.Context, []mentionClaim) ([]mentionClaim, error) { return nil, nil },
		rereadNone, stand.release)
	testcleanup.Add(t, func() {
		stand.letGo()
		sender.wait()
	})
	return sender, stand
}

func (s *mentionSendStandIn) send(_ context.Context, item mentionSend) (mentionSend, bool) {
	s.mu.Lock()
	s.sent = append(s.sent, item.comment.ID)
	first := len(s.sent) == 1
	s.mu.Unlock()
	if first {
		close(s.started)
		<-s.finish
	}
	return mentionSend{}, false
}

func (s *mentionSendStandIn) release(_ context.Context, claims []mentionClaim) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.released = append(s.released, claims...)
	return nil
}

// seen is the comments of the sends that reached the stand-in, in order.
func (s *mentionSendStandIn) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent)
}

// givenBack is the attempts of the claims the sender gave back, in order.
func (s *mentionSendStandIn) givenBack() []mentionKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]mentionKey, 0, len(s.released))
	for _, claim := range s.released {
		keys = append(keys, claim.key)
	}
	return keys
}

// standInSend is a send of comment to one session, on the lane every such send shares.
func standInSend(comment string) mentionSend {
	return mentionSend{
		comment: model.Comment{ID: comment}, mention: ResolvedMention{Target: "session:s1"},
		attempt: 1, claimed: time.Now(),
	}
}

// A send queued behind one in flight before the sender's wait began never starts: the wait stops
// the sender, holds while the send in flight runs, and returns once it ends, though the queued
// send never ran; the lane's worker leaves it in the queue (next), and the wait gives its claim
// back, so the attempt is pending and unclaimed for the delivery sweep. The sender's lifetime does
// not end, so the stop is the wait's alone.
func TestASendQueuedBeforeTheStopIsGivenBackAndTheStopReturns(t *testing.T) {
	t.Parallel()
	sender, stand := newMentionSenderOnStandIn(t)
	held, queued := standInSend("held"), standInSend("queued")
	sender.enqueue(context.Background(), held)
	testwait.Receive(t, "the held send to reach the stand-in", stand.started)
	sender.enqueue(context.Background(), queued)

	waited := waitBlockedIn(t, "the sender's wait", sender.wait, "api.(*mentionSender).wait", "the held send was still running")
	stand.letGo()
	testwait.Receive(t, "the sender's wait to return once the held send ended", waited)
	if sent := stand.seen(); !slices.Equal(sent, []string{"held"}) {
		t.Fatalf("the stand-in saw the sends of %v; want the held one alone, the queued one left once the sender stopped", sent)
	}
	if given := stand.givenBack(); !slices.Equal(given, []mentionKey{queued.key()}) {
		t.Fatalf("the sender gave back the claims of %v; want the queued send's alone (%v)", given, queued.key())
	}
}

// A send queued once the sender's wait has begun is refused: its claim is given back as it is
// refused, the sender holds nothing for it, and the stand-in never sees it, though the wait still
// holds for the send in flight. The sender's lifetime does not end, so the refusal is the wait's
// stop alone.
func TestAMentionSendQueuedAfterTheSendersWaitBeganIsRefusedAndItsClaimGivenBack(t *testing.T) {
	t.Parallel()
	sender, stand := newMentionSenderOnStandIn(t)
	sender.enqueue(context.Background(), standInSend("held"))
	testwait.Receive(t, "the held send to reach the stand-in", stand.started)
	waited := waitBlockedIn(t, "the sender's wait", sender.wait, "api.(*mentionSender).wait", "the held send was still running")

	late := standInSend("late")
	sender.enqueue(context.Background(), late)
	if given := stand.givenBack(); !slices.Equal(given, []mentionKey{late.key()}) {
		t.Fatalf("once the late send was queued the sender had given back the claims of %v; want the late send's (%v), refused", given, late.key())
	}
	sender.mu.Lock()
	_, holds := sender.held[late.key()]
	sender.mu.Unlock()
	if holds {
		t.Fatal("the sender holds the late send it refused; want nothing held for it")
	}

	stand.letGo()
	testwait.Receive(t, "the sender's wait to return once the held send ended", waited)
	if sent := stand.seen(); !slices.Equal(sent, []string{"held"}) {
		t.Fatalf("the stand-in saw the sends of %v; want the held one alone, never the late one", sent)
	}
	if given := stand.givenBack(); !slices.Equal(given, []mentionKey{late.key()}) {
		t.Fatalf("the sender gave back the claims of %v; want the late send's alone (%v)", given, late.key())
	}
}
