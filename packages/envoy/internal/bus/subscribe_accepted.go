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
// valid and reports the refusal only as the connection's last error, so the nil error here is the
// proof that the server took it. A refusal is ErrSubscriptionRefused with the server's words. A
// subscription that comes with an error is the caller's to end.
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
		before := current().LastError()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		sub, err = subscribe()
		if err != nil {
			return sub, err
		}
		conn := current()
		if err := conn.FlushWithContext(ctx); err != nil {
			return sub, fmt.Errorf("bus: flush the subscription to %s within %s: %w", subject, wait, err)
		}
		if after := conn.LastError(); !SameError(after, before) {
			if refusal, ok := readSubscriptionRefusal(after); ok && refusal.subject == subject {
				return sub, fmt.Errorf("%w to %q: %w", ErrSubscriptionRefused, subject, after)
			}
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
