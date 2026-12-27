package envoybus

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

// RunnerConsumer manages the merge-bot runner's named pull durable on its publisher's connection.
type RunnerConsumer struct {
	consumer *bus.DispatchDurable
}

// MergeBotRunnerConsumer returns the merge-bot runner's consumer capability.
func (p *Publisher) MergeBotRunnerConsumer() *RunnerConsumer {
	return &RunnerConsumer{consumer: p.client.DispatchDurable(bus.DispatchMergeBotRunnerDurable)}
}

// Info reads the runner durable without changing it.
func (c *RunnerConsumer) Info(ctx context.Context) (*ConsumerInfo, error) {
	info, err := c.consumer.Info(ctx)
	return consumerInfo(info), err
}

// Create declares the runner durable without deleting an existing consumer.
func (c *RunnerConsumer) Create(ctx context.Context, config ConsumerConfig) (*ConsumerInfo, error) {
	info, err := c.consumer.Create(ctx, bus.DispatchConsumerConfig(config))
	return consumerInfo(info), err
}

// Update changes the existing runner durable in place.
func (c *RunnerConsumer) Update(ctx context.Context, config ConsumerConfig) (*ConsumerInfo, error) {
	info, err := c.consumer.Update(ctx, bus.DispatchConsumerConfig(config))
	return consumerInfo(info), err
}

// Bind attaches to the existing runner pull durable and creates or deletes no consumer.
func (c *RunnerConsumer) Bind(ctx context.Context, filter string) (*RunnerPull, error) {
	pull, err := c.consumer.BindPull(ctx, filter)
	if err != nil {
		return nil, err
	}
	return &RunnerPull{pull: pull}, nil
}

// RunnerPull fetches and settles messages from one runner-durable binding.
type RunnerPull struct {
	pull *bus.DispatchPull
}

// Fetch reads up to batch runner deliveries within ctx, leaving settlement to the caller.
func (p *RunnerPull) Fetch(ctx context.Context, batch int) ([]*DurableMessage, error) {
	messages, err := p.pull.Fetch(ctx, batch)
	if messages == nil {
		return nil, err
	}
	out := make([]*DurableMessage, len(messages))
	for i, message := range messages {
		out[i] = &DurableMessage{Subject: message.Subject, Data: message.Data, Header: message.Header, message: message}
	}
	return out, err
}

// Close detaches this binding without deleting the runner durable.
func (p *RunnerPull) Close() error { return p.pull.Close() }
