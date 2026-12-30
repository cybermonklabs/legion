package bustest

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

var errNoBatches = errors.New("the test sender sends no fast batch")

// NoBatches is embedded by a test's bus.Sender that sends no fast batch: it refuses no item before
// a send and stops every batch with nothing sent, so the caller sends the batch's items one at a
// time.
type NoBatches struct{}

// BatchRefusals answers no refusal for any item, and no refusal of the window.
func (NoBatches) BatchRefusals(items []contracts.Envelope) ([]error, error) {
	return make([]error, len(items)), nil
}

// PublishBatchAsync answers a stop with nothing sent, as the call returns.
func (NoBatches) PublishBatchAsync(_ context.Context, items []contracts.Envelope) bus.BatchSends {
	return stopBatch(len(items))
}

// PublishAutomaticBatch leaves test copies to the single-publish path.
func (NoBatches) PublishAutomaticBatch(_ context.Context, items []bus.AutomaticDeliveryBatchItem) bus.BatchSends {
	return stopBatch(len(items))
}

func stopBatch(count int) bus.BatchSends {
	answer := make(chan bus.BatchOutcome, 1)
	answer <- bus.BatchOutcome{Err: &bus.BatchStopError{Cause: errNoBatches}}
	return FanOutBatch(count, answer)
}

// Stop does nothing: the test sender has no batch to stop and no answer to take back.
func (NoBatches) Stop() {}

// FanOutBatch gives each of n items its answer from one batch outcome, for the test senders: it
// reads the outcome once, answers each item as bus.BatchItemAnswer gives it, and passes the outcome
// on in Outcome. An outcome already in when it is called is given before it returns, so a caller
// reads a batch refused before anything was sent as the call returns, as it reads a window's.
func FanOutBatch(n int, outcome <-chan bus.BatchOutcome) bus.BatchSends {
	answers := make([]chan error, n)
	sends := bus.BatchSends{Answers: make([]<-chan error, n)}
	for i := range answers {
		answers[i] = make(chan error, 1)
		sends.Answers[i] = answers[i]
	}
	passed := make(chan bus.BatchOutcome, 1)
	sends.Outcome = passed
	give := func(answered bus.BatchOutcome) {
		for i, answer := range answers {
			answer <- bus.BatchItemAnswer(i, answered)
		}
		passed <- answered
	}
	select {
	case answered := <-outcome:
		give(answered)
	default:
		go func() { give(<-outcome) }()
	}
	return sends
}
