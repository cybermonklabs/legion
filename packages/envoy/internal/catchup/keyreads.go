package catchup

import (
	"context"
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
)

// keyReadsInFlight is the most leader reads of envoy_context_records' keys that one request has in
// flight at once (readContextKeys). Only a write that carries an expectation can be refused, so a
// change's reads of its keys need not wait for each other; the bound keeps the burst a request puts
// on the stream's leader small.
const keyReadsInFlight = 16

// keyHeld is what a read of one key of envoy_context_records at the stream's leader found
// (keyValue): its newest message, and whether that is a value.
type keyHeld struct {
	msg  bus.SubjectMessage
	held bool
}

// readContextKeys reads each of subjects, keys of envoy_context_records, at the stream's leader
// (keyValue), at most keyReadsInFlight at once, and answers what each read found, in the order of
// subjects. The first read that fails ends the others, and its error is the answer.
func (s *Service) readContextKeys(ctx context.Context, conn *bus.Client, subjects []string) ([]keyHeld, error) {
	reads := make([]keyHeld, len(subjects))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg     sync.WaitGroup
		once   sync.Once
		failed error
	)
	slots := make(chan struct{}, keyReadsInFlight)
	for i, subject := range subjects {
		slots <- struct{}{}
		if err := ctx.Err(); err != nil {
			once.Do(func() { failed = err })
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			msg, held, err := s.keyValue(ctx, conn, contextRecordsStream, subject)
			if err != nil {
				once.Do(func() {
					failed = fmt.Errorf("read the key %s: %w", subject, err)
					cancel()
				})
				return
			}
			reads[i] = keyHeld{msg: msg, held: held}
		})
	}
	wg.Wait()
	if failed != nil {
		return nil, failed
	}
	return reads, nil
}

// budgetRefused reports whether the request's byte budget refused a part of its stores
// (chargeContextStores), so that a store of a key it did not charge answers that refusal
// (checkChargedStore).
func budgetRefused(ctx context.Context) bool {
	request, ok := ctx.Value(contextBudgetRequestKey{}).(*contextBudgetRequest)
	return ok && request.rate != nil
}
