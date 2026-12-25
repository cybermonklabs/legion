package bus

import (
	"context"
	"slices"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
)

type bindConnection struct {
	conn *nats.Conn
	js   nats.JetStreamContext
}

func (c *Client) connectionForBind(ctx context.Context) (bindConnection, error) {
	if ctx.Done() == nil {
		c.mu.Lock()
		current := bindConnection{conn: c.Conn, js: c.js}
		c.mu.Unlock()
		return current, nil
	}
	current, _, err := Bounded(ctx, nil, func() (bindConnection, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return bindConnection{conn: c.Conn, js: c.js}, nil
	})
	return current, err
}

func (c *Client) bindRegistered(ctx context.Context, subscription *recoverableSubscription, registration recoverableSubscription, conn *nats.Conn, js nats.JetStreamContext, replaced *nats.Subscription, returned bool) (*nats.Subscription, error) {
	if ctx.Done() == nil {
		retireSubscription(replaced)
		sub, err := bind(registration, conn, js)
		if err := c.endBind(subscription, registration.binding, sub, err, returned); err != nil {
			return nil, err
		}
		return sub, nil
	}
	native := registration
	if supplied := suppliedContext(registration.opts); supplied != nil {
		shown, _ := clock.WithShownDeadline(supplied)
		native.opts = append(slices.Clone(registration.opts), nats.Context(shown))
	}
	sub, _, err := boundedResource(ctx, conn, func() (*nats.Subscription, error) {
		retireSubscription(replaced)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		reconnects := reconnectsOf(conn)
		c.subscriptionsMu.Lock()
		if subscription.binding != registration.binding {
			c.subscriptionsMu.Unlock()
			return nil, errSendSuperseded
		}
		if err := ctx.Err(); err != nil {
			c.subscriptionsMu.Unlock()
			return nil, err
		}
		subscription.sentOn, subscription.sentReconnects = conn, reconnects
		c.subscriptionsMu.Unlock()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return bind(native, conn, js)
	}, retireSubscription)
	if err := c.endBind(subscription, registration.binding, sub, err, returned); err != nil {
		return nil, err
	}
	return sub, nil
}

func retireSubscription(sub *nats.Subscription) {
	if sub != nil {
		_ = sub.Unsubscribe()
	}
}

func retireStoppedSubscription(sub *nats.Subscription, mode clientStopMode) {
	if mode == clientDrainCollected {
		_ = sub.Drain()
	} else {
		retireSubscription(sub)
	}
}
