package api

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// fillRecordReread is how long a server keeps an answer that a fill has not recorded itself done
// before it reads the fill's record again (fillRecordRead.done).
const fillRecordReread = time.Second

// fillRecordReadBound bounds one read of a fill's record. The read outlives the request that
// started it, since every request that arrives while it runs takes its answer; the bound keeps a
// read the pool cannot serve from holding them.
const fillRecordReadBound = 10 * time.Second

// fillRecordRead is what a server has read of one fill's record: whether it reads done, which it
// keeps once read for the life of the process, since nothing sets a finished fill's record back;
// and the moment, on the server's clock in nanoseconds, before which it reads the record no more
// after it read it not done. The server keeps one for the fill of priority_members
// (priorityMembersFilled), one for the fill of the fields it stores (priorityMembersFieldsFilled),
// one for the fill of the order it stores (priorityMembersOrderFilled), one for the fill of
// issue_resolved (issueResolvedFilled), one for the fill of meaning_vectors (meaningVectorsFilled)
// and one for the fill of embeddings.project_key that a search at a cut reads
// (embeddingProjectKeysFilledAtACut).
type fillRecordRead struct {
	filled   atomic.Bool
	rereadAt atomic.Int64
	reads    singleflight.Group
}

// done answers whether a read of the present may take the projection the fill writes: the request
// is of no cut, and read, the fill's record, has said done, now or before. A read at a cut keeps
// the walk, since the projection holds the present and no shadow gives it at a cut (asof). A true
// answer is kept for the life of the process, so a filled deployment pays no read of the record per
// request; a false one is read again at most once a fillRecordReread, on c. Requests that arrive
// while a read runs wait for its answer, and the read is not cut short when the request that started
// it ends: a request answered false while the record says done takes the slower read that skips the
// projection, for nothing. A read of the record that fails answers false, since that read answers
// right on any store, and logs warning unless the request that started it has ended.
func (r *fillRecordRead) done(ctx context.Context, c clock.Clock, read func(context.Context) (bool, error), warning string) bool {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return false
	}
	if r.filled.Load() {
		return true
	}
	if c.Now().UnixNano() < r.rereadAt.Load() {
		return false
	}
	answer := r.reads.DoChan("", func() (any, error) {
		if r.filled.Load() {
			return true, nil
		}
		now := c.Now().UnixNano()
		if now < r.rereadAt.Load() {
			return false, nil
		}
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fillRecordReadBound)
		defer cancel()
		done, err := read(readCtx)
		switch {
		case err != nil:
			if ctx.Err() == nil {
				slog.Warn(warning, "error", err)
			}
			r.rereadAt.Store(now + int64(fillRecordReread))
			return false, nil
		case done:
			r.filled.Store(true)
		default:
			r.rereadAt.Store(now + int64(fillRecordReread))
		}
		return done, nil
	})
	select {
	case result := <-answer:
		return result.Val.(bool)
	case <-ctx.Done():
		return false
	}
}
