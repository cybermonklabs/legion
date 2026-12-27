package bus

import (
	"context"

	"github.com/nats-io/nats.go"
)

type DispatchPull struct {
	sub *nats.Subscription
}

func (d *DispatchDurable) BindPull(ctx context.Context, filter string) (*DispatchPull, error) {
	sub, err := d.client.JS().PullSubscribe(filter, "", nats.Bind(Stream, d.name), nats.Context(ctx))
	if err != nil {
		return nil, err
	}
	return &DispatchPull{sub: sub}, nil
}

func (p *DispatchPull) Fetch(ctx context.Context, batch int) ([]DispatchMessage, error) {
	messages, err := p.sub.Fetch(batch, nats.Context(ctx))
	if messages == nil {
		return nil, err
	}
	out := make([]DispatchMessage, len(messages))
	for i, message := range messages {
		out[i] = DispatchMessage{Subject: message.Subject, Data: message.Data, Header: message.Header, msg: message}
	}
	return out, err
}

func (p *DispatchPull) Close() error { return p.sub.Unsubscribe() }
