package stores

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/kvpublish"
)

// Outcome distinguishes an observed stored operation from a refused attempt and uncertainty.
type Outcome uint8

const (
	// Unknown includes an unanswered write hidden by a later history-one replacement.
	Unknown Outcome = iota
	// Stored means an acknowledgement or the operation's own identity was observed.
	Stored
	// NotStored excludes this attempt, or an operation with no earlier unanswered attempt.
	NotStored
)

// WriteOutcome keeps this attempt separate from all attempts of the same operation.
type WriteOutcome struct {
	Attempt   Outcome
	Operation Outcome
}

// ErrPublishTimeout means publishing would leave no remaining overall time for a reread.
var ErrPublishTimeout = errors.New("stores: publish timeout must be positive and less than the remaining overall timeout")

func publishContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	deadline, bounded := ctx.Deadline()
	if !bounded || timeout <= 0 || !time.Now().Add(timeout).Before(deadline) {
		return nil, nil, ErrPublishTimeout
	}
	child, cancel := context.WithTimeout(ctx, timeout)
	return child, cancel, nil
}

func writeOutcome(err error, own, priorUnanswered bool) WriteOutcome {
	if err == nil {
		return WriteOutcome{Attempt: Stored, Operation: Stored}
	}
	if own {
		return WriteOutcome{Attempt: Unknown, Operation: Stored}
	}
	var apiError *jetstream.APIError
	refused := errors.Is(err, ErrNoPlace) || errors.Is(err, jetstream.ErrKeyRevisionMismatch) || errors.As(err, &apiError)
	if !refused || kvpublish.IsOutage(err) {
		return WriteOutcome{Attempt: Unknown, Operation: Unknown}
	}
	operation := NotStored
	if priorUnanswered {
		operation = Unknown
	}
	return WriteOutcome{Attempt: NotStored, Operation: operation}
}

const streamStoreFailed jetstream.ErrorCode = 10077

// LogFull reports whether the server refused the write because the stream is full. It says so before it stores
// anything. The code alone proves nothing, since the server gives it for each failure of a store.
func LogFull(err error) bool {
	var refused *jetstream.APIError
	return errors.As(err, &refused) && refused.ErrorCode == streamStoreFailed &&
		(refused.Description == "maximum bytes exceeded" || refused.Description == "maximum messages exceeded")
}
