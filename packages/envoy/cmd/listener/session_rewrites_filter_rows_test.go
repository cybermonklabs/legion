package main

import (
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The topics the rows of TestAnUnconfirmedFilterWriteOnAnotherListenerSendsTheNextHeartbeatToTheFullPath
// follow: kept stays in every row, dropped is the one an unsubscribe removes, added is the one the
// answering listener's newer row adds, and leaving is a GitHub repository's that the edge prune
// removes.
const (
	rewriteKept    = "notifications.team.rewrite-kept"
	rewriteDropped = "notifications.team.rewrite-dropped"
	rewriteAdded   = "notifications.team.rewrite-added"
)

var rewriteLeaving = contracts.GithubRepositoryPrefix("acme", "two") + ".>"

// filterRewriteRow is one row of that test: the answering listener (causeCase's a), which keeps s,
// and the writing listener, whose main client and interest registry each reach the server through
// a proxy of its own.
type filterRewriteRow struct {
	*causeCase
	writer  *rewriteRig
	s       *causeSession
	store   sessionStore
	standIn *sessionStandIn
	window  *rewriteWindow
	// newer is the topics of the newer row the answering listener stored, and before the entry as
	// that registration left it; stored says it did.
	newer  []string
	before storedEntry
	stored bool
}

// storeNewer has the answering listener store the newer row - a full registration of the topics
// keep and rewriteAdded, which it then keeps - and reads the entry that registration wrote.
func (r *filterRewriteRow) storeNewer(t *testing.T, keep ...string) {
	t.Helper()
	topics := append(slices.Clone(keep), rewriteAdded)
	newer := r.s.body.with("topics", topics)
	r.wire.syncConsumer(t, r.writer.deps.consumers.consumers)
	r.registerBody(t, r.s, newer, "the answering listener's registration of a newer row, under the writing listener's filter write", wantFullPath)
	r.s.body, r.newer = newer, topics
	r.before = r.store.entry(t, r.s.id)
	r.stored = true
}

// awaitRewrites waits for the writing listener's rewrites to end: at once where they hold nothing.
func (r *filterRewriteRow) awaitRewrites(t *testing.T) {
	t.Helper()
	r.writer.rewrites.await(testwait.Context(t))
	r.wire.syncConsumer(t, r.writer.deps.consumers.consumers)
}

// requireRestored requires what every row requires once the writing listener's write has ended and
// its rewrites have ended.
func (r *filterRewriteRow) requireRestored(t *testing.T, cause string) {
	t.Helper()
	if !r.stored {
		t.Fatalf("the plant did not take: the answering listener stored no newer row of %s under the writing listener's write", r.s.id)
	}
	r.store.requireRewritten(t, r.s.id, r.before, "the writing listener's rewrite after "+cause)
	r.window.requireCounted(t, "the writing listener's rewrites after "+cause, 1)
	r.register(t, r.s, "the answering listener's heartbeat after "+cause, wantFullPath)
	// The newer row's filter as the listener writes it (sessionConsumerFilter): a GitHub
	// wildcard among its topics is followed as the filters of each kind but ci.
	want := bus.SessionConsumerFilters(sessionConsumerFilter(r.s.id, r.newer))
	if got := r.a.filters(t, r.s.id); !slices.Equal(got, want) {
		t.Errorf("after that heartbeat the consumer of %s filters on %v, want the newer row's %v", r.s.id, got, want)
	} else {
		item, _ := r.a.storeEvent(t, rewriteAdded)
		frame := r.standIn.receive(t, 1)[0]
		if frame.item.EventID != item.EventID || frame.item.Topic != rewriteAdded {
			t.Errorf("the session was handed %s on %s, want the message %s stored on %s", frame.item.EventID, frame.item.Topic, item.EventID, rewriteAdded)
		}
	}
	r.register(t, r.s, "the answering listener's heartbeat after that full registration", wantUnchangedPath)
}

// unansweredStep has the first pass of the writing listener's filter write meet a step that does
// not answer: once that pass has read the row, the answering listener stores the newer row, and the
// pass's update, built from the older row, lands with its answer lost - the row lands it through
// the listener's own consumer connection, and the listener's own call then fails unsent with the
// reconnect nats.go answers a request whose connection went (bus.ErrReconnecting). older is the
// older row's topics. The route that makes the write is served on the test goroutine, so the hook
// runs on it.
func (r *filterRewriteRow) unansweredStep(t *testing.T, older []string) {
	t.Helper()
	consumers := r.writer.deps.consumers.consumers
	var read atomic.Bool
	r.writer.hooks.afterStoredRowRead.set(func(string) {
		if !read.CompareAndSwap(false, true) {
			return
		}
		r.storeNewer(t, rewriteKept)
		if err := consumers.UpdateFilter(testwait.Context(t), r.s.id, sessionConsumerFilter(r.s.id, older)); err != nil {
			t.Errorf("land the older row's filter of %s: %v", r.s.id, err)
			return
		}
		consumers.SetInfoFault(func(consumer string) error {
			if consumer == r.s.consumer {
				return bus.ErrReconnecting
			}
			return nil
		})
	})
	t.Cleanup(func() {
		r.writer.hooks.afterStoredRowRead.set(nil)
		consumers.SetInfoFault(nil)
	})
}

// freezeAfterUpdate freezes both of the writing listener's proxies once the first pass's update
// has returned: the interest registry's, so the fence's read fails, and the main client's, so the
// rewrite's first attempt fails before its read reaches the server.
func (r *filterRewriteRow) freezeAfterUpdate(t *testing.T) {
	t.Helper()
	var updated atomic.Bool
	r.writer.hooks.afterFilterUpdate.set(func(string) {
		if updated.CompareAndSwap(false, true) {
			r.writer.interests.Freeze()
			r.writer.client.Freeze()
		}
	})
	t.Cleanup(func() { r.writer.hooks.afterFilterUpdate.set(nil) })
}

// restoreProxies restores both of the writing listener's proxies.
func (r *filterRewriteRow) restoreProxies() {
	r.writer.client.Restore()
	r.writer.interests.Restore()
}
