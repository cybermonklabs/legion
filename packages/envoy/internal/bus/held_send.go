// How a confirmed request whose caller holds a lock across it waits for its send.

package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync/atomic"

	"github.com/nats-io/nats.go"
)

// The states of a held send's gate (heldSend.gate): open until the publish passes it or the caller
// shuts it, whichever comes first.
const (
	gateOpen int32 = iota
	gatePublishing
	gateShut
)

// The owners of a held send's reply inbox (heldSend.owner): none while the caller waits, then the
// caller once the sender has handed it its answer or once it stopped waiting with the publish
// begun, and the sender once the caller stopped waiting before the publish.
const (
	inboxUnclaimed int32 = iota
	inboxCaller
	inboxSender
)

// errSendShut is the answer of a held send's publish whose caller had shut the gate first: nothing
// was published, and the caller answers the request itself (heldSend.leave).
var errSendShut = errors.New("bus: the request's caller stopped waiting before its publish")

// heldSend is the send of a confirmed request whose caller holds a lock across it (Client.lockHeld):
// the subscribe of its reply inbox, the reads of the connection's state before its publish, the
// publish and its flush (publishConfirmedOn), made on a goroutine of their own. Each takes nats.go's
// connection lock, which a reconnect's dial and handshake hold up to the attempt's connect timeout,
// and which a write to a socket that does not drain holds with no report of a loss to end it. The
// caller waits for them (wait):
//   - before the publish, within ConnLockWait from the send's start. A wait that ends there shuts
//     the gate the publish passes, so nothing is or will be published, and the request answers the
//     loss, unsent;
//   - once the publish has passed the gate, with no bound of its own: the connection's loss and ctx
//     end the wait for the publish, its flush and the server's answer to the flush, as they end the
//     request's wait for its reply. nats.go takes the publish right after a read found the
//     connection connected, so a reconnect's handshake can hold it only after a drop, which the
//     watch reads. A bound that runs out as the publish passes the gate ends nothing: the publish
//     may have gone out, so nothing answers it unsent.
//
// The connection's loss (requestCtx) and ctx end the wait before the publish too. ctx's end answers as
// ctx's end answers a request (heldSendEnded). A send that answered before the caller stopped
// waiting keeps its answer.
//
// The reply inbox has one owner, who ends it once: the caller from the moment the sender hands it
// the send's answer, and from the moment the publish passes the gate, since a reply can be queued
// in it from then on; the sender, off any caller, for a send its caller left before the publish,
// which published nothing and can draw no reply.
//
// A panic of the subscribe, the reads or the publish is the send's answer: an error that names it
// with its stack (heldSendPanic), with the send not known, since the publish may have gone out.
// A request with no lock held makes its send on its caller's goroutine, where a panic meets
// whatever recovers that caller (an HTTP server's handler, a lane's loop); a goroutine of the bus's
// own has no such caller, so a panic left to run there would end the whole process. A panic no
// caller reads, the caller having stopped waiting, is logged at ERROR with its stack to the
// client's logger (Client.log), so it is never silent.
type heldSend struct {
	gate  atomic.Int32
	owner atomic.Int32
	// inbox is the reply inbox once subscribed: the caller of a send it left once the publish had
	// begun is handed it there (leave), and owns it from then on.
	inbox atomic.Pointer[nats.Subscription]
	// publishing is closed as the publish passes the gate.
	publishing chan struct{}
	result     chan heldResult
}

// heldResult is a held send's answer: the inbox it subscribed, nil when the subscribe failed, and the
// send's error.
type heldResult struct {
	inbox *nats.Subscription
	err   error
}

// startHeldSend starts the held send of a request on conn: subscribe subscribes its reply inbox, and
// send makes the rest of the send, publishing with the func it is handed, which passes the gate
// before it calls conn.PublishMsg and publishes nothing once the caller has shut the gate. A panic
// of either is the send's error (heldSendPanic); a caller that has stopped waiting reads no answer
// of the send, so the sender logs that panic itself.
func (c *Client) startHeldSend(conn *nats.Conn, subscribe func() (*nats.Subscription, error), send func(publish func(*nats.Msg) error) error) *heldSend {
	s := &heldSend{publishing: make(chan struct{}), result: make(chan heldResult, 1)}
	publish := func(msg *nats.Msg) error {
		if !s.gate.CompareAndSwap(gateOpen, gatePublishing) {
			return errSendShut
		}
		close(s.publishing)
		if c != nil {
			if opens := c.publishGateOpens.Load(); opens != nil {
				(*opens)()
			}
		}
		return conn.PublishMsg(msg)
	}
	go func() {
		var inbox *nats.Subscription
		err := recoveredSend(func() (err error) {
			if inbox, err = subscribe(); err == nil {
				s.inbox.Store(inbox)
				err = send(publish)
			}
			return err
		})
		if s.owner.CompareAndSwap(inboxUnclaimed, inboxCaller) {
			s.result <- heldResult{inbox: inbox, err: err}
			return
		}
		// The caller stopped waiting, so no caller reads err: a panic is logged here, before the
		// inbox's end, since an unsubscribe waits for nats.go's connection lock, which a write that
		// does not drain can hold with no report, and the line must not wait for it. The caller
		// owns the inbox from the moment the publish passed the gate (leave), since a reply can be
		// queued there; before that the sender ends it.
		var panicked heldSendPanic
		if errors.As(err, &panicked) {
			c.log().Error("envoy nats a held send panicked after its caller stopped waiting",
				slog.String("panic", fmt.Sprint(panicked.value)),
				slog.String("stack", string(panicked.stack)))
		}
		if inbox != nil && s.owner.Load() == inboxSender {
			_ = inbox.Unsubscribe()
		}
	}()
	return s
}

// recoveredSend runs send, the subscribe and send of a held send (startHeldSend), and answers a panic
// of it as a heldSendPanic rather than letting it end the process.
func recoveredSend(send func() error) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = heldSendPanic{value: value, stack: debug.Stack()}
		}
	}()
	return send()
}

// heldSendPanic is the answer of a held send whose subscribe or send panicked: the value it panicked
// with, which it wraps when that is an error, and the stack of the goroutine that panicked, which is
// the one place the panic's origin is still known once the caller reads the answer, or once the
// sender logs it for a caller that stopped waiting.
type heldSendPanic struct {
	value any
	stack []byte
}

func (p heldSendPanic) Error() string {
	return fmt.Sprintf("bus: the request's send panicked: %v\n%s", p.value, p.stack)
}

func (p heldSendPanic) Unwrap() error {
	err, _ := p.value.(error)
	return err
}

// wait waits for s's answer within requestCtx, the context the request's watch ends at its
// connection's loss (connWatch.bound), which ctx's end ends too, and within ConnLockWait while the
// gate is open (heldSend, lockWaitContext). answered is false when the caller stopped waiting
// first: unsent then says nothing was or will be published, and the sender ends its inbox, and
// result.inbox is the inbox of a send the publish had begun, which the caller owns and ends
// (leave).
func (s *heldSend) wait(requestCtx context.Context) (result heldResult, answered, unsent bool) {
	budget, stop := lockWaitContext(context.WithoutCancel(requestCtx))
	defer stop()
	spent, publishing := budget.Done(), s.publishing
	for {
		select {
		case result = <-s.result:
			return result, true, false
		case <-publishing:
			publishing, spent = nil, nil
		case <-spent:
			if s.gate.CompareAndSwap(gateOpen, gateShut) {
				return s.leave(true)
			}
			// The publish passed the gate as the bound ran out, and may have gone out.
			publishing, spent = nil, nil
		case <-requestCtx.Done():
			return s.leave(s.gate.CompareAndSwap(gateOpen, gateShut))
		}
	}
}

// leave ends the caller's wait for s. A sender that has already answered keeps its answer, which
// the caller then owns (answered). Otherwise the caller claims the inbox once the publish has
// passed the gate, since a reply to it can be queued there and the caller reads one before it ends
// the inbox (readyReply); the sender owns it when the caller shut the gate first, which unsent
// says, so nothing was published, no reply can come, and the caller is handed no inbox at all. A
// sender that met the gate shut answered nothing of its own: the caller owns its inbox, and ends it.
func (s *heldSend) leave(unsent bool) (heldResult, bool, bool) {
	if unsent {
		if s.owner.CompareAndSwap(inboxUnclaimed, inboxSender) {
			return heldResult{}, false, true
		}
	} else if s.owner.CompareAndSwap(inboxUnclaimed, inboxCaller) {
		return heldResult{inbox: s.inbox.Load()}, false, false
	}
	// The sender claimed the inbox for the caller, and its answer follows at once.
	result := <-s.result
	if errors.Is(result.err, errSendShut) {
		endReplies(result.inbox, false)
		return heldResult{}, false, true
	}
	return result, true, false
}

// heldSendEnded is the answer of a request to subject whose caller stopped waiting for its held send
// (heldSend.wait) under ctx: once ctx has ended, ctx's end, as a request answers it. While nothing
// was published that is the window's end before the publish, the answer publishConfirmed gives a
// window spent before its publish (windowEndedBeforePublish, errWindowElapsed), so the answer is
// the same whether the caller's wait or the sender's own window check reads the end first. It
// carries ctx's error and names no reconnect: a caller that cancels its own request reads it as
// that cancel, not as a read the bus left unanswered. Once the publish had begun, ctx's own error.
// While ctx runs, the loss of the connection, unsent when nothing was published and with its send
// not known once the publish had begun (lostOrClosed).
func (c *Client) heldSendEnded(ctx context.Context, subject string, unsent bool) error {
	if err := ctx.Err(); err != nil {
		if unsent {
			return windowEndedBeforePublish{fmt.Errorf("%w: %w", errWindowElapsed(subject), err)}
		}
		return err
	}
	return fmt.Errorf("bus: request to %q: %w", subject, c.lostOrClosed(nil, unsent))
}

// sendConfirmedOn is the send of a confirmed request of msg on the connection watch follows: the
// subscribe of its reply inbox (subscribe), beforePublish when it is not nil, and its publish and
// flush under requestCtx, the context the watch ends at the connection's loss (publishConfirmedOn). It
// returns the inbox and the send's error. The caller owns the inbox whenever it is not nil, and ends
// it once (endReplies); it is nil when the subscribe failed or had not answered, and for a held send
// its caller left before the publish, whose sender ends it (heldSend.leave). A request whose caller
// holds a lock across it (lockHeld) makes the send on a goroutine of its own and waits for it as
// heldSend describes; any other makes it on the caller's goroutine.
func (c *Client) sendConfirmedOn(ctx, requestCtx context.Context, watch connWatch, msg *nats.Msg, subscribe func() (*nats.Subscription, error), beforePublish func() error) (*nats.Subscription, error) {
	send := func(publish func(*nats.Msg) error) error {
		if beforePublish != nil {
			if err := beforePublish(); err != nil {
				return err
			}
		}
		return c.publishConfirmedOn(ctx, requestCtx, watch, msg, publish)
	}
	if !c.lockHeld(ctx) {
		inbox, err := subscribe()
		if err != nil {
			return nil, err
		}
		return inbox, send(watch.conn.PublishMsg)
	}
	result, answered, unsent := c.startHeldSend(watch.conn, subscribe, send).wait(requestCtx)
	if answered {
		return result.inbox, result.err
	}
	// The caller is handed the inbox of a send it left once the publish had begun, and reads a
	// reply queued there before it ends it, and none of a send it left before (heldSend.leave).
	return result.inbox, c.heldSendEnded(ctx, msg.Subject, unsent)
}
