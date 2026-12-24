package bustest

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/bus"
)

var errNoBatches = errors.New("the test sender sends no fast batch")

// NoBatches is embedded by a test's bus.Sender that sends no fast batch: it refuses no item before
// a send and stops every batch with nothing sent, so the caller sends the batch's items one at a
// time.
type NoBatches struct{}

// BatchRefusals answers no refusal for any item.
func (NoBatches) BatchRefusals(items []bus.BatchItem) []error {
	return make([]error, len(items))
}

// PublishBatchAsync answers a stop with nothing sent.
func (NoBatches) PublishBatchAsync(context.Context, []bus.BatchItem) <-chan bus.BatchOutcome {
	answer := make(chan bus.BatchOutcome, 1)
	answer <- bus.BatchOutcome{Err: &bus.BatchStopError{Cause: errNoBatches}}
	return answer
}
