//go:build natslive && unix

package catchuptest

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// CommitHold holds one head commit on a replica after the reads the commit is conditional on and
// before its batch is sent, until the test releases it (HoldRegistrationCommit).
type CommitHold struct {
	sid      string
	taken    atomic.Bool
	reached  chan struct{}
	released chan struct{}
	release  sync.Once
}

// HoldRegistrationCommit makes the replica of cfg hold the first head commit of a context of session
// sid that it sends, at its recordWriting point (catchup.SetRecordWriting), until Release or the end
// of the commit's context, which the replica's stop or the request's own bound ends: once released
// the commit goes out, and once its context has ended it returns unsent. Every later commit, and
// every commit of another session, goes on. The point names a write by its head subject alone
// (native.ContextSubject), so the commit held is a registration's where the test sends sid's
// registrations before any follow, unfollow or retirement of its contexts.
func HoldRegistrationCommit(cfg *catchup.Config, sid string) *CommitHold {
	h := &CommitHold{sid: sid, reached: make(chan struct{}), released: make(chan struct{})}
	catchup.SetRecordWriting(cfg, h.writing)
	return h
}

func (h *CommitHold) writing(ctx context.Context, subject string) {
	cid, ok := strings.CutPrefix(subject, native.ContextPrefix+h.sid+".")
	if !ok || !native.ValidContextID(cid) || !h.taken.CompareAndSwap(false, true) {
		return
	}
	close(h.reached)
	select {
	case <-h.released:
	case <-ctx.Done():
	}
}

// Reached returns once the replica holds the commit, or ctx's error if ctx ends first.
func (h *CommitHold) Reached(ctx context.Context) error {
	select {
	case <-h.reached:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Release lets the held commit go; a commit that comes after it is not held at all.
func (h *CommitHold) Release() {
	h.release.Do(func() { close(h.released) })
}
