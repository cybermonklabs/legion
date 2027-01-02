package stores

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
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

const writeAtMost = 3 * time.Second

// WriteTimeout is how long one write may wait for its answer: at most half of the time that is left, since one without an
// answer needs a reading after it.
func WriteTimeout(ctx context.Context) time.Duration {
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return writeAtMost
	}
	return min(writeAtMost, time.Until(deadline)/2)
}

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

const (
	messageTooLarge   jetstream.ErrorCode = 10054
	streamStoreFailed jetstream.ErrorCode = 10077
)

// LogFull reports whether the server refused the write because the stream is full. It says so before it stores
// anything. The code alone proves nothing, since the server gives it for each failure of a store.
func LogFull(err error) bool {
	var refused *jetstream.APIError
	return errors.As(err, &refused) && refused.ErrorCode == streamStoreFailed &&
		(refused.Description == "maximum bytes exceeded" || refused.Description == "maximum messages exceeded")
}

// NumberRefused reports whether err is the server's own refusal of a write for its expected number. It stored nothing
// then. Where the reading after it still shows that number, the same write may be made again.
func NumberRefused(err error) bool { return errors.Is(err, jetstream.ErrKeyRevisionMismatch) }

// LogTakesNothing reports whether err, the error of a read or a write of the log, is the log's own refusal or silence,
// so that the next entry has little hope either. What concerns one entry or this replica alone is neither: a conflict
// at the entry's number, an entry that is too large, a subject that cannot be read, a request that found no place here,
// a caller that has left, and the part of the log's identity that fan-out's store did not give.
func LogTakesNothing(err error) bool {
	for _, other := range []error{context.Canceled, ErrLossUnread, ErrNoPlace, bus.ErrUnreadableSubject, jetstream.ErrKeyRevisionMismatch} {
		if errors.Is(err, other) {
			return false
		}
	}
	var refused *jetstream.APIError
	if errors.As(err, &refused) {
		return refused.ErrorCode != messageTooLarge
	}
	return kvpublish.IsOutage(err) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrNoResponders) || errors.Is(err, bus.ErrNoLeaderAnswered)
}
