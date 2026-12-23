package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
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

func newFilterRewriteRow(t *testing.T, name string, topics ...string) *filterRewriteRow {
	t.Helper()
	c := newCauseCase(t, causeRigConfig{})
	writer := newRewriteRig(t, c.url, false, true)
	s := newCauseSession(t, "rewrite-"+name, topics...)
	c.keep(t, s)
	r := &filterRewriteRow{causeCase: c, writer: writer, s: s, store: openSessionStore(t, c.url), standIn: startSessionStandIn(t, c.url, s.id, answerDone)}
	testwait.Eventually(t, "the writing listener's copies to hold the entry and the interest row of "+s.id, func() bool {
		_, err := writer.harness.sessions.Get(s.id)
		_, cached := writer.harness.registry.Cached(s.id)
		return err == nil && cached
	})
	r.window = writer.window(t, s.id)
	return r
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

// The fence's read of the row fails after the write landed: the writing listener's interest
// registry is frozen once the unsubscribe's refollow has written the older row's filter, as
// TestAWriteThatLandedWhoseReadOfTheBucketFailsNamesTheSessionTheRevisionAndTheError builds it,
// with the registry on a connection of its own so the rewrite's connection stays up.
func rewriteRowReadFails(t *testing.T) {
	r := newFilterRewriteRow(t, "read-fails", rewriteKept, rewriteDropped)
	var read, updated atomic.Bool
	// The unsubscribe is served on the test goroutine, so these hooks run on it.
	r.writer.hooks.afterStoredRowRead.set(func(string) {
		if read.CompareAndSwap(false, true) {
			r.storeNewer(t, rewriteKept)
		}
	})
	r.writer.hooks.afterFilterUpdate.set(func(string) {
		if updated.CompareAndSwap(false, true) {
			r.writer.interests.Freeze()
		}
	})
	unjudged := r.writer.logCount(causeFilterUnjudged, r.s.id)
	r.writer.postOK(t, "/v1/interests/unsubscribe", unsubscribeBody(t, r.s.id, rewriteDropped))
	r.writer.hooks.afterStoredRowRead.set(nil)
	r.writer.hooks.afterFilterUpdate.set(nil)
	requireCauseLogged(t, r.writer.causeRig, r.s, causeFilterUnjudged, unjudged)
	r.writer.interests.Restore()
	r.awaitRewrites(t)
	r.requireRestored(t, "a filter write whose fence could not read the row again")
}

// The row moves under each of the fence's passes, the last time by the answering listener's newer
// row, so the write the fence ends on is the filter of the row that registration replaced.
func rewriteRowOutOfPasses(t *testing.T) {
	r := newFilterRewriteRow(t, "passes", rewriteKept)
	interests := openInterestBucket(t, r.url)
	var passes atomic.Int32
	// The filter write is made on the test goroutine, so this hook runs on it.
	r.writer.hooks.afterStoredRowRead.set(func(string) {
		switch pass := passes.Add(1); {
		case pass < filterFenceAttempts:
			if err := putStoredAgain(interests, r.s.id); err != nil {
				t.Errorf("move the interest row of %s under pass %d: %v", r.s.id, pass, err)
			}
		case pass == filterFenceAttempts:
			r.storeNewer(t, rewriteKept)
		}
	})
	exhausted := r.writer.logCount(fenceExhaustionLine, r.s.id)
	err := r.writer.deps.consumers.storedFilterWrite(testwait.Context(t), r.writer.harness.registry, r.s.id, filterAfterUnsubscribe)
	r.writer.hooks.afterStoredRowRead.set(nil)
	if !errors.Is(err, errFilterOlderRow) {
		t.Errorf("the filter write ended %v, want the older-row end of a row that moved past its passes", err)
	}
	requireCauseLogged(t, r.writer.causeRig, r.s, fenceExhaustionLine, exhausted)
	r.awaitRewrites(t)
	r.requireRestored(t, "a filter write whose row moved past the fence's passes")
}

// The session's lock is not free: an earlier filter write of the writing listener, built from the
// older row, holds it, and landed over the newer row's filter with its answer lost, so it judged
// nothing; the row lands that write through the listener's own consumer connection while it holds
// the lock as that write does. A filter write that then times out on the lock sends nothing of its
// own.
func rewriteRowLockNotFree(t *testing.T) {
	r := newFilterRewriteRow(t, "lock", rewriteKept)
	ctx := testwait.Context(t)
	delivery := r.writer.deps.consumers
	fake := clocktest.New(time.Now())
	delivery.clock = fake
	var unlock sync.Once
	held := delivery.locks.lock(r.s.id)
	t.Cleanup(func() { unlock.Do(held) })
	r.storeNewer(t, rewriteKept)
	if err := delivery.consumers.UpdateFilter(ctx, r.s.id, sessionConsumerFilter(r.s.id, []string{rewriteKept})); err != nil {
		t.Fatalf("land the earlier write's filter of the older row: %v", err)
	}
	refused := r.writer.logCount(lockNotFreeLine, r.s.id)
	done := make(chan error, 1)
	go func() {
		done <- delivery.storedFilterWrite(ctx, r.writer.harness.registry, r.s.id, filterAfterUnsubscribe)
	}()
	until := fake.Now().Add(sendRequestBound(sessionConsumerCallTimeout))
	fake.AwaitArmedAt(t, "the filter write's wait for the session's lock", until)
	fake.Set(until)
	if err := testwait.Receive(t, "the filter write's wait for the session's lock to end", done); err == nil {
		t.Errorf("the filter write of %s ended nil while the session's lock was held", r.s.id)
	}
	unlock.Do(held)
	requireCauseLogged(t, r.writer.causeRig, r.s, lockNotFreeLine, refused)
	r.awaitRewrites(t)
	r.requireRestored(t, "a filter write that found the session's lock taken")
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

// The unsubscribe's refollow whose step does not answer: the route answers 503.
func rewriteRowUnsubscribeUnanswered(t *testing.T) {
	r := newFilterRewriteRow(t, "unsubscribe-unanswered", rewriteKept, rewriteDropped)
	r.unansweredStep(t, []string{rewriteKept})
	recorder := r.writer.send(http.MethodPost, "/v1/interests/unsubscribe", unsubscribeBody(t, r.s.id, rewriteDropped), nil)
	r.writer.hooks.afterStoredRowRead.set(nil)
	r.writer.deps.consumers.consumers.SetInfoFault(nil)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("the plant did not take: the unsubscribe whose refollow did not answer was answered %d %s, want 503", recorder.Code, recorder.Body.String())
	}
	r.awaitRewrites(t)
	r.requireRestored(t, "an unsubscribe whose refollow did not answer")
}

// The administrative route's refollow whose step does not answer, after the route deleted the
// whole row: the route answers 503, and the older row is the one that holds no topic.
func rewriteRowAdminUnanswered(t *testing.T) {
	r := newFilterRewriteRow(t, "admin-unanswered", rewriteKept)
	r.unansweredStep(t, nil)
	recorder := r.writer.send(http.MethodDelete, "/v1/interests/"+r.s.id, "", nil)
	r.writer.hooks.afterStoredRowRead.set(nil)
	r.writer.deps.consumers.consumers.SetInfoFault(nil)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("the plant did not take: the administrative delete whose refollow did not answer was answered %d %s, want 503", recorder.Code, recorder.Body.String())
	}
	r.awaitRewrites(t)
	r.requireRestored(t, "an administrative delete whose refollow did not answer")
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

// The request that made the unconfirmed write is cancelled while the writing listener's bucket
// connection is frozen, and the connection is restored with the listener running: the rewrite
// lands after it, on the listener's own context.
func rewriteRowRequestCancelled(t *testing.T) {
	r := newFilterRewriteRow(t, "request", rewriteKept, rewriteDropped)
	var read atomic.Bool
	// The unsubscribe is served on the test goroutine, so this hook runs on it.
	r.writer.hooks.afterStoredRowRead.set(func(string) {
		if read.CompareAndSwap(false, true) {
			r.storeNewer(t, rewriteKept)
		}
	})
	r.freezeAfterUpdate(t)
	unjudged := r.writer.logCount(causeFilterUnjudged, r.s.id)
	requestCtx, cancel := context.WithCancel(testwait.Context(t))
	request := httptest.NewRequest(http.MethodPost, "/v1/interests/unsubscribe", strings.NewReader(unsubscribeBody(t, r.s.id, rewriteDropped))).WithContext(requestCtx)
	recorder := httptest.NewRecorder()
	r.writer.mux.ServeHTTP(recorder, request)
	cancel()
	r.writer.hooks.afterStoredRowRead.set(nil)
	if recorder.Code != http.StatusOK {
		t.Errorf("the unsubscribe was answered %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	requireCauseLogged(t, r.writer.causeRig, r.s, causeFilterUnjudged, unjudged)
	r.restoreProxies()
	r.awaitRewrites(t)
	r.requireRestored(t, "a filter write whose request was cancelled before its rewrite could land")
}

// The rewrite's first attempt fails while the request that asked for it is held open before it
// answers; the row restores both connections once that attempt's line is written, and the rewrite
// lands on a later attempt before the request is let go.
func rewriteRowRetry(t *testing.T) {
	r := newFilterRewriteRow(t, "retry", rewriteKept, rewriteDropped)
	rowRead, answer := newCausePause(t, ""), newCausePause(t, r.s.id)
	r.writer.hooks.afterStoredRowRead.set(rowRead.hold)
	t.Cleanup(func() { r.writer.hooks.afterStoredRowRead.set(nil) })
	r.freezeAfterUpdate(t)
	r.writer.deps.beforeUnsubscribeAnswer = answer.hold
	unjudged := r.writer.logCount(causeFilterUnjudged, r.s.id)
	call := sendAsync(r.writer.causeRig, http.MethodPost, "/v1/interests/unsubscribe", unsubscribeBody(t, r.s.id, rewriteDropped))
	if !rowRead.reachedBefore(t, "the refollow to read the row before its update", call.done) {
		t.Fatalf("the plant did not take: the unsubscribe of %s made no filter write", r.s.id)
	}
	r.storeNewer(t, rewriteKept)
	rowRead.release()
	if !answer.reachedBefore(t, "the unsubscribe to stand before it answers", call.done) {
		t.Fatalf("the unsubscribe of %s answered without its hold", r.s.id)
	}
	requireCauseLogged(t, r.writer.causeRig, r.s, causeFilterUnjudged, unjudged)
	idle := awaitInBackground(t, r.writer.rewrites)
	warned := func() int { return r.writer.warned(rewriteTriedAgainLine, r.s.id) }
	if !awaitWarnedOrIdle(t, "the rewrite's failed attempt to write its line", warned, 0, idle) {
		t.Errorf("no attempt of the writing listener's rewrite of %s failed with the line %q while its connections were frozen: its rewrites held nothing", r.s.id, rewriteTriedAgainLine)
	}
	r.restoreProxies()
	testwait.Receive(t, "the writing listener's rewrites to end once its connections are back", idle)
	answer.release()
	testwait.Receive(t, "the unsubscribe to answer", call.done)
	if call.recorder.Code != http.StatusOK {
		t.Errorf("the unsubscribe was answered %d %s, want 200", call.recorder.Code, call.recorder.Body.String())
	}
	r.wire.syncConsumer(t, r.writer.deps.consumers.consumers)
	r.requireRestored(t, "a rewrite whose first attempt failed")
}

// The ordered stop runs in-process on the writing listener's parts while its rewrite waits in its
// backoff, after the attempt that failed while both connections were frozen: the stop is begun, the
// connections are restored, and the rewrite lands before the main client's drain.
func rewriteRowOrderedStop(t *testing.T) {
	r := newFilterRewriteRow(t, "stop", rewriteKept, rewriteDropped)
	server := httptest.NewServer(r.writer.mux)
	t.Cleanup(server.Close)
	rowRead, answer := newCausePause(t, ""), newCausePause(t, r.s.id)
	r.writer.hooks.afterStoredRowRead.set(rowRead.hold)
	t.Cleanup(func() { r.writer.hooks.afterStoredRowRead.set(nil) })
	r.freezeAfterUpdate(t)
	r.writer.deps.beforeUnsubscribeAnswer = answer.hold
	unjudged := r.writer.logCount(causeFilterUnjudged, r.s.id)
	call := postThrough(server, "/v1/interests/unsubscribe", unsubscribeBody(t, r.s.id, rewriteDropped))
	if !rowRead.reachedBefore(t, "the refollow to read the row before its update", call.done) {
		t.Fatalf("the plant did not take: the unsubscribe of %s made no filter write", r.s.id)
	}
	r.storeNewer(t, rewriteKept)
	rowRead.release()
	if !answer.reachedBefore(t, "the unsubscribe to stand before it answers", call.done) {
		t.Fatalf("the unsubscribe of %s answered without its hold", r.s.id)
	}
	requireCauseLogged(t, r.writer.causeRig, r.s, causeFilterUnjudged, unjudged)
	idle := awaitInBackground(t, r.writer.rewrites)
	warned := func() int { return r.writer.warned(rewriteTriedAgainLine, r.s.id) }
	if !awaitWarnedOrIdle(t, "the rewrite's failed attempt to write its line", warned, 0, idle) {
		t.Errorf("no attempt of the writing listener's rewrite of %s failed with the line %q while its connections were frozen: its rewrites held nothing", r.s.id, rewriteTriedAgainLine)
	}
	// The unsubscribe makes no NATS call after its refollow, and the server's shutdown waits for it.
	answer.release()
	testwait.Receive(t, "the unsubscribe to answer", call.done)
	if call.err != nil || call.status != http.StatusOK {
		t.Errorf("the unsubscribe was answered %d (%v), want 200", call.status, call.err)
	}
	// No consumer call follows the refollow; fence it before the stop drains that connection.
	r.wire.syncConsumer(t, r.writer.deps.consumers.consumers)
	drained := make(chan struct{})
	r.writer.harness.client.AddDrainHook(func(context.Context) {
		defer close(drained)
		entry, err := r.store.kv.Get(r.s.id)
		if err != nil {
			t.Errorf("read the entry at the main client's drain: %v", err)
			return
		}
		if entry.Revision() <= r.before.revision {
			t.Errorf("the main client's drain began with %s still at revision %d: its pending rewrite had not finished", r.s.id, entry.Revision())
		}
	})
	stopped := make(chan struct{})
	failedBeforeStop := warned()
	meter := testwait.StartStallMeter(t)
	began := time.Now()
	go func() {
		defer close(stopped)
		stopListener(r.writer.harness.config.logger, r.writer.parts(server.Config), listenerLoops{receiver: &durableReceiver{}})
	}()
	// With the connection still frozen, a correct stop interrupts the backoff and makes a
	// further failed attempt before draining. A drain-first stop instead reaches the hook
	// above with the old revision. Restore only once one of those outcomes is observed.
	testwait.Until(t, "the stop to retry the pending rewrite or prematurely drain its client", func() (int, bool) {
		n := warned()
		if n > failedBeforeStop {
			return n, true
		}
		select {
		case <-drained:
			return n, true
		default:
			return n, false
		}
	})
	r.restoreProxies()
	testwait.EndsByItsDeadline(t, meter, "the writing listener's ordered stop", began, stopBudget, stopped)
	if n := r.writer.warned(rewriteStoppedLine, r.s.id); n != 0 {
		t.Errorf("the stop wrote %d lines %q for %s, want none: the rewrite was to land before the main client's drain", n, rewriteStoppedLine, r.s.id)
	}
	r.requireRestored(t, "a rewrite in its backoff when the ordered stop began")
}

// A pass of a key-value loop is still in flight when the ordered stop begins: the edge prune's
// refollow, on a context the stop's loops.stop cancels as main's kvLoopsCtx is, which the row holds
// once its update has returned until the stop waits for the key-value loops' passes
// (beforeKVLoopsWait). Its fence's read then fails on the ended context, and the rewrite it asks
// for lands before the main client's drain. Both listeners stand on one machine; the writing one
// admitted the session, and its repository answer names none of the session's GitHub repositories.
func rewriteRowLateProducer(t *testing.T) {
	url := testnats.URL(t)
	writer := newRewriteRig(t, url, false, true)
	edge := newEdgeRigServingOn(t, []string{"PRIV"}, writer.relayRig)
	edge.relays.clearOwned(nil)
	const kept = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	s := newCauseSession(t, "rewrite-late", kept, rewriteLeaving)
	token := edge.personToken(s.id, "PRIV")
	if response := edge.call(t, http.MethodPost, token, "/v1/interests/subscribe", s.encoded(t, s.body)); response.Code != http.StatusOK {
		t.Fatalf("admit the session on the edge listener: %d %s", response.Code, response.Body.String())
	}
	s.caller = &ciphertoken.Caller{Session: s.id, Person: "outside@example.com", ProjectScope: ciphertoken.ProjectScopePerson, Projects: []string{"PRIV"}}
	c := newCauseCaseOn(t, url, causeRigConfig{})
	c.keep(t, s)
	r := &filterRewriteRow{causeCase: c, writer: writer, s: s, store: openSessionStore(t, url), standIn: startSessionStandIn(t, url, s.id, answerDone)}
	r.window = writer.window(t, s.id)
	// Complete the reader's initial pass, then read the answer that drops acme/two. Its next
	// prune is the in-flight pass controlled below, not the reader's refresh loop.
	edge.tick(t)
	edge.repositories.answer("PRIV", "acme/pub")
	edge.tick(t)
	testwait.Eventually(t, "the edge's interest copy to hold the admitted session", func() bool {
		_, found := writer.harness.registry.Cached(s.id)
		return found
	})
	server := httptest.NewServer(r.writer.mux)
	t.Cleanup(server.Close)
	rowRead, updated := newCausePause(t, ""), newCausePause(t, "")
	r.writer.hooks.afterStoredRowRead.set(rowRead.hold)
	r.writer.hooks.afterFilterUpdate.set(updated.hold)
	t.Cleanup(func() {
		r.writer.hooks.afterStoredRowRead.set(nil)
		r.writer.hooks.afterFilterUpdate.set(nil)
	})
	unjudged := r.writer.logCount(causeFilterUnjudged, r.s.id)
	passCtx, cancelPass := context.WithCancel(context.Background())
	t.Cleanup(cancelPass)
	passDone := make(chan struct{})
	go func() {
		defer close(passDone)
		pruneEdgeInterests(passCtx, r.writer.deps, "test-machine")
	}()
	if !rowRead.reachedBefore(t, "the prune's refollow to read the row before its update", passDone) {
		t.Fatalf("the plant did not take: the edge prune made no filter write of %s", r.s.id)
	}
	r.storeNewer(t, kept, rewriteLeaving)
	rowRead.release()
	if !updated.reachedBefore(t, "the prune's refollow to stand once its update returned", passDone) {
		t.Fatalf("the prune's refollow of %s ended without its hold", r.s.id)
	}
	// The update returned before this hold. Fence it while B's consumer connection is still open.
	r.wire.syncConsumer(t, r.writer.deps.consumers.consumers)
	waits := make(chan struct{})
	var waiting sync.Once
	loops := listenerLoops{
		stop:              cancelPass,
		receiver:          &durableReceiver{},
		kvLoopsDone:       []<-chan struct{}{passDone},
		beforeKVLoopsWait: func() { waiting.Do(func() { close(waits) }) },
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stopListener(r.writer.harness.config.logger, r.writer.parts(server.Config), loops)
	}()
	testwait.Receive(t, "the ordered stop to wait for the key-value loops' passes", waits)
	updated.release()
	testwait.Receive(t, "the writing listener's ordered stop to return", stopped)
	requireCauseLogged(t, r.writer.causeRig, r.s, causeFilterUnjudged, unjudged)
	r.requireRestored(t, "a key-value loop's filter write that ended unconfirmed while the ordered stop waited for it")
}
