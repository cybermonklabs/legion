package bus

import (
	"context"
	"errors"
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
	// ConsumerCreateRefused: the server refused the create sent last.
	ConsumerCreateRefused
	// ConsumerMade: the server answered the create sent last with the consumer it made.
	ConsumerMade
)

// SessionConsumerStep is one thing that a call did to a session's consumer or read of it. CreatedAt
// is the creation time of the consumer that a found or a made step names. Plan is what a replaced
// or a sent step knows of the consumer to come: the facts of the one it replaces, and, once the
// create is sent, the stream and its last sequence as read just before.
type SessionConsumerStep struct {
	Kind      SessionConsumerStepKind
	CreatedAt time.Time
	Plan      SessionConsumerStart
}

// SentStep is the step of the create once it may have reached the server.
func (c *SessionConsumerCreate) SentStep() SessionConsumerStep {
	return SessionConsumerStep{Kind: ConsumerCreateSent, Plan: c.Start}
}

// MadeHere reports whether the call created the consumer that start names with a create of its own.
// It is false where the call found that consumer again and kept it, since LastSeq was then read
// after the create. Where the create got no answer it is a guess: a consumer that another call made
// under the same name is taken for this call's.
func (start SessionConsumerStart) MadeHere() bool {
	made := false
	for _, step := range start.Steps {
		switch step.Kind {
		case ConsumerCreateSent:
			made = true
		case ConsumerCreateRefused:
			made = false
		case ConsumerMade:
			made = step.CreatedAt.Equal(start.CreatedAt)
		}
	}
	return start.Created && made
}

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
		takeStep(ctx, SessionConsumerStep{Kind: ConsumerFound, CreatedAt: info.Created})
	}
}

func stepReplaced(ctx context.Context, prior *jetstream.ConsumerInfo) {
	takeStep(ctx, SessionConsumerStep{Kind: ConsumerReplaced, Plan: SessionConsumerStart{Created: true}.replacing(prior)})
}

func stepCreateEnded(ctx context.Context, info *jetstream.ConsumerInfo, err error) {
	var refused *jetstream.APIError
	switch {
	case err == nil:
		takeStep(ctx, SessionConsumerStep{Kind: ConsumerMade, CreatedAt: info.Created})
	case errors.As(err, &refused) && !errors.Is(err, ErrConsumerWriteUnconfirmed):
		takeStep(ctx, SessionConsumerStep{Kind: ConsumerCreateRefused})
	}
}
