package main

import (
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	rewriteKept    = "notifications.team.rewrite-kept"
	rewriteDropped = "notifications.team.rewrite-dropped"
	rewriteAdded   = "notifications.team.rewrite-added"
)

var rewriteLeaving = contracts.GithubRepositoryPrefix("acme", "two") + ".>"

type filterRewriteRow struct {
	*causeCase
	writer  *rewriteRig
	s       *causeSession
	store   sessionStore
	standIn *sessionStandIn
	window  *rewriteWindow
	newer   []string
	before  storedEntry
	stored  bool
}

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

func (r *filterRewriteRow) awaitRewrites(t *testing.T) {
	t.Helper()
	r.writer.rewrites.await(testwait.Context(t))
	r.wire.syncConsumer(t, r.writer.deps.consumers.consumers)
}

func (r *filterRewriteRow) requireRestored(t *testing.T, cause string) {
	t.Helper()
	if !r.stored {
		t.Fatalf("the plant did not take: the answering listener stored no newer row of %s under the writing listener's write", r.s.id)
	}
	r.store.requireRewritten(t, r.s.id, r.before, "the writing listener's rewrite after "+cause)
	r.window.requireCounted(t, "the writing listener's rewrites after "+cause, 1)
	r.register(t, r.s, "the answering listener's heartbeat after "+cause, wantFullPath)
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

func (r *filterRewriteRow) restoreProxies() {
	r.writer.client.Restore()
	r.writer.interests.Restore()
}
