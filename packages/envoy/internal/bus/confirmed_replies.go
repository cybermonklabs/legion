package bus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
)

type confirmedReplyRefusal struct {
	err     error
	revoked bool
}

type confirmedReplies struct {
	conn         *nats.Conn
	life         <-chan struct{}
	prefix       string
	subject      string
	incoming     chan *nats.Msg
	subscription *nats.Subscription
	err          error
	ready        chan struct{}
	done         chan struct{}
	settles      chan chan struct{}
	retired      chan struct{}
	refusal      atomic.Pointer[confirmedReplyRefusal]

	mu      sync.Mutex
	waiters map[string]chan *nats.Msg
	ended   bool
}

func (c *Client) confirmedRepliesOn(watch connWatch) (*confirmedReplies, string, chan *nats.Msg, error) {
	c.confirmedRepliesMu.Lock()
	defer c.confirmedRepliesMu.Unlock()
	replies := c.confirmedReplies.Load()
	if replies != nil && (replies.conn != watch.conn || replies.life != watch.life) {
		return nil, "", nil, ErrConnectionEnded
	}
	if replies == nil || replies.refusal.Load() != nil {
		if !lifeCurrent(watch.life) {
			return nil, "", nil, ErrConnectionEnded
		}
		if replies != nil {
			close(replies.retired)
		}
		prefix := watch.conn.NewInbox() + "."
		replies = &confirmedReplies{
			conn: watch.conn, life: watch.life, prefix: prefix, subject: prefix + "*",
			incoming: make(chan *nats.Msg, watch.conn.Opts.SubChanLen),
			ready:    make(chan struct{}), done: make(chan struct{}), settles: make(chan chan struct{}),
			retired: make(chan struct{}), waiters: make(map[string]chan *nats.Msg),
		}
		c.confirmedReplies.Store(replies)
		go replies.run()
	}
	inbox, waiter, err := replies.register()
	return replies, inbox, waiter, err
}

func (r *confirmedReplies) run() {
	defer close(r.done)
	defer r.end()
	r.subscription, r.err = r.conn.ChanSubscribe(r.subject, r.incoming)
	close(r.ready)
	if r.err != nil {
		return
	}
	closed := make(chan struct{})
	closeOnce := sync.OnceFunc(func() { close(closed) })
	r.subscription.SetClosedHandler(func(string) { closeOnce() })
	defer endReplies(r.subscription, false)
	for {
		select {
		case msg := <-r.incoming:
			r.dispatch(msg)
		case settled := <-r.settles:
			r.drain()
			close(settled)
		case <-closed:
			return
		case <-r.retired:
			return
		case <-r.life:
			return
		}
	}
}

func (r *confirmedReplies) end() {
	r.drain()
	r.mu.Lock()
	r.ended = true
	clear(r.waiters)
	r.mu.Unlock()
}

func (r *confirmedReplies) dispatch(msg *nats.Msg) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if waiter := r.waiters[msg.Subject]; waiter != nil {
		delete(r.waiters, msg.Subject)
		waiter <- msg
	}
}

func (r *confirmedReplies) drain() {
	for queued := len(r.incoming); queued > 0; queued-- {
		r.dispatch(<-r.incoming)
	}
}

func (r *confirmedReplies) register() (string, chan *nats.Msg, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended || !lifeCurrent(r.life) {
		return "", nil, ErrConnectionEnded
	}
	inbox := r.prefix + nuid.Next()
	waiter := make(chan *nats.Msg, 1)
	r.waiters[inbox] = waiter
	return inbox, waiter, nil
}

func (r *confirmedReplies) forget(inbox string) {
	r.mu.Lock()
	delete(r.waiters, inbox)
	r.mu.Unlock()
}

func (r *confirmedReplies) readyReply(waiter <-chan *nats.Msg) *nats.Msg {
	// ChanSubscribe does not close incoming when the connection closes, so messages delivered
	// before the drop remain readable until the dispatcher settles them.
	settled := make(chan struct{})
	select {
	case r.settles <- settled:
		<-settled
	case <-r.done:
	}
	select {
	case msg := <-waiter:
		if len(msg.Data) != 0 || msg.Header.Get("Status") != "503" {
			return msg
		}
	default:
	}
	return nil
}

func (r *confirmedReplies) initialRefusal() error {
	if refused := r.refusal.Load(); refused != nil && !refused.revoked {
		return fmt.Errorf("bus: %w: NATS refused the reply subscription %q: %w", ErrPublishUnconfirmed, r.subject, refused.err)
	}
	return nil
}

func (c *Client) requestConfirmedSharedOn(ctx context.Context, watch connWatch, msg *nats.Msg) (*nats.Msg, error) {
	requestCtx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	draining, read := readHeldWithin(requestCtx, c.lockHeld(ctx), watch.conn, watch.conn.IsDraining)
	if read && draining {
		return nil, c.refusedAtSend(msg.Subject, nats.ErrConnectionDraining)
	}
	replies, inbox, waiter, err := c.confirmedRepliesOn(watch)
	if err != nil {
		return nil, c.refusedAtSend(msg.Subject, err)
	}
	defer replies.forget(inbox)
	select {
	case <-ctx.Done():
	case <-watch.life:
		return nil, c.unsentAtLoss(ctx, watch.conn, msg.Subject)
	case <-replies.ready:
		if replies.err != nil {
			return nil, c.refusedAtSend(msg.Subject, replies.err)
		}
	}
	err = c.publishConfirmedOn(ctx, requestCtx, watch, &nats.Msg{Subject: msg.Subject, Reply: inbox, Header: msg.Header, Data: msg.Data})
	if err != nil && !errors.Is(err, ErrPublishUnconfirmed) {
		if ctx.Err() == nil && errors.Is(err, ErrConnectionEnded) && !errors.Is(err, ErrWindowEndedBeforePublish) {
			if reply := replies.readyReply(waiter); reply != nil {
				return reply, nil
			}
		}
		return nil, err
	}
	if begins := c.replyWaitBegins.Load(); begins != nil {
		(*begins)()
	}
	reply, waitErr := nextConfirmedReply(requestCtx, waiter)
	if waitErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, cmp.Or(err, replies.initialRefusal(), ctxErr)
		}
		lost, named := watch.lossOf(ctx, requestCtx, waitErr)
		if !named {
			return nil, waitErr
		}
		if reply = replies.readyReply(waiter); reply == nil {
			return nil, fmt.Errorf("bus: request to %q: %w", msg.Subject, lost)
		}
	}
	return reply, nil
}

func nextConfirmedReply(ctx context.Context, waiter <-chan *nats.Msg) (*nats.Msg, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case reply := <-waiter:
		if len(reply.Data) == 0 && reply.Header.Get("Status") == "503" {
			return nil, nats.ErrNoResponders
		}
		return reply, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
