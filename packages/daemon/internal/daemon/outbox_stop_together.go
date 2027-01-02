package daemon

import (
	"context"
	"errors"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func (r *outbox) runTogether(ctx context.Context, rows []record.OutboxRow) error {
	left := make(chan record.OutboxRow, len(rows))
	for _, row := range rows {
		left <- row
	}
	close(left)
	var mu sync.Mutex
	var failed error
	take := func() {
		for row := range left {
			if ctx.Err() != nil {
				return
			}
			if err := r.runRow(ctx, row); err != nil {
				mu.Lock()
				failed = errors.Join(failed, err)
				mu.Unlock()
			}
		}
	}
	taken := make(chan struct{})
	var beside sync.WaitGroup
	if r.permits != nil {
		for range rows[1:] {
			permit := r.permits.ask()
			beside.Go(func() {
				select {
				case <-permit:
					defer r.permits.release()
					take()
				case <-taken:
					r.permits.cancel(permit)
				}
			})
		}
	}
	take()
	close(taken)
	beside.Wait()
	return failed
}
