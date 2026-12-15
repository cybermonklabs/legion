package access

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PrivateWatch answers whether the deployment holds a private project (AnyProjectPrivate) for a
// reader that keeps viewers open, the live socket and the document socket. An open viewer of a
// deployment that holds no private project sees every row (R9), and only a project made private
// takes that from it, so while none is private such a reader keeps what it holds, however many
// access changes it hears of, and asks this once a change rather than reading each caller again.
// It reads once for each access change its process hears of (Moved), and every asker shares that
// read.
type PrivateWatch struct {
	q store.Queryer

	mu sync.Mutex
	// moves counts Moved. read is the last read begun, stamped with the moves it began at, so an
	// ask made after a Moved never takes a read begun before it; nil once a read failed.
	moves uint64
	read  *privateRead
}

// privateRead is one read of whether any project is private: once done is closed, its answer or
// the error it failed with.
type privateRead struct {
	moves   uint64
	done    chan struct{}
	private bool
	err     error
}

// NewPrivateWatch is a watch that reads through q.
func NewPrivateWatch(q store.Queryer) *PrivateWatch {
	return &PrivateWatch{q: q}
}

// Moved forgets what the watch knows, as an access change was heard of: an access announcement
// (store.AccessChangedChannel), a session-access announcement (events.SessionAccessChannel), a
// reconnect of the listener that hears them, since a change announced while it had no connection
// reached nobody, or a relayed event that can move what a viewer sees. Call it before the readers
// that keep viewers are told of the change, so none of them takes the answer from before it. A nil
// watch does nothing.
func (w *PrivateWatch) Moved() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.moves++
}

// AnyPrivate answers whether any project is private, taking the read begun since the last Moved
// where there is one and waiting for it while it runs. A read that fails is not kept: an ask that
// waited for it asks again, and the next ask reads anew, so an asker whose own context ended its
// read ends no other. Read it on a context bound to no cut (asof.WithoutCut): the answer is the
// present's. A nil watch answers true, so its reader reads each caller as it would with no watch.
func (w *PrivateWatch) AnyPrivate(ctx context.Context) (bool, error) {
	if w == nil {
		return true, nil
	}
	for {
		w.mu.Lock()
		read := w.read
		if read == nil || read.moves != w.moves {
			read = &privateRead{moves: w.moves, done: make(chan struct{})}
			w.read = read
			w.mu.Unlock()
			read.private, read.err = AnyProjectPrivate(ctx, w.q)
			if read.err != nil {
				w.mu.Lock()
				if w.read == read {
					w.read = nil
				}
				w.mu.Unlock()
			}
			close(read.done)
			return read.private, read.err
		}
		w.mu.Unlock()
		select {
		case <-read.done:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		if read.err == nil {
			return read.private, nil
		}
	}
}
