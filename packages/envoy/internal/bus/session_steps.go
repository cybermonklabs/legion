package bus

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

type SessionConsumerStepKind int

const (
	// ConsumerFound: the server answered a read of the session's consumer with this one.
	ConsumerFound SessionConsumerStepKind = iota
	// ConsumerMissing: a call that gives the session a consumer found that it has none.
	ConsumerMissing
	// ConsumerReplaced: a restart began to replace the consumer that it read.
	ConsumerReplaced
	// ConsumerCreateSent: a create of the session's consumer may reach the server from here on.
	ConsumerCreateSent
)

// SessionConsumerStep is one thing that a call did to a session's consumer or read of it. Name and
// CreatedAt are those of a found consumer, Prior holds what a replaced step knows of the consumer
// that it replaces, and Create is the create of a sent step.
type SessionConsumerStep struct {
	Kind      SessionConsumerStepKind
	Name      string
	CreatedAt time.Time
	Prior     SessionConsumerStart
	Create    *SentCreate
}

// SentCreate is one create of a session's consumer, however often it is sent. Whoever sends it
// records here how it ended, so a reader that holds it learns that at any later time.
type SentCreate struct {
	// Plan names the consumer and holds the stream and its last sequence as read before the create.
	Plan SessionConsumerStart

	mu         sync.Mutex
	unanswered int
	made       time.Time
	disowned   bool
}

func (c *SentCreate) sending() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.unanswered++
}

func (c *SentCreate) answered(info *jetstream.ConsumerInfo, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var refused *jetstream.APIError
	switch {
	case err == nil:
		c.unanswered--
		c.made = info.Created
	case errors.As(err, &refused) && !errors.Is(err, ErrConsumerWriteUnconfirmed):
		c.unanswered--
	}
}

// Disown records that the consumer under the create's name is another call's.
func (c *SentCreate) Disown() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.disowned = true
}

// MayHaveMade reports whether the create made a consumer, or got no answer and can have made one.
func (c *SentCreate) MayHaveMade() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.made.IsZero() || c.unanswered > 0 && !c.disowned
}

// Made reports whether the create made the consumer of this name and creation time. Where the
// create got no answer, the name decides. Under fixed names that is a guess, since another call's
// consumer has the same name.
func (c *SentCreate) Made(name string, created time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.made.IsZero() {
		return c.made.Equal(created)
	}
	return c.unanswered > 0 && !c.disowned && c.Plan.Name == name
}

// SentStep is the step of the create once it may have reached the server.
func (c *SessionConsumerCreate) SentStep() SessionConsumerStep {
	return SessionConsumerStep{Kind: ConsumerCreateSent, Create: c.sent}
}

// Disown records that the consumer under the create's name is another call's.
func (c *SessionConsumerCreate) Disown() { c.sent.Disown() }

type consumerSteps struct{ steps []SessionConsumerStep }

type consumerStepsKey struct{}

func withConsumerSteps(ctx context.Context) (context.Context, *consumerSteps) {
	taken := &consumerSteps{}
	return context.WithValue(ctx, consumerStepsKey{}, taken), taken
}

func takeStep(ctx context.Context, step SessionConsumerStep) {
	if taken, ok := ctx.Value(consumerStepsKey{}).(*consumerSteps); ok {
		taken.steps = append(taken.steps, step)
	}
}

func stepFound(ctx context.Context, info *jetstream.ConsumerInfo) {
	if info != nil {
		takeStep(ctx, SessionConsumerStep{Kind: ConsumerFound, Name: info.Name, CreatedAt: info.Created})
	}
}

func stepReplaced(ctx context.Context, prior *jetstream.ConsumerInfo) {
	takeStep(ctx, SessionConsumerStep{Kind: ConsumerReplaced, Prior: SessionConsumerStart{Created: true}.replacing(prior)})
}
