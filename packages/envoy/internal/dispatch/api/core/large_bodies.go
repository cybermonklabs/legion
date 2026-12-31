package core

import (
	"cmp"
	"context"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// A decoded body takes more memory than its bytes, so the large bodies that are in use at one time
// share one room.
const (
	LargeBodyBytes = 64 << 10
	LargeBodyRoom  = 8 * MaxJSONRequestBytes

	// largeBodyWait is shorter than the 15 s after which a page gives up an attempt.
	largeBodyWait              = 10 * time.Second
	largeBodyRetryAfterSeconds = 5
)

var ErrRequestBodiesBusy = func() *apicode.Refused {
	refusal := Errorf(apicode.RequestBodiesBusy, "the server holds as many large request bodies as it can, so this write did not run")
	refusal.RetryAfter = largeBodyRetryAfterSeconds
	return refusal
}()

type LargeBodies struct {
	Wait time.Duration `json:"-" dispatch:"private"`
	once sync.Once
	room *semaphore.Weighted
}

// Enter waits for room for a body of size bytes, which the caller has read to its end. The caller
// must hold no connection and no lock while it waits, since the bodies that have room may need them.
func (b *LargeBodies) Enter(ctx context.Context, size int64) (leave func(), err error) {
	b.once.Do(func() { b.room = semaphore.NewWeighted(LargeBodyRoom) })
	size = min(size, LargeBodyRoom)
	bounded, cancel := context.WithTimeout(ctx, cmp.Or(b.Wait, largeBodyWait))
	defer cancel()
	if err := b.room.Acquire(bounded, size); err != nil {
		return nil, cmp.Or(ctx.Err(), error(ErrRequestBodiesBusy))
	}
	return func() { b.room.Release(size) }, nil
}
