package wirekit

import (
	"cmp"
	"context"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// A decoded body takes more memory than its bytes, so the large bodies that are in use at one time
// share one room. A body is whole before it waits for that room, so the bytes of all large bodies,
// those that still arrive or wait among them, have a limit of their own.
const (
	LargeBodyBytes = 64 << 10
	LargeBodyRoom  = 8 * MaxJSONRequestBytes

	LargeBodiesKept = 256 << 20

	// largeBodyWait is shorter than the 15 s after which a page gives up an attempt.
	LargeBodyWait              = 10 * time.Second
	largeBodyRetryAfterSeconds = 5
)

var (
	ErrRequestBodiesBusy  = requestBodiesBusy("the server holds as many large request bodies as it can, so this write did not run")
	ErrRequestBodyStopped = requestBodiesBusy("the rest of this large request body did not arrive in time, so this write did not run")
)

func requestBodiesBusy(message string) *apicode.Refused {
	refusal := Errorf(apicode.RequestBodiesBusy, "%s", message)
	refusal.RetryAfter = largeBodyRetryAfterSeconds
	return refusal
}

type LargeBodies struct {
	Wait time.Duration `json:"-" dispatch:"private"`
	// MostKept is how many bytes of large bodies the process holds at most, largeBodiesKept where it is zero.
	MostKept int64 `json:"-" dispatch:"private"`
	kept     atomic.Int64
	once     sync.Once
	room     *semaphore.Weighted
}

// Keep counts size more bytes of a large body until GiveBack, or refuses them at once: a body that
// waited here would keep the bytes it has.
func (b *LargeBodies) Keep(size int64) error {
	for {
		kept := b.kept.Load()
		if kept+size > cmp.Or(b.MostKept, LargeBodiesKept) {
			return ErrRequestBodiesBusy
		}
		if b.kept.CompareAndSwap(kept, kept+size) {
			return nil
		}
	}
}

func (b *LargeBodies) GiveBack(size int64) { b.kept.Add(-size) }

func (b *LargeBodies) Kept() int64 { return b.kept.Load() }

// Enter waits for room for a body of size bytes, which the caller has read to its end. Wait limits the
// wait alone, so a request that has not ended takes free room however short Wait is. The caller must
// hold no connection and no lock while it waits, since the bodies that have room may need them.
func (b *LargeBodies) Enter(ctx context.Context, size int64) (leave func(), err error) {
	b.once.Do(func() { b.room = semaphore.NewWeighted(LargeBodyRoom) })
	size = min(size, LargeBodyRoom)
	if b.room.TryAcquire(size) {
		if err := ctx.Err(); err != nil {
			b.room.Release(size)
			return nil, err
		}
		return func() { b.room.Release(size) }, nil
	}
	bounded, cancel := context.WithTimeout(ctx, cmp.Or(b.Wait, LargeBodyWait))
	defer cancel()
	if err := b.room.Acquire(bounded, size); err != nil {
		return nil, cmp.Or(ctx.Err(), error(ErrRequestBodiesBusy))
	}
	return func() { b.room.Release(size) }, nil
}
