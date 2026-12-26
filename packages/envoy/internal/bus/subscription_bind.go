package bus

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
)

type bindConnection struct {
	conn *nats.Conn
	js   nats.JetStreamContext
}

func (c *Client) connectionForBind(ctx context.Context) (bindConnection, error) {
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
	native.opts = copiedOptions(registration.opts)
	if supplied := suppliedContext(native.opts); supplied != nil {
		shown, _ := clock.WithShownDeadline(supplied)
		native.opts = append(native.opts, nats.Context(shown))
	}
	var retired chan struct{}
	if replaced != nil {
		retired = make(chan struct{})
	}
	sub, _, err := startBounded(func() (*nats.Subscription, error) {
		retireSubscription(replaced)
		if retired != nil {
			close(retired)
		}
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
	}).await(ctx, conn, retireSubscription)
	if err != nil && retired != nil {
		select {
		case <-retired:
		default:
			go func() {
				<-retired
				_ = c.endBind(subscription, registration.binding, nil, err, returned)
			}()
			return nil, err
		}
	}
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
