package bus

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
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
// CreatedAt are those of a found consumer, Filters what it followed when it was found, StartSeq where
// it began, and Passed whether its server showed it past there, so that a message it does not follow
// can be behind it. A consumer with one copy that has delivered nothing never shows that. Open
// says of a missing one that a restart's replacement was still open, its start kept. Prior holds
// what a restart read of the consumer that it replaces or that went before the restart could keep
// it, and Create is the create of a sent step.
type SessionConsumerStep struct {
	Kind      SessionConsumerStepKind
	Name      string
	CreatedAt time.Time
	Filters   []string
	StartSeq  uint64
	Passed    bool
	Open      bool
	Prior     SessionConsumerStart
	Create    *SentCreate
}

// SentCreate is one create of a session's consumer, however often it is sent. Whoever sends it
// records here how it ended, so whoever holds it knows that from then on. Plan names the consumer
// and holds the stream and its last sequence as read before the create.
type SentCreate struct {
	Plan SessionConsumerStart

	mu         sync.Mutex
	unanswered int
	made       time.Time
	disowned   bool
}

// Sends records that the create goes out once more.
func (c *SentCreate) Sends() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.unanswered++
}

// Answers records how the create sent last ended: with the consumer, with a refusal, or before a
// server took it, also where an earlier create that can still be made kept it from being sent
// (ErrSessionConsumerCreating). Any other error is no answer.
func (c *SentCreate) Answers(info *jetstream.ConsumerInfo, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var refused *jetstream.APIError
	switch {
	case err == nil:
		c.unanswered--
		c.made = info.Created
	case neverServed(err), errors.As(err, &refused) && !errors.Is(err, ErrConsumerWriteUnconfirmed):
		c.unanswered--
	}
}

// Disown records that a create with no answer did not make the consumer that a later read found.
func (c *SentCreate) Disown() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.disowned = true
}

// MadeAt is the creation time of the consumer that the create was answered with, and zero where it
// was not answered with one.
func (c *SentCreate) MadeAt() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.made
}

// Open reports whether the create can have made a consumer that the listener does not know of.
func (c *SentCreate) Open() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.made.IsZero() && c.unanswered > 0 && !c.disowned
}

// Made reports whether the create made the consumer of this name and creation time. Where the
// create got no answer, the name decides. Under fixed names that is a guess, since another call's
// consumer has the same name, and so is an answer: the server answers a create of the same
// settings with the consumer that it holds, whoever made it.
func (c *SentCreate) Made(name string, created time.Time) bool {
	if made := c.MadeAt(); !made.IsZero() {
		return made.Equal(created)
	}
	return c.Open() && c.Plan.Name == name
}

// SentStep is the step of the create once it may have reached the server.
func (c *SessionConsumerCreate) SentStep() SessionConsumerStep {
	return SessionConsumerStep{Kind: ConsumerCreateSent, Create: c.sent}
}

// Disown is SentCreate.Disown of the create.
func (c *SessionConsumerCreate) Disown() { c.sent.Disown() }

func neverServed(err error) bool {
	var unsent notSent
	return errors.As(err, &unsent) || errors.Is(err, ErrConsumerNotGranted) || errors.Is(err, nats.ErrNoResponders) || errors.Is(err, ErrSessionConsumerCreating)
}

type consumerSteps struct {
	steps []SessionConsumerStep
}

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
		takeStep(ctx, foundStep(info))
	}
}

func foundStep(info *jetstream.ConsumerInfo) SessionConsumerStep {
	return SessionConsumerStep{Kind: ConsumerFound, Name: info.Name, CreatedAt: info.Created,
		Filters: filterSubjectsOf(info.Config), StartSeq: info.Config.OptStartSeq, Passed: info.Delivered.Stream >= info.Config.OptStartSeq}
}

func (s *SessionConsumers) stepMissing(ctx context.Context, name string) {
	_, pending := s.pendingStart(name)
	takeStep(ctx, SessionConsumerStep{Kind: ConsumerMissing, Open: pending})
}

func (s *SessionConsumers) stepRecreates(ctx context.Context, prior *jetstream.ConsumerInfo, cause recreateCause) {
	step := SessionConsumerStep{Kind: ConsumerReplaced, Prior: SessionConsumerStart{Created: true}.replacing(prior)}
	if cause == recreateConsumerGone {
		step.Kind = ConsumerMissing
		_, step.Open = s.pendingStart(prior.Name)
	}
	takeStep(ctx, step)
}
