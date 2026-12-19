//go:build testhooks

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rewritesRig is a sessionRewrites over a session registry of its own: its waits on a fake clock
// the row moves, each compare-and-swap of its session handle seen by sends and counted on its own
// envoy_session_consumer_repair_rewrites_total, and its lines in the harness's log. raw is the
// session bucket on the same connection, past the handle's wrapper.
type rewritesRig struct {
	harness  listenerDeliveryHarness
	clock    *clocktest.Fake
	sends    *bucketWriteProbe
	met      *metrics.Registry
	raw      natsgo.KeyValue
	rewrites *sessionRewrites
}

func newRewritesRig(t *testing.T) *rewritesRig {
	t.Helper()
	return newRewritesRigOn(t, setupPublishTestClient(t))
}

func newRewritesRigOn(t *testing.T, client *bus.Client) *rewritesRig {
	t.Helper()
	r := &rewritesRig{clock: clocktest.New(time.Now()), sends: &bucketWriteProbe{}, met: metrics.New()}
	r.harness = newListenerDeliveryHarnessOn(t, client, session.WithSessionBucketWrap(r.sends.wrap))
	raw, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	r.raw = raw
	r.rewrites = newSessionRewrites(r.harness.sessions, r.clock, newProductionCheckCounters(r.met).SessionConsumerRepairRewrites, r.harness.config.logger)
	t.Cleanup(func() {
		r.rewrites.stopping()
		r.rewrites.close()
		r.rewrites.await(testwait.Context(t))
	})
	return r
}

// session names a session of the row's.
func (r *rewritesRig) session(name string) string { return "ses_rewrites_" + name + "_" + id.New() }

// entry writes a writer's entry of sessionID through the raw handle - its registration time an hour
// before the fake's moment and a key this build does not know beside its own - and answers it as
// the bucket holds it.
func (r *rewritesRig) entry(t *testing.T, sessionID string) storedEntry {
	t.Helper()
	value := fmt.Appendf(nil, `{"session_id":%q,"machine_id":"test-machine","updated_at":%d,"projects":null,"rewrite_row_unknown":{"kept":true}}`,
		sessionID, r.clock.Now().Add(-time.Hour).UnixMilli())
	revision, err := r.raw.Put(sessionID, value)
	if err != nil {
		t.Fatalf("write the entry of %s: %v", sessionID, err)
	}
	return storedEntry{revision: revision, value: value}
}

func (r *rewritesRig) stored(t *testing.T, sessionID string) storedEntry {
	t.Helper()
	entry, err := r.raw.Get(sessionID)
	if err != nil {
		t.Fatalf("read the entry of %s: %v", sessionID, err)
	}
	return storedEntry{revision: entry.Revision(), value: slices.Clone(entry.Value())}
}

func (r *rewritesRig) window(t *testing.T, keys ...string) *rewriteWindow {
	t.Helper()
	return newRewriteWindow(t, r.sends, r.met, keys...)
}

func (r *rewritesRig) warned(line, sessionID string) int {
	return len(edgeSessionLogLines(r.harness.logs.String(), "WARN", line, sessionID))
}

// requireLanded fails the row unless the entry of sessionID holds before's bytes at a revision
// written since.
func (r *rewritesRig) requireLanded(t *testing.T, sessionID string, before storedEntry, what string) {
	t.Helper()
	after := r.stored(t, sessionID)
	if after.revision <= before.revision {
		t.Errorf("%s: the entry of %s stands at revision %d, where it stood before: no rewrite landed", what, sessionID, after.revision)
	}
	if !bytes.Equal(after.value, before.value) {
		t.Errorf("%s: the entry of %s changed from %s to %s, want its bytes, its registration time and its unknown key kept", what, sessionID, before.value, after.value)
	}
}

// A failed leader read sends no compare-and-swap. Causes that arrive during its backoff are all
// covered by the first write once the connection returns.
func rewritesRowBeforeFirstSend(t *testing.T) {
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	client := relayRigClient(t, proxy.URL(), bus.WithBucketReadTimeout(rewriteReadBound))
	r := newRewritesRigOn(t, client)
	sessionID := r.session("before-first-send")
	before := r.entry(t, sessionID)
	w := r.window(t, sessionID)
	proxy.Freeze()
	r.rewrites.ask(sessionID)
	idle := awaitInBackground(t, r.rewrites)
	if !armedOrIdle(t, "the retry after a leader read that sent no write", r.clock, r.clock.Now().Add(time.Second), 1, idle) {
		t.Errorf("the rewrite of %s armed no retry after its leader read failed", sessionID)
	}
	if sent, outcomes := w.sent(); sent != 0 {
		t.Errorf("the frozen leader read sent %d compare-and-swaps (%v), want none", sent, outcomes)
	}
	r.rewrites.ask(sessionID)
	r.rewrites.ask(sessionID)
	proxy.Restore()
	r.clock.Advance(time.Second)
	testwait.Receive(t, "the folded causes to finish their first write", idle)
	sent, outcomes := w.sent()
	requireOutcomes(t, "causes before the first send", sent, outcomes, map[string]int{"answered": 1})
	w.requireCounted(t, "causes before the first send", 1)
	r.requireLanded(t, sessionID, before, "causes before the first send")
}

// A cause that comes while a write is in flight queues one more write, and two such causes queue
// one between them: the first compare-and-swap is held before it is sent while they come.
func rewritesRowInFlight(t *testing.T) {
	r := newRewritesRig(t)
	sessionID := r.session("in-flight")
	before := r.entry(t, sessionID)
	w := r.window(t, sessionID)
	inFlight := newCausePause(t, sessionID)
	var first atomic.Bool
	r.sends.beforeUpdate = func(key string) {
		if key == sessionID && first.CompareAndSwap(false, true) {
			inFlight.hold(key)
		}
	}
	r.rewrites.ask(sessionID)
	idle := awaitInBackground(t, r.rewrites)
	if inFlight.reachedBefore(t, "the rewrite's first compare-and-swap to stand before it is sent", idle) {
		r.rewrites.ask(sessionID)
		r.rewrites.ask(sessionID)
		inFlight.release()
	} else {
		t.Errorf("the rewrites sent no compare-and-swap of %s for the cause asked", sessionID)
	}
	testwait.Receive(t, "await to return once the rewrites of "+sessionID+" have landed", idle)
	sent, outcomes := w.sent()
	requireOutcomes(t, "a rewrite with two causes during its write", sent, outcomes, map[string]int{"answered": 2})
	w.requireCounted(t, "a rewrite with two causes during its write", 2)
	r.requireLanded(t, sessionID, before, "a rewrite with two causes during its write")
}

// Causes that come while a rewrite waits to try again, after a refused write, fold into the one
// write its retry sends.
func rewritesRowFoldPending(t *testing.T) {
	r := newRewritesRig(t)
	sessionID := r.session("fold")
	before := r.entry(t, sessionID)
	w := r.window(t, sessionID)
	var first atomic.Bool
	r.sends.beforeUpdate = func(key string) {
		if key == sessionID && first.CompareAndSwap(false, true) {
			if err := putStoredAgain(r.raw, sessionID); err != nil {
				t.Errorf("move the entry of %s under the first compare-and-swap: %v", sessionID, err)
			}
		}
	}
	start := r.clock.Now()
	r.rewrites.ask(sessionID)
	idle := awaitInBackground(t, r.rewrites)
	if armedOrIdle(t, "the retry a second after the refused write", r.clock, start.Add(time.Second), 1, idle) {
		r.rewrites.ask(sessionID)
		r.rewrites.ask(sessionID)
		r.clock.Set(start.Add(time.Second))
	} else {
		t.Errorf("the rewrite of %s armed no retry a second after its refused write", sessionID)
	}
	testwait.Receive(t, "await to return once the rewrite of "+sessionID+" has landed", idle)
	sent, outcomes := w.sent()
	requireOutcomes(t, "a rewrite with two causes while it waited to try again", sent, outcomes, map[string]int{"refused": 1, "answered": 1})
	w.requireCounted(t, "a rewrite with two causes while it waited to try again", 2)
	r.requireLanded(t, sessionID, before, "a rewrite with two causes while it waited to try again")
}

// A refused write, one whose answer was lost after it landed, and a refused write again are each
// tried again, after 1, 2 and 4 seconds, and the fourth lands; each failed attempt writes its line
// naming the session, and none is sent before its time. Once it has landed, the next cause of the
// session sends a write of its own.
func rewritesRowBackoff(t *testing.T) {
	r := newRewritesRig(t)
	sessionID := r.session("backoff")
	before := r.entry(t, sessionID)
	w := r.window(t, sessionID)
	var attempts atomic.Int32
	r.sends.beforeUpdate = func(key string) {
		if key != sessionID {
			return
		}
		switch attempts.Add(1) {
		case 1, 3:
			if err := putStoredAgain(r.raw, sessionID); err != nil {
				t.Errorf("move the entry of %s under a compare-and-swap: %v", sessionID, err)
			}
		}
	}
	r.sends.answer = func(write observedBucketWrite) error {
		if write.kind == "Update" && write.key == sessionID && attempts.Load() == 2 {
			return natsgo.ErrTimeout
		}
		return nil
	}
	r.rewrites.ask(sessionID)
	idle := awaitInBackground(t, r.rewrites)
	for failed, wait := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		at := r.clock.Now().Add(wait)
		if !armedOrIdle(t, fmt.Sprintf("the retry %s after failed attempt %d", wait, failed+1), r.clock, at, 1, idle) {
			t.Errorf("the rewrite of %s armed no retry %s after failed attempt %d", sessionID, wait, failed+1)
			break
		}
		if sent, outcomes := w.sent(); sent != failed+1 {
			t.Errorf("before its retry %s on, the rewrite of %s had sent %d compare-and-swaps (%v), want %d", wait, sessionID, sent, outcomes, failed+1)
		}
		r.clock.Set(at)
	}
	testwait.Receive(t, "await to return once the rewrite of "+sessionID+" has landed", idle)
	sent, outcomes := w.sent()
	requireOutcomes(t, "a rewrite tried again after 1, 2 and 4 seconds", sent, outcomes, map[string]int{"refused": 2, "lost": 1, "answered": 1})
	w.requireCounted(t, "a rewrite tried again after 1, 2 and 4 seconds", 4)
	if n := r.warned(rewriteTriedAgainLine, sessionID); n != 3 {
		t.Errorf("the rewrite of %s wrote %d lines %q naming it, want 3, one for each failed attempt", sessionID, n, rewriteTriedAgainLine)
	}
	r.requireLanded(t, sessionID, before, "a rewrite tried again after 1, 2 and 4 seconds")

	landed := r.stored(t, sessionID)
	next := r.window(t, sessionID)
	r.rewrites.ask(sessionID)
	r.rewrites.await(testwait.Context(t))
	sent, outcomes = next.sent()
	requireOutcomes(t, "a cause after the rewrite landed", sent, outcomes, map[string]int{"answered": 1})
	r.requireLanded(t, sessionID, landed, "a cause after the rewrite landed")
}

// An entry that is gone - a key with no message, and a key whose last message is a delete marker -
// ends the rewrite with no write and no line of a failed attempt. Once the entry stands, the next
// cause of the session sends a write of its own.
func rewritesRowGone(t *testing.T) {
	r := newRewritesRig(t)
	never, deleted := r.session("never"), r.session("deleted")
	r.entry(t, deleted)
	if err := r.raw.Delete(deleted); err != nil {
		t.Fatalf("delete the entry of %s: %v", deleted, err)
	}
	w := r.window(t, never, deleted)
	r.rewrites.ask(never)
	r.rewrites.ask(deleted)
	r.rewrites.await(testwait.Context(t))
	sent, outcomes := w.sent()
	requireOutcomes(t, "rewrites of entries that are gone", sent, outcomes, map[string]int{})
	w.requireCounted(t, "rewrites of entries that are gone", 0)
	for _, sessionID := range []string{never, deleted} {
		if n := r.warned(rewriteTriedAgainLine, sessionID); n != 0 {
			t.Errorf("the rewrite of %s, whose entry is gone, wrote %d lines %q", sessionID, n, rewriteTriedAgainLine)
		}
	}

	before := r.entry(t, never)
	next := r.window(t, never)
	r.rewrites.ask(never)
	r.rewrites.await(testwait.Context(t))
	sent, outcomes = next.sent()
	requireOutcomes(t, "a cause once the entry stands", sent, outcomes, map[string]int{"answered": 1})
	next.requireCounted(t, "a cause once the entry stands", 1)
	r.requireLanded(t, never, before, "a cause once the entry stands")
}

// stopping cuts the waits of two rewrites short and tries each at once, with the fake clock never
// moved: one lands, and the other, refused twice more, is tried again each time with no wait. A
// cause after stopping and before close is taken.
func rewritesRowStopping(t *testing.T) {
	r := newRewritesRig(t)
	first, second := r.session("stopping-first"), r.session("stopping-second")
	firstBefore, secondBefore := r.entry(t, first), r.entry(t, second)
	w := r.window(t, first, second)
	var firstAttempts, secondAttempts atomic.Int32
	r.sends.beforeUpdate = func(key string) {
		refuse := key == first && firstAttempts.Add(1) == 1 || key == second && secondAttempts.Add(1) <= 3
		if refuse {
			if err := putStoredAgain(r.raw, key); err != nil {
				t.Errorf("move the entry of %s under a compare-and-swap: %v", key, err)
			}
		}
	}
	start := r.clock.Now()
	r.rewrites.ask(first)
	r.rewrites.ask(second)
	idle := awaitInBackground(t, r.rewrites)
	if !armedOrIdle(t, "both rewrites' retries a second after their refused writes", r.clock, start.Add(time.Second), 2, idle) {
		t.Errorf("the rewrites of %s and %s did not both wait to try again after their refused writes", first, second)
	}
	r.rewrites.stopping()
	testwait.Receive(t, "await to return once both rewrites have landed with the fake clock unmoved", idle)
	sent, outcomes := w.sent(first)
	requireOutcomes(t, "the rewrite of the first session", sent, outcomes, map[string]int{"refused": 1, "answered": 1})
	sent, outcomes = w.sent(second)
	requireOutcomes(t, "the rewrite of the second session", sent, outcomes, map[string]int{"refused": 3, "answered": 1})
	w.requireCounted(t, "the rewrites stopping cut short", 6)
	if armed := r.clock.Armed(); len(armed) != 0 {
		t.Errorf("waits armed on the rewrites' clock once stopping had them all land: %v", armed)
	}
	r.requireLanded(t, first, firstBefore, "the rewrite of the first session")
	r.requireLanded(t, second, secondBefore, "the rewrite of the second session")

	third := r.session("stopping-third")
	thirdBefore := r.entry(t, third)
	next := r.window(t, third)
	r.rewrites.ask(third)
	r.rewrites.await(testwait.Context(t))
	sent, outcomes = next.sent()
	requireOutcomes(t, "a cause after stopping and before close", sent, outcomes, map[string]int{"answered": 1})
	next.requireCounted(t, "a cause after stopping and before close", 1)
	r.requireLanded(t, third, thirdBefore, "a cause after stopping and before close")
}

// await ends at its bound while a rewrite keeps failing, writing the stop's line for it; a cause
// that comes while await waits, before close, is taken and lands; and a cause after close is turned
// away with the stop's line and sends nothing.
func rewritesRowAwaitAndClose(t *testing.T) {
	r := newRewritesRig(t)
	failing, otherFailing, taken, late := r.session("failing"), r.session("other-failing"), r.session("taken"), r.session("late")
	r.entry(t, failing)
	r.entry(t, otherFailing)
	r.sends.beforeSend = func(kind, key string) error {
		if kind == "Update" && (key == failing || key == otherFailing) {
			return errors.New("a compare-and-swap the row fails before it reaches the server")
		}
		return nil
	}
	w := r.window(t, failing, otherFailing, taken, late)
	r.rewrites.ask(failing)
	r.rewrites.ask(otherFailing)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	awaited := make(chan struct{})
	go func() {
		defer close(awaited)
		r.rewrites.await(ctx)
	}()
	failed := func() int { return r.warned(rewriteTriedAgainLine, failing) }
	if !awaitWarnedOrIdle(t, "the failing rewrite's first failed attempt", failed, 0, awaited) {
		t.Errorf("the rewrite of %s, whose every write fails, wrote no line %q while await waited", failing, rewriteTriedAgainLine)
	}
	otherFailed := func() int { return r.warned(rewriteTriedAgainLine, otherFailing) }
	if !awaitWarnedOrIdle(t, "the other failing rewrite's first failed attempt", otherFailed, 0, awaited) {
		t.Errorf("the rewrite of %s wrote no failed-attempt warning while await waited", otherFailing)
	}
	takenBefore := r.entry(t, taken)
	r.rewrites.ask(taken)
	landed := func() bool {
		_, outcomes := w.sent(taken)
		return outcomes["answered"] > 0
	}
	testwait.Until(t, "the cause asked while await waits to land, or await to return", func() (string, bool) {
		if landed() {
			return "landed", true
		}
		select {
		case <-awaited:
			return "await returned", true
		default:
		}
		return "neither", false
	})
	r.rewrites.close()
	r.entry(t, late)
	r.rewrites.ask(late)
	cancel()
	testwait.Receive(t, "await to return at its bound", awaited)

	sent, outcomes := w.sent(taken)
	requireOutcomes(t, "the cause asked while await waited", sent, outcomes, map[string]int{"answered": 1})
	r.requireLanded(t, taken, takenBefore, "the cause asked while await waited")
	if sent, _ := w.sent(failing); sent == 0 {
		t.Errorf("the rewrite of %s sent no compare-and-swap", failing)
	}
	if sent, outcomes := w.sent(late); sent != 0 {
		t.Errorf("the cause of %s asked after close sent %d compare-and-swaps (%v), want none", late, sent, outcomes)
	}
	w.requireCounted(t, "the rewrites await and close ended", 3)
	for _, want := range []struct {
		sessionID string
		lines     int
	}{{failing, 1}, {otherFailing, 1}, {taken, 0}, {late, 1}} {
		if n := r.warned(rewriteStoppedLine, want.sessionID); n != want.lines {
			t.Errorf("the rewrites wrote %d lines %q naming %s, want %d", n, rewriteStoppedLine, want.sessionID, want.lines)
		}
	}
}
