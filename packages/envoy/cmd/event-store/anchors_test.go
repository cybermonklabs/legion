//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// These tests drive the writer step by step over the fake replicas: setup, p's steps and the
// tail's rounds run when the test runs them, in the order roundLoop and tailLoop would, so a
// restore, a pause or a replica's loss lands at an exact point of a round.

// anchorSubject is the captured subject every message of these tests is published on.
const anchorSubject = "notifications.legion.p.state"

// anchorTiming is the writer's timing with insert_quorum_timeout cut to 100 ms, so a quorum that a
// replica with stopped fetches cannot meet fails within a test.
func anchorTiming() timing {
	tm := defaultTiming()
	tm.quorumTimeout = 100 * time.Millisecond
	return tm
}

// anchorMsg is one published message: its payload, unique within its test, and its sequence.
type anchorMsg struct {
	raw string
	seq uint64
}

// anchorRig is one test's notification stream and two fake replicas, the first listed first.
type anchorRig struct {
	t       *testing.T
	ctx     context.Context
	url     string
	nc      *nats.Conn
	js      nats.JetStreamContext
	id      string
	cluster *fakeCluster
	a, b    *fakeReplica
	msgs    []anchorMsg
}

func newAnchorRig(t *testing.T, id string) *anchorRig {
	t.Helper()
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, id)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	cluster := newFakeCluster(t)
	return &anchorRig{t: t, ctx: ctx, url: url, nc: nc, js: js, id: id, cluster: cluster, a: cluster.replica("first"), b: cluster.replica("second")}
}

func (r *anchorRig) key() string { return streamKey(streamName, r.id) }

// writer is a new writer process over both replicas, the first listed first.
func (r *anchorRig) writer() *anchorWriter {
	return &anchorWriter{writer: stepWriter(r.t, r.js, r.url, anchorTiming(), r.a, r.b), r: r, needSetup: true}
}

// writerOver is a new writer process that reads the stream's info through js and its messages
// through get.
func (r *anchorRig) writerOver(js func() nats.JetStreamContext, get func(context.Context, string, uint64) (bus.StoredMessage, error)) *anchorWriter {
	tm := anchorTiming()
	stream := natsStream{name: streamName, js: js, get: get}
	return &anchorWriter{writer: newWriter(stream, captureFilters, newClickhouse([]string{r.a.URL(), r.b.URL()}, "", "", tm), tm), r: r, needSetup: true}
}

// publish publishes prefix-from to prefix-to in order and returns them with their sequences.
func (r *anchorRig) publish(prefix string, from, to int) []anchorMsg {
	r.t.Helper()
	futures := make([]nats.PubAckFuture, 0, to-from+1)
	for i := from; i <= to; i++ {
		future, err := r.js.PublishAsync(anchorSubject, fmt.Appendf(nil, "%s-%d", prefix, i))
		if err != nil {
			r.t.Fatal(err)
		}
		futures = append(futures, future)
	}
	msgs := make([]anchorMsg, 0, len(futures))
	for i, future := range futures {
		select {
		case ack := <-future.Ok():
			msgs = append(msgs, anchorMsg{raw: fmt.Sprintf("%s-%d", prefix, from+i), seq: ack.Sequence})
		case err := <-future.Err():
			r.t.Fatalf("publish %s-%d: %v", prefix, from+i, err)
		case <-r.ctx.Done():
			r.t.Fatalf("publish %s-%d: %v", prefix, from+i, r.ctx.Err())
		}
	}
	r.msgs = append(r.msgs, msgs...)
	return msgs
}

func (r *anchorRig) info() *nats.StreamInfo {
	r.t.Helper()
	info, err := r.js.StreamInfo(streamName)
	if err != nil {
		r.t.Fatal(err)
	}
	return info
}

func (r *anchorRig) snapshot() testnats.StreamSnapshot { return snapshotStream(r.t, r.nc) }

// restore restores the stream under its id from snapshot, which changes its created time.
func (r *anchorRig) restore(snapshot testnats.StreamSnapshot) {
	r.t.Helper()
	before := r.info().Created
	restoreStream(r.t, r.nc, r.js, snapshot)
	if after := r.info().Created; after.Equal(before) {
		r.t.Fatalf("the restore kept the stream's created time %s", before)
	}
}

func (r *anchorRig) deleteMsg(seq uint64) {
	r.t.Helper()
	if err := r.js.DeleteMsg(streamName, seq); err != nil {
		r.t.Fatal(err)
	}
}

// purgeBelow removes every message below seq.
func (r *anchorRig) purgeBelow(seq uint64) {
	r.t.Helper()
	if err := r.js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: seq}); err != nil {
		r.t.Fatal(err)
	}
}

// inStream is the messages of msgs the stream still holds at their sequence.
func (r *anchorRig) inStream(msgs []anchorMsg) []anchorMsg {
	var held []anchorMsg
	for _, m := range msgs {
		if raw, err := r.js.GetMsg(streamName, m.seq); err == nil && string(raw.Data) == m.raw {
			held = append(held, m)
		}
	}
	return held
}

// unstored names the messages of msgs that replica's events.bus FINAL lacks.
func (r *anchorRig) unstored(replica *fakeReplica, msgs []anchorMsg) []string {
	stored := replica.raws()
	var lacking []string
	for _, m := range msgs {
		if stored[m.raw] == 0 {
			lacking = append(lacking, fmt.Sprintf("%s@%d", m.raw, m.seq))
		}
	}
	return lacking
}

// lacking names the messages of msgs that are neither in replica's events.bus FINAL nor inside a
// gap row of the stream's key there.
func (r *anchorRig) lacking(replica *fakeReplica, msgs []anchorMsg) []string {
	stored := replica.raws()
	gaps := replica.gapsFinal()
	var lacking []string
	for _, m := range msgs {
		inGap := slices.ContainsFunc(gaps, func(g fakeGap) bool { return g.Stream == r.key() && g.First <= m.seq && m.seq <= g.Last })
		if stored[m.raw] == 0 && !inGap {
			lacking = append(lacking, fmt.Sprintf("%s@%d", m.raw, m.seq))
		}
	}
	return lacking
}

// lacksNone is the matrix's standard: every message published is in events.bus FINAL on replica
// or inside a gap row there, and every one the stream still holds is in events.bus itself.
func (r *anchorRig) lacksNone(replica *fakeReplica) {
	r.t.Helper()
	if lacking := r.lacking(replica, r.msgs); len(lacking) > 0 {
		r.t.Fatalf("%s holds neither the row nor a gap over %d messages: %s", replica.name, len(lacking), anchorSample(lacking))
	}
	if unstored := r.unstored(replica, r.inStream(r.msgs)); len(unstored) > 0 {
		r.t.Fatalf("%s lacks %d messages the stream still holds: %s", replica.name, len(unstored), anchorSample(unstored))
	}
}

// anchorSample is the first few of names, and how many more there are.
func anchorSample(names []string) string {
	if len(names) <= 6 {
		return strings.Join(names, " ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:6], " "), len(names)-6)
}

// restoredGaps is every gap row of the stream's key on replica whose reason is "stream restored".
func (r *anchorRig) restoredGaps(replica *fakeReplica) []fakeGap {
	var gaps []fakeGap
	for _, g := range replica.gapsFinal() {
		if g.Stream == r.key() && strings.HasPrefix(g.Reason, reasonRestored) {
			gaps = append(gaps, g)
		}
	}
	return gaps
}

// storedRows is the row count of each insert into table that left a part on its replica, in
// arrival order.
func (r *anchorRig) storedRows(table string) []int {
	var rows []int
	for _, insert := range r.cluster.inserts(table) {
		if insert.Stored {
			rows = append(rows, insert.Rows)
		}
	}
	return rows
}

// wantRows fails the test unless the inserts into table that left a part are exactly rows.
func (r *anchorRig) wantRows(table string, rows ...int) {
	r.t.Helper()
	if got := r.storedRows(table); !slices.Equal(got, rows) {
		r.t.Fatalf("stored inserts into events.%s = %v rows, want %v", table, got, rows)
	}
}

// anchorWriter is one writer process the test drives: setup, p's steps and the tail's rounds run
// when the test calls them, as roundLoop and tailLoop would run them.
type anchorWriter struct {
	*writer
	r         *anchorRig
	needSetup bool
}

// next runs what roundLoop runs next: setup when one is due, then one step of p's loop. An error
// makes setup due again, as it sends roundLoop back to setup.
func (d *anchorWriter) next() error {
	if d.needSetup {
		if err := d.setup(d.r.ctx); err != nil {
			return err
		}
		d.needSetup = false
	}
	if _, err := d.step(d.r.ctx); err != nil {
		d.needSetup = true
		return err
	}
	return nil
}

func (d *anchorWriter) mustSetup() {
	d.r.t.Helper()
	if err := d.setup(d.r.ctx); err != nil {
		d.r.t.Fatalf("setup: %v", err)
	}
	d.needSetup = false
}

// roundErr runs one round of p; an error makes setup due.
func (d *anchorWriter) roundErr() error {
	_, err := d.round(d.r.ctx)
	if err != nil {
		d.needSetup = true
	}
	return err
}

func (d *anchorWriter) mustRound() roundOutcome {
	d.r.t.Helper()
	out, err := d.round(d.r.ctx)
	if err != nil {
		d.r.t.Fatalf("round: %v", err)
	}
	return out
}

// tailNext runs one round of the tail's loop.
func (d *anchorWriter) tailNext() tailOutcome {
	out, err := d.tailRound(d.r.ctx)
	if err != nil {
		d.r.t.Logf("tail round: %v", err)
	}
	return out
}

// caughtUp reports that p is at the stream's last sequence with no re-read waiting and no gap
// held.
func (d *anchorWriter) caughtUp() bool {
	v := d.view()
	return !d.needSetup && v.ready && v.p >= d.r.info().State.LastSeq && v.reread == nil && len(v.gaps) == 0
}

// catchUp runs p's loop until it has caught up, in at most limit steps.
func (d *anchorWriter) catchUp(limit int) {
	d.r.t.Helper()
	for range limit {
		if err := d.next(); err != nil {
			d.r.t.Logf("p's loop: %v", err)
		}
		if d.caughtUp() {
			return
		}
	}
	v := d.view()
	d.r.t.Errorf("p's loop did not catch up in %d steps: p %d, last %d, re-read %v, gaps held %v", limit, v.p, d.r.info().State.LastSeq, v.reread, v.gaps)
}

// anchorPause holds the writer at one point until the test releases it.
type anchorPause struct {
	once    sync.Once
	reached chan struct{}
	release chan struct{}
}

func newAnchorPause() *anchorPause {
	return &anchorPause{reached: make(chan struct{}), release: make(chan struct{})}
}

// hold is the hook's body: the first call waits for the release, the others pass.
func (p *anchorPause) hold(ctx context.Context) {
	p.once.Do(func() {
		close(p.reached)
		select {
		case <-p.release:
		case <-ctx.Done():
		}
	})
}

// paused runs round in the background and returns once the writer is held at its pause, with the
// wait for the round's error.
func (p *anchorPause) paused(t *testing.T, round func() error) (wait func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- round() }()
	select {
	case <-p.reached:
	case err := <-done:
		t.Fatalf("the round ended before its pause: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("the round never reached its pause")
	}
	return func() error {
		close(p.release)
		return <-done
	}
}

// frozenSecond is the start of the cases with the second replica frozen: m-1..2 stored with a
// mark at 2, the snapshot at 2, old-3..5 stored with a mark at 5, every insert landing with
// quorum.
func frozenSecond(t *testing.T, id string) (*anchorRig, *anchorWriter, testnats.StreamSnapshot) {
	r := newAnchorRig(t, id)
	w := r.writer()
	r.publish("m", 1, 2)
	w.mustSetup()
	w.mustRound()
	at2 := r.snapshot()
	r.publish("old", 3, 5)
	w.mustRound()
	r.wantRows(fakeBus, 2, 3)
	if v := w.view(); v.p != 5 || v.newest == nil || v.newest.through != 5 {
		t.Fatalf("before the freeze p = %d, want a mark at 5", v.p)
	}
	return r, w, at2
}

// The second frozen after an earlier same-id restore to 2; more-6..8 read; a second restore to 2;
// the first then refuses every insert, so only the second can take a row.
func TestAFrozenReplicaAfterAnEarlierStreamRestoreHoldsWhatTheWriterRead(t *testing.T) {
	r, w, at2 := frozenSecond(t, "frozen-earlier-restore")
	r.restore(at2)
	r.publish("new", 3, 5)
	w.catchUp(10)

	r.b.stopFetches()
	more := r.publish("more", 6, 8)
	if out := w.mustRound(); !out.missed || out.read != 3 {
		t.Fatalf("the round over more-6..8 = %+v, want 3 rows read and the quorum missed", out)
	}
	r.restore(at2)
	r.a.refuseInserts()
	for range 6 {
		if err := w.next(); err != nil {
			t.Logf("p's loop: %v", err)
		}
	}
	if lacking := r.lacking(r.b, more); len(lacking) > 0 {
		t.Fatalf("the second holds neither the rows nor a gap over %s", anchorSample(lacking))
	}
	if lacking := r.lacking(r.b, r.msgs); len(lacking) > 0 {
		t.Fatalf("the second holds neither the rows nor a gap over %s", anchorSample(lacking))
	}
}

// The second frozen; a restore to 2; new-3..8 read; a restore to 2 again; new2-3..4.
func TestAFrozenReplicaAcrossTwoStreamRestores(t *testing.T) {
	r, w, at2 := frozenSecond(t, "frozen-two-restores")
	r.b.stopFetches()
	r.restore(at2)
	for range 4 {
		if err := w.next(); err != nil {
			t.Logf("p's loop: %v", err)
		}
	}
	news := r.publish("new", 3, 8)
	for range 4 {
		if err := w.next(); err != nil {
			t.Logf("p's loop: %v", err)
		}
	}
	r.restore(at2)
	again := r.publish("new2", 3, 4)
	for range 6 {
		if err := w.next(); err != nil {
			t.Logf("p's loop: %v", err)
		}
	}
	if lacking := r.lacking(r.b, news[:3]); len(lacking) > 0 {
		t.Fatalf("the second holds neither new-3..5 nor a gap over %s", anchorSample(lacking))
	}
	if unstored := r.unstored(r.b, again); len(unstored) > 0 {
		t.Fatalf("the second lacks %s", anchorSample(unstored))
	}
	if lacking := r.lacking(r.b, r.msgs); len(lacking) > 0 {
		t.Fatalf("the second holds neither the rows nor a gap over %s", anchorSample(lacking))
	}
}

// As two restores with the second frozen, with a purge below 4 in place of the second restore.
func TestAFrozenReplicaAcrossARestoreAndAPurge(t *testing.T) {
	r, w, at2 := frozenSecond(t, "frozen-restore-purge")
	r.b.stopFetches()
	r.restore(at2)
	for range 4 {
		if err := w.next(); err != nil {
			t.Logf("p's loop: %v", err)
		}
	}
	news := r.publish("new", 3, 8)
	for range 4 {
		if err := w.next(); err != nil {
			t.Logf("p's loop: %v", err)
		}
	}
	r.purgeBelow(4)
	for range 4 {
		if err := w.next(); err != nil {
			t.Logf("p's loop: %v", err)
		}
	}
	if lacking := r.lacking(r.b, news[:1]); len(lacking) > 0 {
		t.Fatalf("the second holds neither new-3 nor a gap over it: %s", anchorSample(lacking))
	}
	if lacking := r.lacking(r.b, r.msgs); len(lacking) > 0 {
		t.Fatalf("the second holds neither the rows nor a gap over %s", anchorSample(lacking))
	}
}

// The anchor at p left the restored stream: a restore to 2 below p = 5, kept as restored or with
// its messages purged, then new-3..6 at the reused sequences, all while the second is frozen.
func TestAFrozenReplicaAfterTheAnchorLeftTheRestoredStream(t *testing.T) {
	for _, form := range []string{"kept", "purge"} {
		t.Run(form, func(t *testing.T) {
			r, w, at2 := frozenSecond(t, "anchor-left-"+form)
			r.b.stopFetches()
			r.restore(at2)
			if form == "purge" {
				r.purgeBelow(3)
			}
			news := r.publish("new", 3, 6)
			for range 8 {
				if err := w.next(); err != nil {
					t.Logf("p's loop: %v", err)
				}
			}
			if lacking := r.lacking(r.b, news); len(lacking) > 0 {
				t.Fatalf("the second holds neither the rows nor a gap over %s", anchorSample(lacking))
			}
			if lacking := r.lacking(r.b, r.msgs); len(lacking) > 0 {
				t.Fatalf("the second holds neither the rows nor a gap over %s", anchorSample(lacking))
			}
		})
	}
}

// A stream deleted and created again under its id starts its sequences again at 1: with fewer
// new messages than p, and with more.
func TestASameIDRecreationIsReadFromItsStart(t *testing.T) {
	for _, form := range []struct {
		name string
		news int
	}{{"fewer", 3}, {"more", 8}} {
		t.Run(form.name, func(t *testing.T) {
			r := newAnchorRig(t, "same-id-"+form.name)
			w := r.writer()
			r.publish("old", 1, 5)
			w.catchUp(5)
			r.wantRows(fakeBus, 5)
			if err := r.js.DeleteStream(streamName); err != nil {
				t.Fatal(err)
			}
			notificationStream(t, r.js, r.id)
			news := r.publish("new", 1, form.news)
			if news[0].seq != 1 {
				t.Fatalf("the recreated stream's first message is at %d, want 1", news[0].seq)
			}
			w.catchUp(10)
			r.lacksNone(r.a)
			r.lacksNone(r.b)
		})
	}
}

// Two writers across a stream restore: writer B reads old-3..12 and is held before its insert;
// the stream is restored under its id to 2; writer A stores new-3..8; B goes on, inserts its
// read and goes back to setup; new-9..12 follow; both stop, and a third process starts cold.
func TestTwoWritersAcrossAStreamRestore(t *testing.T) {
	r := newAnchorRig(t, "two-writers")
	first, second := r.writer(), r.writer()
	r.publish("m", 1, 2)
	first.catchUp(5)
	second.catchUp(5)
	at2 := r.snapshot()
	r.publish("old", 3, 12)

	pause := newAnchorPause()
	second.hooks = hooks{beforeInsert: func(ctx context.Context, at insertPoint) {
		if at.loop == loopRound && at.table == fakeBus {
			pause.hold(ctx)
		}
	}}
	resume := pause.paused(t, second.roundErr)
	first.mustRound()
	r.restore(at2)
	r.publish("new", 3, 8)
	first.catchUp(10)
	if err := resume(); err == nil {
		t.Fatal("writer B's round over a read the restore replaced ended without going back to setup")
	}
	r.publish("new", 9, 12)
	first.catchUp(10)
	second.catchUp(10)

	cold := r.writer()
	cold.catchUp(10)
	r.lacksNone(r.a)
	r.lacksNone(r.b)
}

// anchorBehind is the writer behind: old-1..1000 published, the snapshot at 600, and one round
// that read 1..256 with seen raised to 1000, so p = 256 and seen = 1000.
func anchorBehind(t *testing.T, id string) (*anchorRig, *anchorWriter, testnats.StreamSnapshot) {
	r := newAnchorRig(t, id)
	r.publish("old", 1, 600)
	at600 := r.snapshot()
	r.publish("old", 601, 1000)
	w := r.writer()
	w.mustSetup()
	w.mustRound()
	r.wantRows(fakeBus, fetchBatch)
	if v := w.view(); v.p != fetchBatch || v.seen[r.key()].seq != 1000 {
		t.Fatalf("behind: p = %d, seen = %d, want 256 and 1000", v.p, v.seen[r.key()].seq)
	}
	return r, w, at600
}

// The writer behind (p = 256, seen = 1000) across a same-id restore to 600: old-601..1000 were
// seen and never stored, so they must end in a gap. Running: the next round reads the stream with
// its last sequence between p and seen. Restarted: a round raised seen to 1200 with a batch but
// no mark landing, the restore came, the round that found it was the process's last, and a new
// process starts.
func TestARestoreAboveAWriterBehindGapsWhatItSaw(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		r, w, at600 := anchorBehind(t, "behind-running")
		r.restore(at600)
		if err := w.roundErr(); !errors.Is(err, errStreamRestored) {
			t.Errorf("the round after the restore = %v, want %v", err, errStreamRestored)
		}
		r.publish("new", 601, 700)
		w.catchUp(30)
		r.lacksNone(r.a)
	})
	t.Run("restarted", func(t *testing.T) {
		r, w, at600 := anchorBehind(t, "behind-restarted")
		r.a.refuseInserts(fakeMarks)
		r.publish("old", 1001, 1200)
		if out := w.mustRound(); out.mark != noMark || out.read != fetchBatch {
			t.Fatalf("the round with marks refused = %+v, want a batch and no mark", out)
		}
		r.wantRows(fakeBus, fetchBatch, fetchBatch)
		r.a.takeInserts(fakeMarks)
		r.restore(at600)
		r.publish("new", 601, 1300)
		if err := w.roundErr(); !errors.Is(err, errStreamRestored) {
			t.Errorf("the round after the restore = %v, want %v", err, errStreamRestored)
		}
		restarted := r.writer()
		restarted.catchUp(40)
		r.lacksNone(r.a)
	})
}

// The writer behind is frozen from before a same-id restore until the stream's last sequence is
// above the seen it holds, so only the anchor at seen can show the restore.
func TestAWriterFrozenAcrossARestoreChecksTheAnchorAtSeen(t *testing.T) {
	r, w, at600 := anchorBehind(t, "frozen-behind")
	r.restore(at600)
	r.publish("new", 601, 1100)
	if last, seen := r.info().State.LastSeq, w.view().seen[r.key()].seq; last <= seen {
		t.Fatalf("resumed with the last sequence %d not above the held seen %d", last, seen)
	}
	if err := w.roundErr(); !errors.Is(err, errStreamRestored) {
		t.Errorf("the round after the freeze = %v, want %v", err, errStreamRestored)
	}
	w.catchUp(30)
	r.lacksNone(r.a)
}

// A process read old-2..3 with every bus insert refused, so its only record of them is the "no
// insert lands" mark at 1 with seen 3; it stops; the stream is restored to 1; a new process
// starts. That mark is the chosen one, and its own seen must give the gap.
func TestARestartGapsTheSeenOfTheChosenMark(t *testing.T) {
	r := newAnchorRig(t, "chosen-seen")
	w := r.writer()
	r.publish("m", 1, 1)
	w.catchUp(5)
	at1 := r.snapshot()
	r.a.refuseInserts(fakeBus)
	r.b.refuseInserts(fakeBus)
	r.publish("old", 2, 3)
	if out := w.mustRound(); out.mark != noInsertMark {
		t.Fatalf("the round with every bus insert refused appended %q, want the no-insert mark", out.mark)
	}
	if newest := w.view().newest; newest.through != 1 || newest.seen != 3 {
		t.Fatalf("the newest mark is at %d with seen %d, want 1 and 3", newest.through, newest.seen)
	}
	r.wantRows(fakeBus, 1)
	r.restore(at1)
	r.a.takeInserts(fakeBus)
	r.b.takeInserts(fakeBus)
	restarted := r.writer()
	restarted.catchUp(5)
	r.lacksNone(r.a)
}

// anchorHeldGet runs a round of w held at its get of sequence seq; act runs while it is held, and
// the round's error is returned.
func anchorHeldGet(t *testing.T, w *anchorWriter, seq uint64, act func()) error {
	pause := newAnchorPause()
	w.hooks = hooks{beforeGet: func(ctx context.Context, at getPoint) {
		if at.loop == loopRound && at.seq == seq {
			pause.hold(ctx)
		}
	}}
	defer func() { w.hooks = hooks{} }()
	resume := pause.paused(t, w.roundErr)
	act()
	return resume()
}

// A same-id restore to 5 while a round that reads to the last sequence, 10, holds between its gets
// of 7 and 8: the batch mixes old-6..7 with new-8..10, and no mark may claim it.
func TestARestoreDuringTheGetsOfARoundToTheLastSequence(t *testing.T) {
	r := newAnchorRig(t, "restore-during-gets")
	w := r.writer()
	r.publish("m", 1, 5)
	w.catchUp(5)
	at5 := r.snapshot()
	r.publish("old", 6, 10)
	marks := len(r.storedRows(fakeMarks))
	var news []anchorMsg
	err := anchorHeldGet(t, w, 8, func() {
		r.restore(at5)
		news = r.publish("new", 6, 10)
	})
	if err == nil {
		t.Fatal("the round over the mixed read ended without going back to setup")
	}
	r.wantRows(fakeBus, 5, 5)
	if got := len(r.storedRows(fakeMarks)); got != marks {
		t.Fatalf("the round over the mixed read appended %d marks", got-marks)
	}
	w.catchUp(10)
	if unstored := r.unstored(r.a, news); len(unstored) > 0 {
		t.Fatalf("the new messages at the reused sequences are not stored: %s", anchorSample(unstored))
	}
	r.lacksNone(r.a)
}

// Catching up, the batch ends at 256 below the last sequence, 600; the round holds between two
// gets, at 150; the stream is restored to 100 and new messages pass the old last sequence.
func TestARestoreWhileACatchUpRoundHoldsBetweenGets(t *testing.T) {
	r := newAnchorRig(t, "paused-catch-up")
	r.publish("old", 1, 100)
	at100 := r.snapshot()
	r.publish("old", 101, 600)
	w := r.writer()
	w.mustSetup()
	marks := len(r.storedRows(fakeMarks))
	err := anchorHeldGet(t, w, 150, func() {
		r.restore(at100)
		r.publish("new", 101, 700)
	})
	if err == nil {
		t.Fatal("the round over the mixed read ended without going back to setup")
	}
	r.wantRows(fakeBus, fetchBatch)
	if got := len(r.storedRows(fakeMarks)); got != marks {
		t.Fatalf("the round over the mixed read appended %d marks", got-marks)
	}
	w.catchUp(30)
	r.lacksNone(r.a)
}

// A mark whose anchor is empty because the stream's newest message, at its through, was deleted;
// then a same-id restore to 3 and new messages past that through. Cold: the writer stops before
// the restore and a new process starts after. Running: the same writer goes on.
func TestAnEmptyAnchorAfterTheNewestMessageWasDeleted(t *testing.T) {
	for _, form := range []string{"cold", "running"} {
		t.Run(form, func(t *testing.T) {
			r := newAnchorRig(t, "empty-anchor-"+form)
			w := r.writer()
			r.publish("m", 1, 3)
			w.catchUp(5)
			at3 := r.snapshot()
			r.publish("old", 4, 5)
			r.deleteMsg(5)
			w.mustRound()
			if newest := w.view().newest; newest.through != 5 || newest.throughKey != "" {
				t.Fatalf("the newest mark is at %d with anchor %q, want 5 and none", newest.through, newest.throughKey)
			}
			r.restore(at3)
			news := r.publish("new", 4, 7)
			if form == "cold" {
				w = r.writer()
			}
			w.catchUp(10)
			if unstored := r.unstored(r.a, news[:2]); len(unstored) > 0 {
				t.Fatalf("the new messages at or below the mark's through are not stored: %s", anchorSample(unstored))
			}
			r.lacksNone(r.a)
		})
	}
}

// A quiet key's stream empties by expiry, so the mark at its last sequence has an empty anchor;
// the stream is restored under its id from a snapshot taken before; new messages follow.
func TestAnEmptyAnchorAfterTheStreamExpired(t *testing.T) {
	r := newAnchorRig(t, "expired-quiet")
	w := r.writer()
	r.publish("m", 1, 3)
	w.catchUp(5)
	at3 := r.snapshot()
	config := r.info().Config
	config.MaxAge, config.Duplicates = 300*time.Millisecond, 300*time.Millisecond
	if _, err := r.js.UpdateStream(&config); err != nil {
		t.Fatal(err)
	}
	r.publish("old", 4, 5)
	waitUntil(t, "every message to expire", 30*time.Second, func() bool { return r.info().State.Msgs == 0 })
	w.mustRound()
	if newest := w.view().newest; newest.through != 5 || newest.throughKey != "" {
		t.Fatalf("the newest mark is at %d with anchor %q, want 5 and none", newest.through, newest.throughKey)
	}
	r.restore(at3)
	news := r.publish("new", 4, 7)
	cold := r.writer()
	cold.catchUp(10)
	if unstored := r.unstored(r.a, news); len(unstored) > 0 {
		t.Fatalf("the new messages are not stored: %s", anchorSample(unstored))
	}
	r.lacksNone(r.a)
}

// The writer behind, seen 1000 above its marks at 50 and 306, stops; the stream is restored under
// its id from a snapshot at 20, below every mark, so no mark is valid at the next start.
func TestNoValidMarkGapsWhatWasSeenAboveThem(t *testing.T) {
	r := newAnchorRig(t, "none-valid")
	r.publish("old", 1, 20)
	at20 := r.snapshot()
	r.publish("old", 21, 1000)
	r.purgeBelow(51)
	w := r.writer()
	w.mustSetup()
	w.mustRound()
	r.wantRows(fakeBus, fetchBatch)
	if v := w.view(); v.p != 50+fetchBatch || v.seen[r.key()].seq != 1000 {
		t.Fatalf("behind: p = %d, seen = %d, want 306 and 1000", v.p, v.seen[r.key()].seq)
	}
	r.restore(at20)
	r.publish("new", 21, 30)
	cold := r.writer()
	cold.catchUp(10)
	r.lacksNone(r.a)
}

// Keeper loses quorum, so no insert lands anywhere; the writer sees old-11..20; the stream is
// restored under its id to 10 while Keeper is out; Keeper returns, and the same process goes on.
func TestARestoreWhileKeeperIsOutGapsTheHeldSeen(t *testing.T) {
	r := newAnchorRig(t, "keeper-out")
	w := r.writer()
	r.publish("m", 1, 10)
	w.catchUp(5)
	at10 := r.snapshot()
	r.cluster.keeperDown()
	r.publish("old", 11, 20)
	if out := w.mustRound(); out.read != 10 || out.mark != noMark {
		t.Fatalf("the round with Keeper out = %+v, want 10 rows read and no mark", out)
	}
	r.wantRows(fakeBus, 10)
	r.restore(at10)
	r.publish("new", 11, 15)
	for range 4 {
		if err := w.next(); err != nil {
			t.Logf("p's loop: %v", err)
		}
	}
	r.cluster.keeperUp()
	w.catchUp(10)
	r.lacksNone(r.a)
	r.lacksNone(r.b)
}

// A reused sequence whose new message has the old one's nanosecond timestamp and other bytes. Real
// NATS stamps each message anew, so the reader gives every message a timestamp made from its
// sequence alone.
func TestAnchorsCompareMessagesNotTimestamps(t *testing.T) {
	r := newAnchorRig(t, "same-timestamp")
	read := storedReader(t, r.url)
	epoch := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	w := r.writerOver(func() nats.JetStreamContext { return r.js }, func(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
		msg, err := read(ctx, subject, seq)
		msg.Time = epoch.Add(time.Duration(msg.Sequence))
		return msg, err
	})
	r.publish("m", 1, 2)
	w.catchUp(5)
	at2 := r.snapshot()
	r.publish("old", 3, 5)
	w.catchUp(5)
	r.wantRows(fakeBus, 2, 3)
	r.restore(at2)
	r.publish("new", 3, 7)
	if err := w.roundErr(); !errors.Is(err, errStreamRestored) {
		t.Errorf("the round over the reused sequences = %v, want %v", err, errStreamRestored)
	}
	w.catchUp(10)
	r.lacksNone(r.a)
}

// An operator deletes the stream's newest message, at p: no "stream restored" gap, capture goes
// on, and the mark at the deleted sequence stays valid. Running: the same process goes on.
// Restarted: a new process starts before the next mark.
func TestADeletedNewestMessageIsNoRestore(t *testing.T) {
	for _, form := range []string{"running", "restarted"} {
		t.Run(form, func(t *testing.T) {
			r := newAnchorRig(t, "deleted-newest-"+form)
			w := r.writer()
			r.publish("m", 1, 5)
			w.catchUp(5)
			r.deleteMsg(5)
			if form == "restarted" {
				w = r.writer()
				w.mustSetup()
				if v := w.view(); v.p != 5 || v.newest == nil || v.newest.through != 5 {
					t.Fatalf("setup after the delete took p = %d, want the mark at 5", v.p)
				}
			}
			after := r.publish("after", 6, 8)
			if err := w.next(); err != nil {
				t.Fatalf("the step after the delete: %v", err)
			}
			if unstored := r.unstored(r.a, after); len(unstored) > 0 {
				t.Fatalf("capture stopped: %s", anchorSample(unstored))
			}
			if gaps := r.restoredGaps(r.a); len(gaps) > 0 {
				t.Fatalf("the delete was recorded as a restore: %v", gaps)
			}
			r.lacksNone(r.a)
		})
	}
}

// The anchored sequence p = 5 is deleted after a same-id restore to 2 refilled it. Running: the
// writer is frozen across the restore, the new messages and the delete. Stopped: the writer stops
// before the restore and a new process starts after the delete. Control: a delete at p with no
// restore before it.
func TestADeleteAfterARestoreIsStillARestore(t *testing.T) {
	for _, form := range []string{"running", "stopped", "control"} {
		t.Run(form, func(t *testing.T) {
			r := newAnchorRig(t, "delete-after-restore-"+form)
			w := r.writer()
			r.publish("m", 1, 2)
			w.catchUp(5)
			at2 := r.snapshot()
			r.publish("old", 3, 5)
			w.catchUp(5)
			r.wantRows(fakeBus, 2, 3)
			var news []anchorMsg
			if form == "control" {
				r.deleteMsg(5)
				news = r.publish("after", 6, 7)
			} else {
				r.restore(at2)
				news = r.publish("new", 3, 7)
				r.deleteMsg(5)
				news = slices.DeleteFunc(news, func(m anchorMsg) bool { return m.seq == 5 })
			}
			if form == "stopped" {
				w = r.writer()
			}
			w.catchUp(10)
			if unstored := r.unstored(r.a, news); len(unstored) > 0 {
				t.Fatalf("not stored: %s", anchorSample(unstored))
			}
			restored := r.restoredGaps(r.a)
			if form == "control" && len(restored) > 0 {
				t.Fatalf("a delete with no restore was recorded as a restore: %v", restored)
			}
			if form != "control" && !slices.ContainsFunc(restored, func(g fakeGap) bool { return g.First <= 3 && 5 <= g.Last }) {
				t.Fatalf("the restore over 3..5 is not recorded: %v", restored)
			}
			r.lacksNone(r.a)
		})
	}
}

// anchorFlakyJS is the stream's JetStream context with its info reads failing while failing is
// set.
type anchorFlakyJS struct {
	nats.JetStreamContext
	failing *atomic.Bool
}

var errAnchorNATSDown = errors.New("the test fails this NATS read")

func (j anchorFlakyJS) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if j.failing.Load() {
		return nil, errAnchorNATSDown
	}
	return j.JetStreamContext.StreamInfo(stream, opts...)
}

// A first start where no mark ever lands: every insert refused, rounds raise the held seen to 20.
// The writer's NATS reads then fail, the stream is restored under its id to 8 while they fail,
// and they come back, so setup is the first to read the restored stream, with no mark of the key.
// Control: the same with no restore, which writes only [1, F − 1].
func TestTheHeldSeenWithNoMarkGapsARestore(t *testing.T) {
	for _, form := range []string{"restored", "control"} {
		t.Run(form, func(t *testing.T) {
			r := newAnchorRig(t, "held-seen-"+form)
			r.publish("purged", 1, 5)
			r.purgeBelow(6)
			r.publish("old", 6, 8)
			at8 := r.snapshot()
			r.publish("old", 9, 20)
			r.a.refuseInserts()
			r.b.refuseInserts()
			read := storedReader(t, r.url)
			var failing atomic.Bool
			w := r.writerOver(func() nats.JetStreamContext { return anchorFlakyJS{JetStreamContext: r.js, failing: &failing} }, func(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
				if failing.Load() {
					return bus.StoredMessage{}, errAnchorNATSDown
				}
				return read(ctx, subject, seq)
			})
			w.mustSetup()
			if out := w.mustRound(); out.read != 15 || out.mark != noMark {
				t.Fatalf("the round with every insert refused = %+v, want 15 rows read and no mark", out)
			}
			if seen := w.view().seen[r.key()].seq; seen != 20 {
				t.Fatalf("the held seen is %d, want 20", seen)
			}
			r.wantRows(fakeBus)
			r.wantRows(fakeMarks)
			failing.Store(true)
			if err := w.next(); !errors.Is(err, errAnchorNATSDown) {
				t.Fatalf("the round with NATS reads failing = %v, want %v", err, errAnchorNATSDown)
			}
			if err := w.next(); !errors.Is(err, errAnchorNATSDown) {
				t.Fatalf("setup with NATS reads failing = %v, want %v", err, errAnchorNATSDown)
			}
			if form == "restored" {
				r.restore(at8)
			}
			failing.Store(false)
			w.mustSetup()
			r.a.takeInserts()
			r.b.takeInserts()
			w.catchUp(10)
			r.lacksNone(r.a)
			if form == "control" {
				gaps := r.a.gapsFinal()
				if len(gaps) != 1 || gaps[0].First != 1 || gaps[0].Last != 5 || !strings.HasPrefix(gaps[0].Reason, reasonBeforeStore) {
					t.Fatalf("gaps = %v, want only [1, 5] %q", gaps, reasonBeforeStore)
				}
			}
		})
	}
}

// anchorStoredWithin fails the test unless every message of msgs is in replica's events.bus
// within bound iterations, each a tail round and then a step of p's loop, as the two loops
// interleave.
func anchorStoredWithin(t *testing.T, r *anchorRig, w *anchorWriter, replica *fakeReplica, msgs []anchorMsg, bound int) {
	t.Helper()
	for i := range bound {
		w.tailNext()
		if err := w.next(); err != nil {
			t.Logf("p's loop: %v", err)
		}
		if len(r.unstored(replica, msgs)) == 0 {
			t.Logf("stored after %d of %d iterations", i+1, bound)
			return
		}
	}
	unstored := r.unstored(replica, msgs)
	t.Fatalf("%d of %d messages not stored within %d iterations: %s", len(unstored), len(msgs), bound, anchorSample(unstored))
}

// anchorBacklog leaves the writer catching up a backlog: old-1..at published, the snapshot at at,
// old-at+1..last published, setup with the tail started at last, and one round of p, so p = 256
// and the tail's q = last.
func anchorBacklog(t *testing.T, id string, at, last int) (*anchorRig, *anchorWriter, testnats.StreamSnapshot) {
	r := newAnchorRig(t, id)
	r.publish("old", 1, at)
	snapshot := r.snapshot()
	r.publish("old", at+1, last)
	w := r.writer()
	w.mustSetup()
	w.mustRound()
	r.wantRows(fakeBus, fetchBatch)
	if v := w.view(); v.p != fetchBatch || !v.tail.running || v.tail.q != uint64(last) {
		t.Errorf("catching up: p = %d, tail running %v at %d, want p 256 and a tail at %d", v.p, v.tail.running, v.tail.q, last)
	}
	return r, w, snapshot
}

// The backlog below the restore point in these cases stands for 2 × 60 × R messages, R being the
// writer's storing rate, one batch per round: it is at least eight batches above p. The bound of
// four iterations, half of those batches, stands for the 60 s of R1.
const anchorBound = 4

// A same-id restore during a catch-up with quorum working: p = 256 is more than eight batches
// below the restore point, 2500, which is within one batch below the tail's q, 2600; new messages
// follow at the reused sequences. Control: the same catch-up with no restore.
func TestARestoreDuringACatchUpStoresTheNewMessagesFirst(t *testing.T) {
	for _, form := range []string{"restored", "control"} {
		t.Run(form, func(t *testing.T) {
			r, w, at2500 := anchorBacklog(t, "catch-up-"+form, 2500, 2600)
			var news []anchorMsg
			if form == "restored" {
				r.restore(at2500)
				news = r.publish("new", 2501, 2550)
			} else {
				news = r.publish("new", 2601, 2650)
			}
			anchorStoredWithin(t, r, w, r.a, news, anchorBound)
			w.catchUp(60)
			r.lacksNone(r.a)
			r.lacksNone(r.b)
		})
	}
}

// A tail runs over a backlog of more than eight batches while 128 messages, half a batch, are
// published before each tail round; setup runs twice, as the round loop runs it after a ClickHouse
// error, with the stream unchanged. Each message published must be stored within the bound.
// Control: the same run with no setup.
func TestSetupLeavesARunningTailWhereItIs(t *testing.T) {
	for _, form := range []string{"setups", "control"} {
		t.Run(form, func(t *testing.T) {
			r, w, _ := anchorBacklog(t, "setup-tail-"+form, 2600, 2600)
			const iterations = 8
			published := make([][]anchorMsg, iterations)
			for i := range iterations {
				published[i] = r.publish(fmt.Sprintf("during%d", i), 1, fetchBatch/2)
				if form == "setups" && (i == 1 || i == 3) {
					w.mustSetup()
				}
				w.tailNext()
				if err := w.next(); err != nil {
					t.Logf("p's loop: %v", err)
				}
				if j := i - anchorBound + 1; j >= 0 {
					if unstored := r.unstored(r.a, published[j]); len(unstored) > 0 {
						t.Fatalf("published in iteration %d, not stored by the end of iteration %d: %s", j+1, i+1, anchorSample(unstored))
					}
				}
			}
			w.catchUp(60)
			r.lacksNone(r.a)
		})
	}
}

// The tail's restart with quorum working: a backlog p = 256 to q = 3000; a same-id restore to
// 2400, well below q, so the tail's anchor changes; new-2401..2500 at the reused sequences. They
// are stored within the bound, and the range the restart jumped over is stored too. Control: the
// same backlog with no anchor change.
func TestTheTailRestartStoresTheNewMessagesFirst(t *testing.T) {
	for _, form := range []string{"restored", "control"} {
		t.Run(form, func(t *testing.T) {
			r, w, at2400 := anchorBacklog(t, "tail-restart-"+form, 2400, 3000)
			var news []anchorMsg
			if form == "restored" {
				r.restore(at2400)
				news = r.publish("new", 2401, 2500)
			} else {
				news = r.publish("new", 3001, 3100)
			}
			anchorStoredWithin(t, r, w, r.a, news, anchorBound)
			w.catchUp(60)
			r.lacksNone(r.a)
			r.lacksNone(r.b)
		})
	}
}

// anchorQuorumless is the outage without quorum: the second down for the whole case, so rule 7
// stores every row on the first and no mark lands. p stays at 10; the tail, started at the failed
// batch's b = 20, stores 21..600. With restore, the stream is then restored under its id to 300,
// between p and the tail's q, and new-301..400 follow at the reused sequences, inside the range
// the tail's restart jumps over; without it, new-601..700 follow.
func anchorQuorumless(t *testing.T, id string, restore bool) (*anchorRig, *anchorWriter, []anchorMsg) {
	r := newAnchorRig(t, id)
	w := r.writer()
	r.publish("m", 1, 10)
	w.catchUp(5)
	r.wantRows(fakeBus, 10)
	marks := len(r.storedRows(fakeMarks))
	r.b.down()
	r.publish("old", 11, 20)
	if out := w.mustRound(); !out.missed || out.read != 10 {
		t.Fatalf("the round with the second down = %+v, want 10 rows read and the quorum missed", out)
	}
	r.publish("old", 21, 300)
	at300 := r.snapshot()
	r.publish("old", 301, 600)
	for range 4 {
		w.tailNext()
	}
	if v := w.view(); v.p != 10 || v.tail.q != 600 {
		t.Fatalf("without quorum: p = %d, tail's q = %d, want 10 and 600", v.p, v.tail.q)
	}
	r.wantRows(fakeBus, 10, 10, fetchBatch, fetchBatch, 600-20-2*fetchBatch)
	var news []anchorMsg
	if restore {
		r.restore(at300)
		news = r.publish("new", 301, 400)
	} else {
		news = r.publish("new", 601, 700)
	}
	t.Cleanup(func() {
		if got := len(r.storedRows(fakeMarks)); got != marks {
			t.Errorf("%d marks landed while the second was down", got-marks)
		}
	})
	return r, w, news
}

// The bound of the cases without quorum: one tail round, at most 10 s apart, then one window of
// the re-read, both well within R1's 60 s.
const anchorQuorumlessBound = 2

// A same-id restore while quorum fails, p < restore point < q, the second never back: the new
// messages at the reused sequences are stored on the first within the bound.
func TestARestoreWhileQuorumFailsStoresTheReusedSequences(t *testing.T) {
	r, w, news := anchorQuorumless(t, "restore-no-quorum", true)
	anchorStoredWithin(t, r, w, r.a, news, anchorQuorumlessBound)
	r.lacksNone(r.a)
}

// The tail's restart with quorum failing across the change, the restore point below the old q:
// the new messages at the reused sequences are stored within the bound. Control: the same outage
// with no anchor change.
func TestTheTailRestartWithoutQuorumStoresTheReusedSequences(t *testing.T) {
	for _, form := range []string{"restored", "control"} {
		t.Run(form, func(t *testing.T) {
			r, w, news := anchorQuorumless(t, "tail-restart-no-quorum-"+form, form == "restored")
			anchorStoredWithin(t, r, w, r.a, news, anchorQuorumlessBound)
			r.lacksNone(r.a)
		})
	}
}
