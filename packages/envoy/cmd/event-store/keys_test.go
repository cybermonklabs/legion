//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// These tests drive the writer over the fake replicas through recreations of the stream, the keys
// it no longer carries, the marks' TTL and several writer processes.

const (
	// keysSubject is a subject the writer captures.
	keysSubject = "notifications.legion.p.state"
	// keysRecreated is the reason of setup's "Another key" gap.
	keysRecreated = "stream recreated; count unknown"
	// keysStepLimit bounds the steps a test drives while it waits for the writer to get somewhere.
	keysStepLimit = 40
	// keysTTL is the marks' TTL the TTL tests shorten to; the merge applies it in whole seconds.
	keysTTL = 4 * time.Second
)

// keysKey is the stream key of the notification stream under id.
func keysKey(id string) string { return bus.Stream + "@" + id }

// keysTiming is the writer's timing with every wait the fakes would make long cut short.
func keysTiming() timing {
	tm := defaultTiming()
	tm.quorumTimeout = 100 * time.Millisecond
	tm.roundPace = 20 * time.Millisecond
	tm.setupRetry = 20 * time.Millisecond
	tm.catchUpRetry = 20 * time.Millisecond
	tm.tailPace = 20 * time.Millisecond
	return tm
}

// keysBus is a test's notification stream, in a NATS account no other test uses.
type keysBus struct {
	t   *testing.T
	url string
	js  nats.JetStreamContext
}

func newKeysBus(t *testing.T, id string) *keysBus {
	t.Helper()
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, id)
	return &keysBus{t: t, url: url, js: js}
}

// recreate deletes the stream and creates it again under id: a new key, sequences from 1.
func (b *keysBus) recreate(id string) {
	b.t.Helper()
	if err := b.js.DeleteStream(streamName); err != nil {
		b.t.Fatal(err)
	}
	notificationStream(b.t, b.js, id)
}

// keysMessage is a message a test published: its payload and its sequence in the stream.
type keysMessage struct {
	raw string
	seq uint64
}

// publish publishes prefix-first to prefix-last on a captured subject.
func (b *keysBus) publish(prefix string, first, last int) []keysMessage {
	b.t.Helper()
	var msgs []keysMessage
	for i := first; i <= last; i++ {
		raw := prefix + "-" + strconv.Itoa(i)
		ack, err := b.js.Publish(keysSubject, []byte(raw))
		if err != nil {
			b.t.Fatal(err)
		}
		msgs = append(msgs, keysMessage{raw: raw, seq: ack.Sequence})
	}
	return msgs
}

// writer is a new writer process over the replicas, in that order.
func (b *keysBus) writer(tm timing, replicas ...*fakeReplica) *writer {
	b.t.Helper()
	return stepWriter(b.t, b.js, b.url, tm, replicas...)
}

// keysLoop drives a writer's loop of p one step at a time, as roundLoop does: setup when none ran
// yet or the last step failed, then one step. The tail's loop does not run, so what the test
// reads after a step is what p's loop did.
type keysLoop struct {
	t     *testing.T
	w     *writer
	ready bool
}

func (l *keysLoop) step() error {
	ctx := context.Background()
	if !l.ready {
		if err := l.w.setup(ctx); err != nil {
			return fmt.Errorf("setup: %w", err)
		}
		l.ready = true
	}
	if _, err := l.w.step(ctx); err != nil {
		l.ready = false
		return err
	}
	return nil
}

// until steps until done holds, and fails the test when keysStepLimit steps do not get there.
func (l *keysLoop) until(what string, done func() bool) {
	l.t.Helper()
	for range keysStepLimit {
		if err := l.step(); err != nil {
			l.t.Logf("while waiting for %s: %v", what, err)
		}
		if done() {
			return
		}
	}
	l.t.Fatalf("%s: not reached in %d steps", what, keysStepLimit)
}

// idle steps an idle key until the writer appended n more marks at p than it had, each the
// idle mark of step 2.7.
func (l *keysLoop) idle(r *fakeReplica, n int) {
	l.t.Helper()
	count := func() int {
		v := l.w.view()
		return len(slices.DeleteFunc(keysMarksOf(r, v.key), func(m fakeMark) bool { return m.Writer != l.w.id || m.Through != v.p }))
	}
	want := count() + n
	for range keysStepLimit {
		time.Sleep(2 * l.w.timing.idleMark)
		if err := l.step(); err != nil {
			l.t.Fatalf("an idle step: %v", err)
		}
		if count() >= want {
			return
		}
	}
	l.t.Fatalf("%d idle marks not appended in %d steps", n, keysStepLimit)
}

// keysServe runs the writer's loops, as the command does, until the returned stop.
func keysServe(t *testing.T, w *writer) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = w.serve(ctx)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(stop)
	return stop
}

// keysUnheld is the payload of each of msgs that r's events.bus FINAL does not hold.
func keysUnheld(r *fakeReplica, msgs []keysMessage) []string {
	held := r.raws()
	var unheld []string
	for _, m := range msgs {
		if held[m.raw] == 0 {
			unheld = append(unheld, m.raw)
		}
	}
	return unheld
}

// keysLacking is the payload of each of msgs, published under key, that r holds neither in
// events.bus FINAL nor inside a gap row of key.
func keysLacking(r *fakeReplica, key string, msgs []keysMessage) []string {
	held, gaps := r.raws(), keysGapsOf(r, key)
	var lacking []string
	for _, m := range msgs {
		inGap := slices.ContainsFunc(gaps, func(g fakeGap) bool { return g.First <= m.seq && m.seq <= g.Last })
		if held[m.raw] == 0 && !inGap {
			lacking = append(lacking, m.raw)
		}
	}
	return lacking
}

// keysGapsOf is r's events.gaps FINAL rows of key.
func keysGapsOf(r *fakeReplica, key string) []fakeGap {
	return slices.DeleteFunc(r.gapsFinal(), func(g fakeGap) bool { return g.Stream != key })
}

// keysMarksOf is r's events.writer_marks FINAL rows of key.
func keysMarksOf(r *fakeReplica, key string) []fakeMark {
	return slices.DeleteFunc(r.marksFinal(), func(m fakeMark) bool { return m.Stream != key })
}

// keysNewest is the mark of marks with the latest at.
func keysNewest(t *testing.T, marks []fakeMark) fakeMark {
	t.Helper()
	if len(marks) == 0 {
		t.Fatal("no mark to take the newest of")
	}
	return slices.MaxFunc(marks, func(a, b fakeMark) int { return a.At.Compare(b.At) })
}

// keysBatchInserts parts the inserts into events.bus of rows rows into those with quorum and
// those without.
func keysBatchInserts(c *fakeCluster, rows int) (quorum, plain []fakeInsert) {
	for _, insert := range c.inserts(fakeBus) {
		switch {
		case insert.Rows != rows:
		case insert.Quorum > 0:
			quorum = append(quorum, insert)
		default:
			plain = append(plain, insert)
		}
	}
	return quorum, plain
}

// keysPlainOnEach reports whether plain holds one stored insert on each of the replicas named.
func keysPlainOnEach(plain []fakeInsert, replicas ...string) bool {
	var on []string
	for _, insert := range plain {
		if insert.Code == 0 && insert.Stored {
			on = append(on, insert.Replica)
		}
	}
	slices.Sort(on)
	return slices.Equal(on, slices.Sorted(slices.Values(replicas)))
}

// A recreation while the second replica lags on events.bus, or on every table: the rows the
// writer read while the quorum failed reach the second itself, and the messages it saw and never
// read are inside the old key's gap there, so after the move to the second nothing is lacking.
// With nothing lagging, the old key's gap alone covers what was seen and not read.
func TestARecreationWhileTheSecondLagsLeavesTheOldKeysMessagesOnIt(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name string
		lags bool
		// stopped are the tables whose fetches the second stops, every table when none.
		stopped []string
	}{
		{name: "bus", lags: true, stopped: []string{fakeBus}},
		{name: "all", lags: true},
		{name: "none"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			b := newKeysBus(t, "one")
			cluster := newFakeCluster(t)
			first, second := cluster.replica("first"), cluster.replica("second")
			loop := &keysLoop{t: t, w: b.writer(keysTiming(), first, second)}
			oldKey := keysKey("one")

			old := b.publish("old", 1, 5)
			loop.until("old-1..5 marked", func() bool { return loop.w.view().p == 5 })
			if mode.lags {
				second.stopFetches(mode.stopped...)
			}
			// More than one batch: the round reads one batch and sees the rest.
			old = append(old, b.publish("old", 6, 300)...)
			if err := loop.step(); err != nil {
				t.Fatalf("the round over old-6..300: %v", err)
			}
			if seen := loop.w.view().seen[oldKey].seq; seen != 300 {
				t.Fatalf("the round over old-6..300 holds seen %d, want 300", seen)
			}
			quorum, plain := keysBatchInserts(cluster, fetchBatch)
			if len(quorum) != 1 || quorum[0].Replica != "first" {
				t.Fatalf("the round over old-6..300 made quorum inserts of a batch %+v, want one, on first", quorum)
			}
			want := 0
			if mode.lags {
				want = 319
			}
			if quorum[0].Code != want {
				t.Fatalf("the batch's quorum insert answered %d, want %d", quorum[0].Code, want)
			}

			b.recreate("two")
			newKey := keysKey("two")
			fresh := b.publish("new", 1, 3)
			loop.until("new-1..3 read", func() bool { v := loop.w.view(); return v.key == newKey && v.seen[newKey].seq == 3 })
			first.down()
			fresh = append(fresh, b.publish("new", 4, 6)...)
			loop.until("new-4..6 read after the move", func() bool { return loop.w.view().seen[newKey].seq == 6 })

			if lacking := keysLacking(second, oldKey, old); len(lacking) > 0 {
				t.Errorf("the second holds neither these old messages nor a gap of %s over them: %v; its gaps: %+v", oldKey, lacking, second.gapsFinal())
			}
			switch {
			case mode.lags && !keysPlainOnEach(plain, "first", "second"):
				t.Errorf("the batch that missed its quorum went in plain inserts %+v, want one stored on each replica", plain)
			case !mode.lags && len(plain) != 0:
				t.Errorf("the batch that landed went in plain inserts %+v too, want none", plain)
			}
			if unheld := keysUnheld(second, old[5:5+fetchBatch]); len(unheld) > 0 {
				t.Errorf("the second does not hold these rows the writer read while it answered: %v", unheld)
			}
			if unheld := keysUnheld(second, fresh); len(unheld) > 0 {
				t.Errorf("the second does not hold the new key's messages: %v", unheld)
			}
		})
	}
}

// Two recreations while the second replica is frozen on every table: each key's messages the
// writer read are on the second itself, the ones it saw and never read are inside that key's gap
// there, and the third key's messages are read and stored on the second after the move.
func TestTwoRecreationsWhileTheSecondIsFrozenLeaveEachKeysMessagesOnIt(t *testing.T) {
	t.Parallel()
	b := newKeysBus(t, "one")
	cluster := newFakeCluster(t)
	first, second := cluster.replica("first"), cluster.replica("second")
	loop := &keysLoop{t: t, w: b.writer(keysTiming(), first, second)}
	keyOne, keyTwo := keysKey("one"), keysKey("two")

	one := b.publish("one", 1, 2)
	loop.until("one-1..2 marked", func() bool { return loop.w.view().p == 2 })
	second.stopFetches()
	one = append(one, b.publish("one", 3, 5)...)
	if err := loop.step(); err != nil {
		t.Fatalf("the round over one-3..5: %v", err)
	}

	b.recreate("two")
	two := b.publish("two", 1, 300)
	if err := loop.step(); !errors.Is(err, errNewStream) {
		t.Fatalf("the round after the first recreation = %v, want %v", err, errNewStream)
	}
	if err := loop.step(); err != nil {
		t.Fatalf("setup and the first round of the second key: %v", err)
	}
	if v := loop.w.view(); v.key != keyTwo || v.seen[keyTwo].seq != 300 {
		t.Fatalf("after the second key's first round the writer holds key %s, seen %d; want %s, seen 300", v.key, v.seen[keyTwo].seq, keyTwo)
	}
	quorum, plain := keysBatchInserts(cluster, fetchBatch)
	if len(quorum) != 1 {
		t.Fatalf("the round over two-1..300 made quorum inserts of a batch %+v, want one", quorum)
	}

	b.recreate("three")
	keyThree := keysKey("three")
	three := b.publish("three", 1, 5)
	loop.until("three-1..5 read", func() bool { v := loop.w.view(); return v.key == keyThree && v.seen[keyThree].seq == 5 })
	first.down()
	three = append(three, b.publish("three", 6, 8)...)
	loop.until("three-6..8 read after the move", func() bool { return loop.w.view().seen[keyThree].seq == 8 })

	for _, key := range []struct {
		key  string
		msgs []keysMessage
	}{{keyOne, one}, {keyTwo, two}} {
		if lacking := keysLacking(second, key.key, key.msgs); len(lacking) > 0 {
			t.Errorf("the second holds neither these messages of %s nor a gap of that key over them: %v; its gaps: %+v", key.key, lacking, second.gapsFinal())
		}
	}
	// The second takes inserts while it fetches nothing, so a quorum insert it took lands once
	// the first fetches the part; one the first took waits on the second and fails.
	if quorum[0].Code != 0 && !keysPlainOnEach(plain, "first", "second") {
		t.Errorf("the batch's quorum insert answered %d and its plain inserts were %+v; want one stored on each replica", quorum[0].Code, plain)
	}
	if unheld := keysUnheld(second, two[:fetchBatch]); len(unheld) > 0 {
		t.Errorf("the second does not hold these rows the writer read while it answered: %v", unheld)
	}
	if unheld := keysUnheld(second, three); len(unheld) > 0 {
		t.Errorf("the second does not hold the third key's messages: %v", unheld)
	}
}

// A stream recreated under a new id while p is high is read from its first sequence: p does not
// carry over from the old key.
func TestARecreatedStreamIsStoredFromItsFirstSequence(t *testing.T) {
	t.Parallel()
	b := newKeysBus(t, "one")
	cluster := newFakeCluster(t)
	replica := cluster.replica("only")
	loop := &keysLoop{t: t, w: b.writer(keysTiming(), replica)}

	old := b.publish("old", 1, 10)
	loop.until("old-1..10 marked", func() bool { return loop.w.view().p == 10 })
	b.recreate("two")
	fresh := b.publish("new", 1, 15)
	loop.until("the new key read to its last sequence", func() bool {
		v := loop.w.view()
		return v.key == keysKey("two") && v.p == 15
	})

	if unheld := keysUnheld(replica, fresh); len(unheld) > 0 {
		t.Errorf("the recreated stream's messages are not stored: %v", unheld)
	}
	if unheld := keysUnheld(replica, old); len(unheld) > 0 {
		t.Errorf("the old stream's messages are not stored: %v", unheld)
	}
	if quorum, plain := keysBatchInserts(cluster, len(fresh)); len(quorum) != 1 || quorum[0].Code != 0 || len(plain) != 0 {
		t.Errorf("the recreated stream's messages went in quorum inserts %+v and plain inserts %+v, want one quorum insert of all %d that landed", quorum, plain, len(fresh))
	}
}

// The seen a writer holds only in memory, raised while Keeper has no quorum, is in the old key's
// gap once the stream is recreated and Keeper returns. With Keeper up throughout, the marks carry
// the seen and every message is stored, so no such gap is written.
func TestTheSeenHeldWhileKeeperIsDownIsInTheOldKeysGapAfterARecreation(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		keeperDown bool
	}{
		{name: "keeper down", keeperDown: true},
		{name: "control keeper up"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := newKeysBus(t, "one")
			cluster := newFakeCluster(t)
			replica := cluster.replica("only")
			loop := &keysLoop{t: t, w: b.writer(keysTiming(), replica)}
			oldKey := keysKey("one")

			old := b.publish("old", 1, 50)
			loop.until("old-1..50 marked", func() bool { return loop.w.view().p == 50 })
			if c.keeperDown {
				cluster.keeperDown()
			}
			old = append(old, b.publish("old", 51, 90)...)
			if err := loop.step(); err != nil {
				t.Fatalf("the round over old-51..90: %v", err)
			}
			v := loop.w.view()
			if v.seen[oldKey].seq != 90 {
				t.Fatalf("the round over old-51..90 holds seen %d, want 90", v.seen[oldKey].seq)
			}
			quorum, plain := keysBatchInserts(cluster, 40)
			switch {
			case c.keeperDown && (v.p != 50 || len(quorum) != 0 || len(plain) != 1 || plain[0].Code != 242):
				t.Fatalf("with Keeper down the round left p at %d and inserted old-51..90 with quorum %+v and plain %+v; want p 50, no quorum insert and one plain insert refused with 242", v.p, quorum, plain)
			case !c.keeperDown && (v.p != 90 || len(quorum) != 1 || quorum[0].Code != 0):
				t.Fatalf("with Keeper up the round left p at %d and inserted old-51..90 with quorum %+v; want p 90 and one quorum insert that landed", v.p, quorum)
			}
			if marks := keysMarksOf(replica, oldKey); keysNewest(t, marks).Seen != v.p {
				t.Fatalf("the old key's newest mark has seen %d, want %d", keysNewest(t, marks).Seen, v.p)
			}

			b.recreate("two")
			fresh := b.publish("new", 1, 3)
			if c.keeperDown {
				cluster.keeperUp()
			}
			loop.until("new-1..3 marked under the new key", func() bool {
				v := loop.w.view()
				return v.key == keysKey("two") && v.p == 3
			})

			gaps := keysGapsOf(replica, oldKey)
			want := []fakeGap{}
			if c.keeperDown {
				want = append(want, fakeGap{Stream: oldKey, First: 51, Last: 90, Reason: keysRecreated})
			}
			if !slices.EqualFunc(gaps, want, func(a, b fakeGap) bool { return a.key() == b.key() }) {
				t.Errorf("the old key's gaps are %+v, want %+v", gaps, want)
			}
			if lacking := keysLacking(replica, oldKey, old); len(lacking) > 0 {
				t.Errorf("neither stored nor in a gap of the old key: %v", lacking)
			}
			if unheld := keysUnheld(replica, fresh); len(unheld) > 0 {
				t.Errorf("the new key's messages are not stored: %v", unheld)
			}
		})
	}
}

// A key that never reached a mark, because Keeper had no quorum from the start, is known only to
// the writer's memory; once the stream is recreated and Keeper returns, its seen-and-unstored
// range is in a gap under that key. With Keeper up, the key has marks and its messages are stored.
func TestAKeyThatNeverReachedAMarkGetsItsGapAfterARecreation(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		keeperDown bool
	}{
		{name: "keeper down from the start", keeperDown: true},
		{name: "control keeper up"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := newKeysBus(t, "first")
			cluster := newFakeCluster(t)
			replica := cluster.replica("only")
			loop := &keysLoop{t: t, w: b.writer(keysTiming(), replica)}
			firstKey := keysKey("first")

			if c.keeperDown {
				cluster.keeperDown()
			}
			old := b.publish("old", 1, 20)
			loop.until("old-1..20 seen", func() bool {
				v := loop.w.view()
				return v.seen[firstKey].seq == 20 && (c.keeperDown || v.p == 20)
			})
			marks := keysMarksOf(replica, firstKey)
			switch {
			case c.keeperDown && len(marks) != 0:
				t.Fatalf("with Keeper down from the start a mark landed: %+v", marks)
			case c.keeperDown && len(replica.busFinal()) != 0:
				t.Fatalf("with Keeper down from the start rows landed: %+v", replica.busFinal())
			case !c.keeperDown && len(marks) == 0:
				t.Fatal("with Keeper up the first key has no mark")
			}

			b.recreate("second")
			fresh := b.publish("new", 1, 3)
			if c.keeperDown {
				cluster.keeperUp()
			}
			loop.until("new-1..3 marked under the second key", func() bool {
				v := loop.w.view()
				return v.key == keysKey("second") && v.p == 3
			})

			gaps := keysGapsOf(replica, firstKey)
			want := []fakeGap{}
			if c.keeperDown {
				want = append(want, fakeGap{Stream: firstKey, First: 1, Last: 20, Reason: keysRecreated})
			}
			if !slices.EqualFunc(gaps, want, func(a, b fakeGap) bool { return a.key() == b.key() }) {
				t.Errorf("the first key's gaps are %+v, want %+v", gaps, want)
			}
			if lacking := keysLacking(replica, firstKey, old); len(lacking) > 0 {
				t.Errorf("neither stored nor in a gap of the first key: %v", lacking)
			}
			if unheld := keysUnheld(replica, fresh); len(unheld) > 0 {
				t.Errorf("the second key's messages are not stored: %v", unheld)
			}
		})
	}
}

// After a recreation whose old key's newest mark saw above its through, setup's gap under the old
// key is claimed by the new key's start mark under the old key's own name, so a cold start finds
// that mark valid and its first round goes on instead of back to setup. With seen at through,
// no such gap is written.
func TestAColdStartAfterARecreationLeavesSetupWithTheOldKeysGap(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		published int
	}{
		{name: "seen above through", published: 300},
		{name: "control seen at through", published: 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			b := newKeysBus(t, "one")
			replica := newFakeCluster(t).replica("only")
			running := &keysLoop{t: t, w: b.writer(keysTiming(), replica)}
			oldKey, newKey := keysKey("one"), keysKey("two")

			old := b.publish("old", 1, c.published)
			if err := running.step(); err != nil {
				t.Fatalf("setup and the first round: %v", err)
			}
			through := uint64(min(c.published, fetchBatch))
			if newest := keysNewest(t, keysMarksOf(replica, oldKey)); newest.Through != through || newest.Seen != uint64(c.published) {
				t.Fatalf("the old key's newest mark is at %d with seen %d, want %d with seen %d", newest.Through, newest.Seen, through, c.published)
			}
			b.recreate("two")
			fresh := b.publish("new", 1, 3)
			if err := running.step(); !errors.Is(err, errNewStream) {
				t.Fatalf("the round after the recreation = %v, want %v", err, errNewStream)
			}
			if err := running.w.setup(ctx); err != nil {
				t.Fatalf("setup of the new key: %v", err)
			}

			cold := b.writer(keysTiming(), replica)
			if err := cold.setup(ctx); err != nil {
				t.Fatalf("the cold start's setup: %v", err)
			}
			out, err := cold.round(ctx)
			if err != nil {
				t.Fatalf("the cold start's first round went back to setup: %v", err)
			}
			if out.read != len(fresh) || out.mark != roundMark {
				t.Errorf("the cold start's first round read %d and appended %q, want %d and a round's mark", out.read, out.mark, len(fresh))
			}

			gap := fakeGap{Stream: oldKey, First: through + 1, Last: uint64(c.published), Reason: keysRecreated}
			var start []fakeMark
			for _, m := range keysMarksOf(replica, newKey) {
				if m.Writer == running.w.id {
					start = append(start, m)
				}
			}
			if len(start) != 1 {
				t.Fatalf("the running writer appended marks %+v of the new key, want its start mark alone", start)
			}
			if through < uint64(c.published) {
				if gaps := keysGapsOf(replica, oldKey); len(gaps) != 1 || gaps[0].key() != gap.key() {
					t.Errorf("the old key's gaps are %+v, want %s", gaps, gap.key())
				}
				if !slices.Contains(start[0].Canaries, gap.key()) {
					t.Errorf("the new key's start mark names canaries %v, want among them %s", start[0].Canaries, gap.key())
				}
			} else if gaps := replica.gapsFinal(); len(gaps) != 0 {
				t.Errorf("with seen at through setup wrote gaps %+v, want none", gaps)
			}
			if lacking := keysLacking(replica, oldKey, old); len(lacking) > 0 {
				t.Errorf("neither stored nor in a gap of the old key: %v", lacking)
			}
			if unheld := keysUnheld(replica, fresh); len(unheld) > 0 {
				t.Errorf("the new key's messages are not stored: %v", unheld)
			}
		})
	}
}

// events.bus alone restored to before a batch while the key is quiet, so only its idle marks were
// appended after the batch's: the idle marks still name the batch's keys, the restore is found and
// the batch is read again.
func TestABusRestoreUnderIdleMarksIsFoundAndItsBatchReadAgain(t *testing.T) {
	t.Parallel()
	b := newKeysBus(t, "one")
	cluster := newFakeCluster(t)
	replica := cluster.replica("only")
	tm := keysTiming()
	tm.idleMark = 10 * time.Millisecond
	loop := &keysLoop{t: t, w: b.writer(tm, replica)}

	b.publish("a", 1, 3)
	loop.until("a-1..3 marked", func() bool { return loop.w.view().p == 3 })
	saved := replica.backup()
	batch := b.publish("b", 1, 4)
	loop.until("b-1..4 marked", func() bool { return loop.w.view().p == 7 })
	loop.idle(replica, 2)
	cluster.restore(saved, fakeBus)
	if unheld := keysUnheld(replica, batch); len(unheld) != len(batch) {
		t.Fatalf("the restore left b rows %v unremoved", batch)
	}

	loop.until("the batch read again", func() bool { return len(keysUnheld(replica, batch)) == 0 })
	if quorum, _ := keysBatchInserts(cluster, len(batch)); len(quorum) != 2 || quorum[0].Code != 0 || quorum[1].Code != 0 {
		t.Errorf("the batch went in quorum inserts %+v, want two that landed: its first and its read again", quorum)
	}
}

// As above across a writer restart: the new process's start mark carries the chosen mark's
// canaries, so its idle marks still name the batch and the restore is found.
func TestAQuietKeysMarksAfterARestartStillFindABusRestore(t *testing.T) {
	t.Parallel()
	b := newKeysBus(t, "one")
	cluster := newFakeCluster(t)
	replica := cluster.replica("only")
	tm := keysTiming()
	tm.idleMark = 10 * time.Millisecond
	earlier := &keysLoop{t: t, w: b.writer(tm, replica)}

	b.publish("a", 1, 3)
	earlier.until("a-1..3 marked", func() bool { return earlier.w.view().p == 3 })
	saved := replica.backup()
	batch := b.publish("b", 1, 4)
	earlier.until("b-1..4 marked", func() bool { return earlier.w.view().p == 7 })

	restarted := &keysLoop{t: t, w: b.writer(tm, replica)}
	restarted.until("the restarted writer at 7", func() bool { v := restarted.w.view(); return v.ready && v.p == 7 })
	restarted.idle(replica, 1)
	cluster.restore(saved, fakeBus)
	if unheld := keysUnheld(replica, batch); len(unheld) != len(batch) {
		t.Fatalf("the restore left b rows %v unremoved", batch)
	}

	restarted.until("the batch read again", func() bool { return len(keysUnheld(replica, batch)) == 0 })
	if quorum, _ := keysBatchInserts(cluster, len(batch)); len(quorum) != 2 || quorum[0].Code != 0 || quorum[1].Code != 0 {
		t.Errorf("the batch went in quorum inserts %+v, want two that landed: its first and its read again", quorum)
	}
}

// Two writer processes append marks with one sorting key but for the writer: one through, one
// through_key and one at. Each process's own id keeps both rows apart, so the merge keeps both and
// the higher seen survives.
func TestTwoWritersMarksAtOneInstantBothSurviveAMerge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := newKeysBus(t, "one")
	replica := newFakeCluster(t).replica("only")
	ahead, behind := b.writer(keysTiming(), replica), b.writer(keysTiming(), replica)
	for _, w := range []*writer{ahead, behind} {
		if err := w.setup(ctx); err != nil {
			t.Fatal(err)
		}
	}

	b.publish("m", 1, 280)
	// Two processes' marks share an at when they land in one millisecond; each writer's next at
	// is one millisecond past the last it used, so this makes that happen every run.
	at := time.Now().UTC().Truncate(time.Millisecond).Add(time.Minute)
	ahead.lastAt, behind.lastAt = at, at
	reached, release := make(chan struct{}), make(chan struct{})
	var hold sync.Once
	behind.hooks.beforeInsert = func(_ context.Context, point insertPoint) {
		if point.table == fakeMarks && point.loop == loopRound {
			hold.Do(func() {
				close(reached)
				<-release
			})
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := behind.round(ctx)
		done <- err
	}()
	select {
	case <-reached:
	case err := <-done:
		t.Fatalf("the writer behind ended its round before its mark: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the writer behind never came to its mark")
	}
	b.publish("m", 281, 300)
	if _, err := ahead.round(ctx); err != nil {
		t.Fatalf("the round of the writer ahead: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("the round of the writer behind: %v", err)
	}

	replica.optimizeFinal(fakeMarks)
	var survivors []fakeMark
	for _, m := range keysMarksOf(replica, keysKey("one")) {
		if m.Through == fetchBatch {
			survivors = append(survivors, m)
		}
	}
	var got []string
	for _, m := range survivors {
		got = append(got, fmt.Sprintf("%s/%d", m.Writer, m.Seen))
	}
	slices.Sort(got)
	want := []string{fmt.Sprintf("%s/300", ahead.id), fmt.Sprintf("%s/280", behind.id)}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("after the merge the marks at %d hold writer/seen %v, want %v", fetchBatch, got, want)
	}
	if !survivors[0].At.Equal(survivors[1].At) {
		t.Fatalf("the two marks have at %v and %v; the test needs them equal", survivors[0].At, survivors[1].At)
	}
}

// An idle key appends its idle mark more often than the marks' TTL, so once the TTL merge has run
// the key still has a valid mark, and a cold start takes p from it with no "before the store
// began" gap, though the stream's retention has removed every message the key stored.
func TestAnIdleKeyKeepsAValidMarkPastTheMarksTTL(t *testing.T) {
	t.Parallel()
	b := newKeysBus(t, "one")
	cluster := newFakeCluster(t)
	replica := cluster.replica("only")
	key := keysKey("one")
	cluster.setMarksTTL(keysTTL)
	tm := keysTiming()
	tm.idleMark = time.Second
	w := b.writer(tm, replica)
	stop := keysServe(t, w)

	b.publish("m", 1, 5)
	waitUntil(t, "m-1..5 marked", 10*time.Second, func() bool { return w.view().p == 5 })
	firstMark := keysNewest(t, keysMarksOf(replica, key))
	if err := b.js.PurgeStream(streamName); err != nil {
		t.Fatal(err)
	}
	time.Sleep(keysTTL + 1500*time.Millisecond)
	stop()

	replica.optimizeFinal(fakeMarks)
	marks := keysMarksOf(replica, key)
	if slices.ContainsFunc(marks, func(m fakeMark) bool { return !m.At.After(firstMark.At) }) {
		t.Fatalf("the merge kept marks %+v older than the TTL: it did not apply the TTL", marks)
	}
	if len(marks) == 0 {
		t.Error("the idle key kept no mark past the TTL")
	}

	cold := b.writer(keysTiming(), replica)
	if err := cold.setup(context.Background()); err != nil {
		t.Fatalf("the cold start's setup: %v", err)
	}
	if v := cold.view(); v.p != 5 || v.newest == nil || len(v.newest.prevCanaries) == 0 {
		t.Errorf("the cold start holds p %d and newest mark %+v; want p 5 from a chosen mark whose canaries its start mark carries", v.p, v.newest)
	}
	for _, g := range replica.gapsFinal() {
		if strings.HasPrefix(g.Reason, "before the store began") {
			t.Errorf("the cold start wrote the gap %s", g.key())
		}
	}
}

// A key the stream no longer carries has its newest mark appended anew by the refresh more often
// than the marks' TTL, so it keeps a valid mark once the TTL merge has run. With the TTL and the
// refresh at their production values over the same run, nothing expires.
func TestAKeyTheStreamNoLongerCarriesKeepsAValidMarkPastTheMarksTTL(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		short bool
	}{
		{name: "shortened TTL and refresh", short: true},
		{name: "control production TTL and refresh"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := newKeysBus(t, "one")
			cluster := newFakeCluster(t)
			replica := cluster.replica("only")
			oldKey := keysKey("one")
			tm := keysTiming()
			if c.short {
				cluster.setMarksTTL(keysTTL)
				tm.idleMark, tm.refreshEvery, tm.refreshWindow = time.Second, time.Second, 2*time.Second
			}
			w := b.writer(tm, replica)
			stop := keysServe(t, w)

			b.publish("old", 1, 5)
			waitUntil(t, "old-1..5 marked", 10*time.Second, func() bool { v := w.view(); return v.key == oldKey && v.p == 5 })
			b.recreate("two")
			b.publish("new", 1, 2)
			waitUntil(t, "new-1..2 marked under the new key", 10*time.Second, func() bool { v := w.view(); return v.key == keysKey("two") && v.p == 2 })
			last := keysNewest(t, keysMarksOf(replica, oldKey))
			time.Sleep(keysTTL + 1500*time.Millisecond)
			stop()

			replica.optimizeFinal(fakeMarks)
			marks := keysMarksOf(replica, oldKey)
			if c.short {
				if slices.ContainsFunc(marks, func(m fakeMark) bool { return !m.At.After(last.At) }) {
					t.Fatalf("the merge kept marks %+v older than the TTL: it did not apply the TTL", marks)
				}
			} else if !slices.ContainsFunc(marks, func(m fakeMark) bool { return m.At.Equal(last.At) && m.Writer == last.Writer }) {
				t.Fatalf("with the production TTL the merge removed the old key's mark %+v; marks left %+v", last, marks)
			}
			kept := slices.DeleteFunc(slices.Clone(marks), func(m fakeMark) bool {
				return m.Through != last.Through || m.ThroughKey != last.ThroughKey || !m.Created.Equal(last.Created) || m.Filters != last.Filters || !slices.Equal(m.Canaries, last.Canaries) || m.Seen < last.Seen
			})
			if len(kept) == 0 {
				t.Fatalf("the old key kept no mark that claims what its last mark claimed %+v; marks left %+v", last, marks)
			}
			busKeys := map[string]bool{}
			for _, row := range replica.busFinal() {
				busKeys[row.MessageKey] = true
			}
			gapKeys := map[string]bool{}
			for _, g := range replica.gapsFinal() {
				gapKeys[g.key()] = true
			}
			for _, canary := range kept[0].Canaries {
				if !busKeys[canary] && !gapKeys[canary] {
					t.Errorf("the old key's kept mark names canary %s, which the store does not hold", canary)
				}
			}
		})
	}
}
