package bus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nats-io/nats.go"
)

// ErrSubscriptionRefused is the server's refusal of a subscription that the NATS grant does not
// allow.
var ErrSubscriptionRefused = errors.New("bus: NATS refused the subscription")

// SubscribeAccepted runs subscribe, which subscribes to subject on the connection that current
// answers, and waits within ctx and the client's request wait for the server to answer a round
// trip, which it does after it has judged the subscription. nats.go keeps a refused subscription
// valid and reports the refusal only as an error of the connection, whose last error a later one
// replaces. So where the last error is new and another's, it also waits, within the same bound,
// until the client has handled that one, and with it each error before it. A refusal is
// ErrSubscriptionRefused with the server's words. The server names no subject when it refuses a
// subscription for the connection's limit of them, so any such refusal in that time is an error. A
// nil error is the proof that the server took the subscription, with one exception: nats.go has one
// value for every slow consumer and one for that limit, so where the last error is the same one of
// them before and after, a refusal that the client has not handled yet goes unseen. A subscription
// that comes with an error is the caller's to end.
func (c *Client) SubscribeAccepted(ctx context.Context, current func() *nats.Conn, subject string, subscribe func() (*nats.Subscription, error)) (*nats.Subscription, error) {
	wait := cmp.Or(c.requestWait, flushWait)
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	var pending struct {
		sync.Mutex
		sub       *nats.Subscription
		abandoned bool
	}
	sub, answered, err := Bounded(ctx, nil, func() (sub *nats.Subscription, err error) {
		defer func() {
			pending.Lock()
			pending.sub = sub
			abandoned := pending.abandoned
			pending.Unlock()
			if abandoned && sub != nil {
				_ = sub.Unsubscribe()
			}
		}()
		heard := c.heard.watch(current())
		defer heard.stop()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		sub, err = subscribe()
		if err != nil {
			return sub, err
		}
		conn := current()
		reconnects := reconnectsOf(conn)
		if err := conn.FlushWithContext(ctx); err != nil {
			return sub, fmt.Errorf("bus: flush the subscription to %s within %s: %w", subject, wait, err)
		}
		refusal := heard.subscriptionRefusal(ctx, conn, reconnects, func(refused subscriptionRefusalText) bool {
			return refused.subject == subject
		})
		switch {
		case errors.Is(refusal, nats.ErrPermissionViolation):
			return sub, fmt.Errorf("%w to %q: %w", ErrSubscriptionRefused, subject, refusal)
		case refusal != nil:
			return sub, fmt.Errorf("bus: read the server's answer to the subscription to %s within %s: %w", subject, wait, refusal)
		}
		return sub, ctx.Err()
	})
	if !answered {
		pending.Lock()
		pending.abandoned = true
		late := pending.sub
		pending.Unlock()
		if late != nil {
			go func() { _ = late.Unsubscribe() }()
		}
	}
	return sub, err
}
