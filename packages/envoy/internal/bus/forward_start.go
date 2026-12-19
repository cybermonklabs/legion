package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
)

type forwardStartPhase uint8

const (
	forwardPending forwardStartPhase = iota
	forwardEntered
	forwardReturned
	forwardCompleted
)

// forwardStartup has one owner for the result and inbox. forwardMu protects its phase,
// abandonment and result, together with the client's abandoned, still-entered publishes.
// The worker alone uses replies until completion transfers it to PendingForward.
// No NATS call or round trip holds forwardMu.
type forwardStartup struct {
	client    *Client
	ctx       context.Context
	msg       *nats.Msg
	phase     forwardStartPhase
	abandoned bool
	done      chan struct{}
	result    *PendingForward
	err       error
	watch     connWatch
	replies   *nats.Subscription
}

func (c *Client) forwardStepForTest(stage string, msg *nats.Msg, replies *nats.Subscription) {
	if c.forwardStep != nil {
		c.forwardStep(stage, msg, replies)
	}
}

// awaitForwardAdmission holds back only starts that follow an abandoned PublishMsg
// which has not returned. A waiter creates no startup worker or native operation.
// A window that has ended, or ends while it waits, is answered as one that ended before the
// publish (windowElapsedBeforePublish), as publishConfirmed answers it: nothing was sent, and the
// listener marks the message it holds for that (cmd/listener's roleForwarder.hold).
func (c *Client) awaitForwardAdmission(ctx context.Context, msg *nats.Msg) error {
	for {
		c.forwardMu.Lock()
		if c.forwardOrphans == 0 {
			c.forwardMu.Unlock()
			if err := ctx.Err(); err != nil {
				return windowElapsedBeforePublish(msg.Subject, err)
			}
			return nil
		}
		changed := c.forwardOrphanDone
		c.forwardMu.Unlock()
		c.forwardStepForTest("admission-wait", msg, nil)
		select {
		case <-ctx.Done():
			return windowElapsedBeforePublish(msg.Subject, ctx.Err())
		case <-c.stopCh:
			return notSent(errStopped)
		case <-changed:
		}
	}
}

func (c *Client) startForward(ctx context.Context, msg *nats.Msg) (*PendingForward, error) {
	s := &forwardStartup{client: c, ctx: ctx, msg: msg, done: make(chan struct{})}
	c.forwardStepForTest("worker", msg, nil)
	go func() { s.run(s.subscribe()) }()
	c.forwardStepForTest("await", msg, nil)
	select {
	case <-s.done:
	case <-ctx.Done():
	}
	return s.takeResult()
}

// subscribe takes the connection's watch before subscribing: a loss between those operations
// must also end the life PendingForward.Wait watches. The watch's reads and the subscribe can
// wait for the connection lock, so all of them belong to the startup worker.
func (s *forwardStartup) subscribe() error {
	s.watch = s.client.watchConnection()
	s.msg.Reply = s.watch.conn.NewInbox()
	s.client.forwardStepForTest("subscribe", s.msg, nil)
	var err error
	s.replies, err = s.watch.conn.SubscribeSync(s.msg.Reply)
	if err != nil {
		return s.client.refusedAtSend(s.msg.Subject, err)
	}
	s.client.forwardStepForTest("subscribed", s.msg, s.replies)
	return nil
}

func (s *forwardStartup) run(subscribeErr error) {
	defer s.client.forwardStepForTest("done", s.msg, nil)
	defer func() {
		if s.replies != nil {
			endReplies(s.replies, false)
		}
	}()
	if subscribeErr != nil {
		s.complete(notSent(subscribeErr))
		return
	}
	requestCtx, stopWatching := s.watch.bound(s.ctx)
	err := s.client.publishForwardConfirmedOn(s.ctx, requestCtx, s.watch, s.msg, s.publish)
	stopWatching()
	s.complete(err)
}

func (s *forwardStartup) publish(msg *nats.Msg) error {
	s.client.forwardStepForTest("claim", msg, s.replies)
	if !s.claim() {
		return s.ctx.Err()
	}
	s.client.forwardStepForTest("publish", msg, s.replies)
	err := s.watch.conn.PublishMsg(msg)
	s.publishReturned()
	return err
}

// claim is the last operation before entering PublishMsg. It shares the abandonment
// lock, so an answer of ErrNotSent cannot be followed by a delayed publish.
func (s *forwardStartup) claim() bool {
	s.client.forwardMu.Lock()
	defer s.client.forwardMu.Unlock()
	if s.abandoned {
		return false
	}
	s.phase = forwardEntered
	return true
}

func (s *forwardStartup) publishReturned() {
	c := s.client
	c.forwardMu.Lock()
	defer c.forwardMu.Unlock()
	s.phase = forwardReturned
	if s.abandoned {
		c.forwardOrphans--
		if c.forwardOrphans == 0 {
			close(c.forwardOrphanDone)
		}
	}
}

func (s *forwardStartup) complete(err error) {
	pending := err == nil || errors.Is(err, ErrPublishUnconfirmed) || ackInInbox(s.replies, err)
	s.client.forwardMu.Lock()
	if s.abandoned {
		s.client.forwardMu.Unlock()
		return
	}
	replies := s.replies
	if pending {
		s.result = &PendingForward{replies: replies, watch: s.watch, window: s.ctx, caller: s.ctx, unconfirmed: err}
		s.replies = nil
	} else {
		s.err = err
	}
	s.phase = forwardCompleted
	close(s.done)
	s.client.forwardMu.Unlock()
	s.client.forwardStepForTest("completed", s.msg, replies)
}

// ackInInbox reports whether err is the loss of the forward's connection in its flush with a reply
// already in replies: Wait answers that acknowledgement over the loss, as requestConfirmedOn
// answers a reply already queued.
func ackInInbox(replies *nats.Subscription, err error) bool {
	if replies == nil || !errors.Is(err, ErrRequestLostWithConnection) {
		return false
	}
	queued, _, pendingErr := replies.Pending()
	return pendingErr == nil && queued > 0
}

func (s *forwardStartup) takeResult() (*PendingForward, error) {
	c := s.client
	c.forwardMu.Lock()
	defer c.forwardMu.Unlock()
	// Completion wins even if cancellation made the select choose ctx.Done.
	if s.phase == forwardCompleted {
		return s.result, s.err
	}
	s.abandoned = true
	err := s.ctx.Err()
	if s.phase == forwardPending {
		return nil, windowElapsedBeforePublish(s.msg.Subject, err)
	}
	if s.phase == forwardEntered {
		if c.forwardOrphans == 0 {
			c.forwardOrphanDone = make(chan struct{})
		}
		c.forwardOrphans++
	}
	// Preserve the flush timeout classification as well as the context's deadline.
	if s.phase == forwardReturned && errors.Is(err, context.DeadlineExceeded) {
		err = errors.Join(err, nats.ErrTimeout)
	}
	return nil, fmt.Errorf("bus: stored forward to %q: %w", s.msg.Subject, err)
}
