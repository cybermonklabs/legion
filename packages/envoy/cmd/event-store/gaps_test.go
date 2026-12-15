//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// These tests drive the writer over the fake replicas through the gaps it records (expiry,
// deletes, a stream restore found while inserts fail, a failover, and what a gap row's reason says
// about its count), the merged read of the capture filters, the tail while p's loop is held, the
// settings of every insert, and what the writer trusts of an address.

const (
	// gapSubject is a subject the writer captures.
	gapSubject = "notifications.legion.g.state"
	// gapUncaptured is a subject the notification stream carries and the writer does not capture.
	gapUncaptured = "notifications.ci.g.job"
	// gapAddedFilter is the filter of a writer that captures one family more, and the subject a
	// fully captured stream gains outside the writer's filters.
	gapAddedFilter = "notifications.ci.>"
	// gapWait bounds a wait for what the writer's own loops do.
	gapWait = 15 * time.Second
)

// gapTiming is the writer's timing with every wait the fakes would make long cut short.
func gapTiming() timing {
	tm := defaultTiming()
	tm.quorumTimeout = 100 * time.Millisecond
	tm.roundPace = 20 * time.Millisecond
	tm.setupRetry = 20 * time.Millisecond
	tm.catchUpRetry = 20 * time.Millisecond
	tm.tailPace = 20 * time.Millisecond
	return tm
}

// gapFilters are the capture filters with one family added.
func gapFilters() []string { return append(slices.Clone(captureFilters), gapAddedFilter) }

// gapMsg is a message a test published: its payload and its sequence in the stream.
type gapMsg struct {
	raw string
	seq uint64
}

// gapWithout is msgs less those at seqs.
func gapWithout(msgs []gapMsg, seqs ...uint64) []gapMsg {
	return slices.DeleteFunc(slices.Clone(msgs), func(m gapMsg) bool { return slices.Contains(seqs, m.seq) })
}

// gapFrom is the messages of msgs at seq or above.
func gapFrom(msgs []gapMsg, seq uint64) []gapMsg {
	return slices.DeleteFunc(slices.Clone(msgs), func(m gapMsg) bool { return m.seq < seq })
}

// gapInfoCounter is the JetStream context the writers read the stream's info through; it counts
// the info reads that ask for the stream's deleted details.
type gapInfoCounter struct {
	nats.JetStreamContext
	mu      sync.Mutex
	details int
}

func (c *gapInfoCounter) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	for _, opt := range opts {
		if request, ok := opt.(*nats.StreamInfoRequest); ok && request.DeletedDetails {
			c.mu.Lock()
			c.details++
			c.mu.Unlock()
		}
	}
	return c.JetStreamContext.StreamInfo(stream, opts...)
}

func (c *gapInfoCounter) detailReads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.details
}

// gapRig is one test's notification stream and two fake replicas, the first listed first.
type gapRig struct {
	t       *testing.T
	ctx     context.Context
	url     string
	nc      *nats.Conn
	js      nats.JetStreamContext
	infos   *gapInfoCounter
	id      string
	cluster *fakeCluster
	a, b    *fakeReplica
}

// newGapRig makes the notification stream carrying subjects, notifications.> when none is named,
// in a NATS account no other test uses.
func newGapRig(t *testing.T, subjects ...string) *gapRig {
	t.Helper()
	if len(subjects) == 0 {
		subjects = []string{"notifications.>"}
	}
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	cluster := newFakeCluster(t)
	r := &gapRig{t: t, ctx: ctx, url: url, nc: nc, js: js, infos: &gapInfoCounter{JetStreamContext: js}, id: "gaps-1", cluster: cluster, a: cluster.replica("first"), b: cluster.replica("second")}
	r.addStream(subjects)
	return r
}

// addStream creates the stream in memory under the rig's id: a file stream deleted and created
// again at once under its name sometimes fails to create its store.
func (r *gapRig) addStream(subjects []string) {
	r.t.Helper()
	if _, err := r.js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: subjects, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: r.id}}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *gapRig) key() string { return streamKey(streamName, r.id) }

// writer is a new writer process with filters over the replicas, in that order.
func (r *gapRig) writer(filters []string, replicas ...*fakeReplica) *writer {
	r.t.Helper()
	tm := gapTiming()
	urls := make([]string, len(replicas))
	for i, replica := range replicas {
		urls[i] = replica.URL()
	}
	stream := natsStream{name: streamName, js: func() nats.JetStreamContext { return r.infos }, get: storedReader(r.t, r.url)}
	return newWriter(stream, filters, newClickhouse(urls, "", "", tm), tm)
}

// publish publishes prefix-first to prefix-last on subject, prefix-i at sequence i.
func (r *gapRig) publish(subject, prefix string, first, last int) []gapMsg {
	r.t.Helper()
	var msgs []gapMsg
	for i := first; i <= last; i++ {
		raw := fmt.Sprintf("%s-%d", prefix, i)
		ack, err := r.js.Publish(subject, []byte(raw))
		if err != nil {
			r.t.Fatal(err)
		}
		if ack.Sequence != uint64(i) {
			r.t.Fatalf("%s was published at sequence %d; want %d", raw, ack.Sequence, i)
		}
		msgs = append(msgs, gapMsg{raw: raw, seq: ack.Sequence})
	}
	return msgs
}

func (r *gapRig) info() *nats.StreamInfo {
	r.t.Helper()
	info, err := r.js.StreamInfo(streamName)
	if err != nil {
		r.t.Fatal(err)
	}
	return info
}

// purgeBelow removes every message below seq, as an expiry does.
func (r *gapRig) purgeBelow(seq uint64) {
	r.t.Helper()
	if err := r.js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: seq}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *gapRig) deleteMsg(seq uint64) {
	r.t.Helper()
	if err := r.js.DeleteMsg(streamName, seq); err != nil {
		r.t.Fatal(err)
	}
}

// setSubjects changes the subjects the stream carries; its id and created time stay.
func (r *gapRig) setSubjects(subjects ...string) {
	r.t.Helper()
	config := r.info().Config
	config.Subjects = subjects
	if _, err := r.js.UpdateStream(&config); err != nil {
		r.t.Fatal(err)
	}
}

// recreate deletes the stream and creates it again with its subjects under id: a new key,
// sequences from 1.
func (r *gapRig) recreate(id string) {
	r.t.Helper()
	subjects := r.info().Config.Subjects
	if err := r.js.DeleteStream(streamName); err != nil {
		r.t.Fatal(err)
	}
	r.id = id
	r.addStream(subjects)
}

// restore restores the stream under its id from snapshot, which changes its created time.
func (r *gapRig) restore(snapshot testnats.StreamSnapshot) {
	r.t.Helper()
	before := r.info().Created
	restoreStream(r.t, r.nc, r.js, snapshot)
	if after := r.info().Created; after.Equal(before) {
		r.t.Fatalf("the restore kept the stream's created time %s", before)
	}
}

func (r *gapRig) setup(w *writer) {
	r.t.Helper()
	if err := w.setup(r.ctx); err != nil {
		r.t.Fatalf("setup: %v", err)
	}
}

func (r *gapRig) round(w *writer) roundOutcome {
	r.t.Helper()
	out, err := w.round(r.ctx)
	if err != nil {
		r.t.Fatalf("round: %v", err)
	}
	return out
}

// serve runs the writer's two loops, as the command does, until the returned stop.
func (r *gapRig) serve(w *writer) (stop func()) {
	ctx, cancel := context.WithCancel(r.ctx)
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
	r.t.Cleanup(stop)
	return stop
}

// gapOf is a gap row of key as a mark's gap canary names it.
func gapOf(key string, first, last uint64, reason string) string {
	return fakeGap{Stream: key, First: first, Last: last, Reason: reason}.key()
}

// gapRowsOn is each events.gaps FINAL row on rep as a mark's gap canary names it, sorted.
func gapRowsOn(rep *fakeReplica) []string {
	var rows []string
	for _, g := range rep.gapsFinal() {
		rows = append(rows, g.key())
	}
	slices.Sort(rows)
	return rows
}

// requireGapsOn fails the test unless rep's events.gaps FINAL holds exactly want.
func (r *gapRig) requireGapsOn(what string, rep *fakeReplica, want ...string) {
	r.t.Helper()
	want = slices.Sorted(slices.Values(want))
	if got := gapRowsOn(rep); !slices.Equal(got, want) {
		r.t.Fatalf("%s: %s holds the gap rows %q; want %q", what, rep.name, got, want)
	}
}

// requireGaps is requireGapsOn on each replica.
func (r *gapRig) requireGaps(what string, want ...string) {
	r.t.Helper()
	r.requireGapsOn(what, r.a, want...)
	r.requireGapsOn(what, r.b, want...)
}

// gapUnheld is the payload of each of msgs that rep's events.bus FINAL lacks.
func gapUnheld(rep *fakeReplica, msgs []gapMsg) []string {
	held := rep.raws()
	var unheld []string
	for _, m := range msgs {
		if held[m.raw] == 0 {
			unheld = append(unheld, m.raw)
		}
	}
	return unheld
}

// gapSample is the first few of names, and how many more there are.
func gapSample(names []string) string {
	if len(names) <= 6 {
		return strings.Join(names, " ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:6], " "), len(names)-6)
}

// requireStoredOn fails the test unless rep holds each of msgs in events.bus FINAL.
func (r *gapRig) requireStoredOn(what string, rep *fakeReplica, msgs []gapMsg) {
	r.t.Helper()
	if unheld := gapUnheld(rep, msgs); len(unheld) > 0 {
		r.t.Fatalf("%s: %s lacks %d messages in events.bus: %s", what, rep.name, len(unheld), gapSample(unheld))
	}
}

// requireStored is requireStoredOn on each replica.
func (r *gapRig) requireStored(what string, msgs []gapMsg) {
	r.t.Helper()
	r.requireStoredOn(what, r.a, msgs)
	r.requireStoredOn(what, r.b, msgs)
}

// requireNoneLackingOn fails the test unless rep holds each of msgs in events.bus FINAL or inside
// a gap row of key.
func (r *gapRig) requireNoneLackingOn(what string, rep *fakeReplica, key string, msgs []gapMsg) {
	r.t.Helper()
	held, gaps := rep.raws(), rep.gapsFinal()
	var lacking []string
	for _, m := range msgs {
		inGap := slices.ContainsFunc(gaps, func(g fakeGap) bool { return g.Stream == key && g.First <= m.seq && m.seq <= g.Last })
		if held[m.raw] == 0 && !inGap {
			lacking = append(lacking, m.raw)
		}
	}
	if len(lacking) > 0 {
		r.t.Fatalf("%s: %s holds neither the row nor a gap of %s over %d messages: %s", what, rep.name, key, len(lacking), gapSample(lacking))
	}
}

// insertSummary is each insert as "<replica> quorum <n> rows <n> code <n>", sorted, so inserts
// sent to every address at once compare whatever order they arrived in.
func insertSummary(inserts []fakeInsert) []string {
	var summary []string
	for _, in := range inserts {
		summary = append(summary, fmt.Sprintf("%s quorum %d rows %d code %d", in.Replica, in.Quorum, in.Rows, in.Code))
	}
	slices.Sort(summary)
	return summary
}

// requireLanded fails the test unless inserts are one quorum insert of rows rows that landed: the
// case relies on that read being one batch.
func (r *gapRig) requireLanded(what string, inserts []fakeInsert, rows int) {
	r.t.Helper()
	if len(inserts) != 1 || inserts[0].Quorum == 0 || inserts[0].Code != 0 || inserts[0].Rows != rows {
		r.t.Fatalf("%s: the writer sent the events.bus inserts %q; want one quorum insert of %d rows that landed", what, insertSummary(inserts), rows)
	}
}

// requireMarked fails the test unless the round appended its own mark through through, and that
// mark, the writer's newest, names each of canaries.
func requireMarked(t *testing.T, w *writer, out roundOutcome, through uint64, canaries ...string) {
	t.Helper()
	newest := w.view().newest
	if out.mark != roundMark || out.through != through || newest == nil || newest.through != through {
		t.Fatalf("the round appended %q through %d and the newest mark is %+v; want a round mark through %d", out.mark, out.through, newest, through)
	}
	for _, canary := range canaries {
		if !slices.Contains(newest.canaries, canary) {
			t.Fatalf("the round's mark names the canaries %q; want %q among them", newest.canaries, canary)
		}
	}
}

// A message the stream no longer holds when the round's get reaches it is inside a gap row that
// the round's mark claims: one deleted before the round; one deleted between the round's first
// info and its get, where the deleted details are read only because the second info's span and
// message count differ; and messages that expire while a catch-up from the expiry edge reads.
func TestAMessageGoneBeforeItsGetIsInAGap(t *testing.T) {
	t.Parallel()
	t.Run("deleted before the round", func(t *testing.T) {
		t.Parallel()
		r := newGapRig(t)
		w := r.writer(captureFilters, r.a, r.b)
		r.publish(gapSubject, "g", 1, 5)
		r.setup(w)
		requireMarked(t, w, r.round(w), 5)
		r.requireGaps("a round with nothing deleted")
		msgs := r.publish(gapSubject, "g", 6, 10)
		r.deleteMsg(8)
		before := len(r.cluster.inserts(fakeBus))
		out := r.round(w)
		r.requireLanded("the round over 6..10", r.cluster.inserts(fakeBus)[before:], 4)
		gap := gapOf(r.key(), 8, 8, reasonDeleted+endingCountUnknown)
		r.requireGaps("a message deleted before the round", gap)
		requireMarked(t, w, out, 10, gap)
		r.requireStored("a message deleted before the round", gapWithout(msgs, 8))
	})
	t.Run("deleted between the info and its get", func(t *testing.T) {
		t.Parallel()
		r := newGapRig(t)
		w := r.writer(captureFilters, r.a, r.b)
		r.publish(gapSubject, "g", 1, 5)
		r.setup(w)
		requireMarked(t, w, r.round(w), 5)
		if n := r.infos.detailReads(); n != 0 {
			t.Fatalf("setup and a round over a stream with no deleted message read its deleted details %d times; want none", n)
		}
		msgs := r.publish(gapSubject, "g", 6, 10)
		deleted := false
		w.hooks.beforeGet = func(_ context.Context, at getPoint) {
			if at.loop == loopRound && at.seq == 8 && !deleted {
				deleted = true
				r.deleteMsg(8)
			}
		}
		before := len(r.cluster.inserts(fakeBus))
		out := r.round(w)
		if !deleted {
			t.Fatal("the round sent no get from 8: the case judges nothing")
		}
		r.requireLanded("the round over 6..10", r.cluster.inserts(fakeBus)[before:], 4)
		gap := gapOf(r.key(), 8, 8, reasonDeleted+endingCountUnknown)
		r.requireGaps("a message deleted between the round's first info and its get", gap)
		requireMarked(t, w, out, 10, gap)
		if n := r.infos.detailReads(); n != 1 {
			t.Fatalf("the round whose second info showed one message fewer than its span read the deleted details %d times; want once", n)
		}
		r.requireStored("a message deleted during the read", gapWithout(msgs, 8))
	})
	t.Run("expired during a catch-up from the expiry edge", func(t *testing.T) {
		t.Parallel()
		r := newGapRig(t)
		w := r.writer(captureFilters, r.a, r.b)
		r.publish(gapSubject, "g", 1, 5)
		r.setup(w)
		requireMarked(t, w, r.round(w), 5)
		msgs := r.publish(gapSubject, "g", 6, 30)
		r.purgeBelow(12)
		expired := false
		w.hooks.beforeGet = func(_ context.Context, at getPoint) {
			if at.loop == loopRound && at.seq == 12 && !expired {
				expired = true
				r.purgeBelow(15)
			}
		}
		before := len(r.cluster.inserts(fakeBus))
		out := r.round(w)
		if !expired {
			t.Fatal("the round sent no get from 12: the case judges nothing")
		}
		r.requireLanded("the round from the expiry edge", r.cluster.inserts(fakeBus)[before:], 16)
		during := gapOf(r.key(), 12, 14, reasonExpired+endingCountUnknown)
		r.requireGaps("messages that expired before the round and while it read", gapOf(r.key(), 6, 11, reasonExpired+endingCountUnknown), during)
		requireMarked(t, w, out, 30, during)
		r.requireStored("a catch-up from the expiry edge", gapFrom(msgs, 15))
	})
}

// The merged read ends its batch at a filter's failed get: b is the last message taken, below
// that filter's next unread message, so the round's mark claims nothing the filter has not
// returned, and the next round reads it.
func TestAFailedGetEndsTheBatchBelowThatFiltersNextMessage(t *testing.T) {
	t.Parallel()
	r := newGapRig(t)
	w := r.writer(captureFilters, r.a, r.b)
	const legion, dispatch, github = "notifications.legion.g.state", "notifications.dispatch.g.task", "notifications.github.g.pull"
	var msgs []gapMsg
	for i, subject := range []string{legion, dispatch, legion, dispatch, github, legion, dispatch} {
		msgs = append(msgs, r.publish(subject, "m", i+1, i+1)...)
	}
	get := w.stream.get
	failed := false
	w.stream.get = func(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
		if subject == "notifications.dispatch.>" && seq == 3 && !failed {
			failed = true
			return bus.StoredMessage{}, errors.New("the stored-message get was refused")
		}
		return get(ctx, subject, seq)
	}
	r.setup(w)
	before := len(r.cluster.inserts(fakeBus))
	out := r.round(w)
	if !failed {
		t.Fatal("the round sent no dispatch get from 3: the case judges nothing")
	}
	if !out.failed || out.read != 2 {
		t.Fatalf("the round whose dispatch get after m-2 failed read %d (failed %v); want it to end with m-1 and m-2", out.read, out.failed)
	}
	requireMarked(t, w, out, 2)
	r.requireLanded("the round with the failed get", r.cluster.inserts(fakeBus)[before:], 2)
	before = len(r.cluster.inserts(fakeBus))
	requireMarked(t, w, r.round(w), 7)
	r.requireLanded("the round after the failed get", r.cluster.inserts(fakeBus)[before:], 5)
	r.requireStored("a merged read with a failed get", msgs)
}

// A capture filter added to a key with marks: no mark of the old filters is valid, so setup starts
// below the stream's first sequence with the gap "capture filters changed" there, and the added
// family's retained messages are stored.
func TestAnAddedFilterStoresItsRetainedMessagesAndRecordsTheChange(t *testing.T) {
	t.Parallel()
	r := newGapRig(t)
	old := r.writer(captureFilters, r.a, r.b)
	msgs := r.publish(gapSubject, "l", 1, 3)
	added := r.publish(gapUncaptured, "c", 4, 6)
	msgs = append(msgs, r.publish(gapSubject, "l", 7, 8)...)
	r.setup(old)
	if out := r.round(old); out.through != 8 || out.read != 5 {
		t.Fatalf("the writer of three filters read %d through %d; want 5 through 8", out.read, out.through)
	}
	if unheld := gapUnheld(r.a, added); len(unheld) != len(added) {
		t.Fatalf("the writer of three filters stored %d of the added family's messages: the case judges nothing", len(added)-len(unheld))
	}
	r.purgeBelow(3)
	w := r.writer(gapFilters(), r.a, r.b)
	r.setup(w)
	if p := w.view().p; p != 2 {
		t.Fatalf("setup with a filter added started at %d; want 2, below the stream's first sequence", p)
	}
	before := len(r.cluster.inserts(fakeBus))
	out := r.round(w)
	r.requireLanded("the first round with the filter added", r.cluster.inserts(fakeBus)[before:], 6)
	r.requireGaps("a filter added", gapOf(r.key(), 1, 2, reasonFiltersChanged+endingCountUnknown))
	requireMarked(t, w, out, 8)
	r.requireStored("the added family's retained messages", added)
	r.requireStored("the messages the stream still holds", gapFrom(msgs, 3))
}

// "Marks, but none valid" with the marks' seen below the stream's first sequence: the messages
// seen and not read have expired, so setup writes the gap below the first sequence and no
// "stream restored" gap from the highest mark whose canaries are present to that seen.
func TestNoValidMarkWithItsSeenBelowTheFirstSequenceWritesNoRestoreGap(t *testing.T) {
	t.Parallel()
	r := newGapRig(t)
	old := r.writer(captureFilters, r.a, r.b)
	r.publish(gapSubject, "g", 1, 300)
	r.setup(old)
	before := len(r.cluster.inserts(fakeBus))
	out := r.round(old)
	r.requireLanded("the round over 300 messages", r.cluster.inserts(fakeBus)[before:], 256)
	if newest := old.view().newest; out.mark != roundMark || newest == nil || newest.through != 256 || newest.seen != 300 {
		t.Fatalf("the round appended %q, newest mark %+v; want a mark through 256 with seen 300", out.mark, newest)
	}
	msgs := r.publish(gapSubject, "g", 301, 340)
	r.purgeBelow(320)
	w := r.writer(gapFilters(), r.a, r.b)
	r.setup(w)
	r.requireGaps("setup over marks of other filters whose seen 300 is below the first sequence 320", gapOf(r.key(), 1, 319, reasonFiltersChanged+endingCountUnknown))
	if p := w.view().p; p != 319 {
		t.Fatalf("setup started at %d; want 319", p)
	}
	requireMarked(t, w, r.round(w), 340)
	r.requireStored("the messages the stream still holds", gapFrom(msgs, 320))
}

// A failover onto the replica that missed parts the dead one held: the second stopped fetching
// and refused inserts, so a batch read then is on the first alone and no mark claims it. The first
// is lost and a writer on the second alone starts from the mark both held. Neither of its two
// setups writes a gap row, and it reads that batch from the stream again.
func TestAFailoverOntoAReplicaThatMissedPartsWritesNoGap(t *testing.T) {
	t.Parallel()
	r := newGapRig(t)
	w := r.writer(captureFilters, r.a, r.b)
	early := r.publish(gapSubject, "g", 1, 5)
	r.setup(w)
	requireMarked(t, w, r.round(w), 5)
	r.b.stopFetches()
	r.b.refuseInserts()
	late := r.publish(gapSubject, "g", 6, 10)
	before := len(r.cluster.inserts(fakeBus))
	if out := r.round(w); out.mark != noMark {
		t.Fatalf("the round the second could not take appended %q; want no mark", out.mark)
	}
	want := []string{"first quorum 0 rows 5 code 0", "first quorum 2 rows 5 code 319", "second quorum 0 rows 5 code 252"}
	if got := insertSummary(r.cluster.inserts(fakeBus)[before:]); !slices.Equal(got, want) {
		t.Fatalf("the round the second could not take sent the events.bus inserts %q; want %q", got, want)
	}
	if unheld := gapUnheld(r.b, late); len(unheld) != len(late) {
		t.Fatalf("the second holds %d of g-6..g-10 before the failover: the case judges nothing", len(late)-len(unheld))
	}
	r.a.down()
	r.b.startFetches()
	r.b.takeInserts()
	r.purgeBelow(6)
	failover := r.writer(captureFilters, r.b)
	for i := range 2 {
		r.setup(failover)
		r.round(failover)
		r.requireGapsOn(fmt.Sprintf("setup %d on the second", i+1), r.b)
	}
	if v := failover.view(); v.p != 10 {
		t.Fatalf("the writer on the second is at %d; want 10", v.p)
	}
	r.requireStoredOn("after the failover", r.b, append(slices.Clone(early), late...))
}

// A stream restore found while the first replica refuses inserts and does not fetch events.bus
// and events.gaps: the round writes the gap "stream restored" under rule 7, the setup after it
// writes the same row again under rule 7, and the round after the first recovers inserts it with
// quorum. Two more setups add no row: events.gaps FINAL holds the one row on each replica. An
// older "no insert lands" mark records a seen above every later mark's, and setup takes that
// seen from the chosen mark and the marks newer than it only.
func TestARestoreFoundWhileTheFirstRefusesInsertsIsOneGapRow(t *testing.T) {
	t.Parallel()
	r := newGapRig(t)
	w := r.writer(captureFilters, r.a, r.b)
	first := r.publish(gapSubject, "g", 1, 2)
	r.setup(w)
	requireMarked(t, w, r.round(w), 2)
	snapshot := snapshotStream(t, r.nc)
	r.a.refuseInserts(fakeBus, fakeGaps)
	r.a.stopFetches(fakeBus, fakeGaps)
	r.publish(gapSubject, "old", 3, 9)
	if out := r.round(w); out.mark != noInsertMark {
		t.Fatalf("the round over old-3..old-9 appended %q; want the \"no insert lands\" mark recording seen 9", out.mark)
	}
	if newest := w.view().newest; newest == nil || newest.through != 2 || newest.seen != 9 {
		t.Fatalf("the newest mark is %+v; want one through 2 with seen 9", newest)
	}
	r.restore(snapshot)
	fresh := r.publish(gapSubject, "new", 3, 7)
	if _, err := w.round(r.ctx); !errors.Is(err, errStreamRestored) {
		t.Fatalf("the round after the restore returned %v; want %v", err, errStreamRestored)
	}
	r.setup(w)
	gap := gapOf(r.key(), 3, 9, reasonRestored+endingCountUnknown)
	r.requireGapsOn("rule 7 while the first refuses", r.b, gap)
	r.a.takeInserts(fakeBus, fakeGaps)
	r.a.startFetches(fakeBus, fakeGaps)
	requireMarked(t, w, r.round(w), 7, gap)
	for i := range 2 {
		r.setup(w)
		r.round(w)
		r.requireGaps(fmt.Sprintf("setup %d after the gap landed", i+1), gap)
	}
	var plain, landed int
	for _, in := range r.cluster.inserts(fakeGaps) {
		switch {
		case in.Quorum == 0 && in.Code == 0 && in.Replica == r.b.name:
			plain++
		case in.Quorum > 0 && in.Code == 0:
			landed++
		}
	}
	if plain < 2 || landed != 1 {
		t.Fatalf("the writer stored the gap row %d times without quorum on the second and landed %d gap inserts with quorum; want at least 2 (the round and setup, under rule 7) and 1", plain, landed)
	}
	r.requireStored("every message the stream holds", append(slices.Clone(first), fresh...))
}

// A replica down past a shortened retention: rule 7 stores the rows on the first, the expiry gap
// found while those rows are stored above p says "expired while quorum failed; rows may be
// stored", no mark lands while the second is listed, and marks resume once its address is
// removed. The stale-marks alert is not this package's: it runs once its rule lands.
func TestAReplicaDownPastRetentionRecordsThatRowsMayBeStored(t *testing.T) {
	t.Parallel()
	r := newGapRig(t)
	w := r.writer(captureFilters, r.a, r.b)
	msgs := r.publish(gapSubject, "g", 1, 5)
	r.setup(w)
	requireMarked(t, w, r.round(w), 5)
	r.b.down()
	msgs = append(msgs, r.publish(gapSubject, "g", 6, 10)...)
	before := len(r.cluster.inserts(fakeBus))
	if out := r.round(w); out.mark != noMark {
		t.Fatalf("a round with the second down appended %q; want no mark", out.mark)
	}
	want := []string{"first quorum 0 rows 5 code 0", "first quorum 2 rows 5 code 285"}
	if got := insertSummary(r.cluster.inserts(fakeBus)[before:]); !slices.Equal(got, want) {
		t.Fatalf("a round with the second down sent the events.bus inserts %q; want %q", got, want)
	}
	r.purgeBelow(9)
	msgs = append(msgs, r.publish(gapSubject, "g", 11, 12)...)
	if out := r.round(w); out.mark != noMark {
		t.Fatalf("the round after the retention passed appended %q; want no mark", out.mark)
	}
	gap := gapOf(r.key(), 6, 8, reasonExpiredNoQuorum)
	if rows := gapRowsOn(r.a); !slices.Contains(rows, gap) {
		t.Fatalf("the first holds the gap rows %q; want %q", rows, gap)
	}
	r.requireStoredOn("rule 7 with the second down", r.a, gapFrom(msgs, 6))
	for _, m := range r.a.marksFinal() {
		if m.Stream == r.key() && m.Through > 5 {
			t.Fatalf("a mark through %d landed while the second was down", m.Through)
		}
	}
	removed := r.writer(captureFilters, r.a)
	r.setup(removed)
	requireMarked(t, removed, r.round(removed), 12)
	r.requireNoneLackingOn("marks resumed", r.a, r.key(), msgs)
}

// A short spell with no route right after step 2.4 found an expiry: every insert on every address
// is refused for one round, so the expiry gap lands nowhere and p stays below it. The expiry
// grows before inserts are allowed again: the held gap's last sequence is raised, one row covers
// the whole range, and it lands before the mark that passes it.
func TestANoRouteRoundDuringAnExpiryLeavesPBelowTheGap(t *testing.T) {
	t.Parallel()
	r := newGapRig(t)
	w := r.writer(captureFilters, r.a, r.b)
	r.publish(gapSubject, "g", 1, 5)
	r.setup(w)
	requireMarked(t, w, r.round(w), 5)
	msgs := r.publish(gapSubject, "g", 6, 20)
	r.purgeBelow(10)
	r.a.refuseInserts()
	r.b.refuseInserts()
	spell := len(r.cluster.inserts(""))
	if out := r.round(w); out.mark != noMark {
		t.Fatalf("the round with no route appended %q; want no mark", out.mark)
	}
	held := []gapRow{{stream: r.key(), first: 6, last: 9, reason: reasonExpired + endingCountUnknown}}
	if v := w.view(); v.p != 5 || !slices.Equal(v.gaps, held) {
		t.Fatalf("after the round with no route the writer is at %d holding the gaps %+v; want 5, below the expiry gap that no insert stored, holding %+v", v.p, v.gaps, held)
	}
	r.requireGaps("a round with no route")
	r.purgeBelow(13)
	r.a.takeInserts()
	r.b.takeInserts()
	out := r.round(w)
	gap := gapOf(r.key(), 6, 12, reasonExpired+endingCountUnknown)
	r.requireGaps("the round after the spell", gap)
	requireMarked(t, w, out, 20, gap)
	gapAt, markAt := -1, -1
	for i, in := range r.cluster.inserts("")[spell:] {
		switch {
		case gapAt < 0 && in.Table == fakeGaps && in.Quorum > 0 && in.Code == 0:
			gapAt = i
		case markAt < 0 && in.Table == fakeMarks && in.Code == 0:
			markAt = i
		}
	}
	if gapAt < 0 || markAt < gapAt {
		t.Fatalf("since the spell the gap row landed at insert %d and the first mark at insert %d; want the gap first", gapAt, markAt)
	}
	r.requireNoneLackingOn("after the spell", r.a, r.key(), msgs)
	r.requireStored("the messages the stream still holds", gapFrom(msgs, 13))
}

// With p at L and every insert on every address refused, the stream drops 300 messages in three
// groups, each expiring in its own step, before inserts are allowed again: the writer holds one
// gap per first sequence and raises its last, so events.gaps FINAL holds one row over the range.
// With one group, one row is trivial.
func TestAStepwiseExpiryWhileNoInsertLandsIsOneGapRow(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name   string
		groups int
	}{{"three groups", 3}, {"control: one group", 1}} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			r := newGapRig(t)
			w := r.writer(captureFilters, r.a, r.b)
			r.publish(gapSubject, "g", 1, 5)
			r.setup(w)
			requireMarked(t, w, r.round(w), 5)
			r.a.refuseInserts()
			r.b.refuseInserts()
			spell := len(r.cluster.inserts(fakeGaps))
			next := 6
			for g := range form.groups {
				group := r.publish(gapSubject, fmt.Sprintf("group%d", g+1), next, next+99)
				next += 100
				if out := r.round(w); out.mark != noMark {
					t.Fatalf("the round over group %d appended %q; want no mark", g+1, out.mark)
				}
				r.purgeBelow(group[len(group)-1].seq + 1)
			}
			r.a.takeInserts()
			r.b.takeInserts()
			last := uint64(next - 1)
			out := r.round(w)
			gap := gapOf(r.key(), 6, last, reasonExpired+endingCountUnknown)
			r.requireGaps(fmt.Sprintf("%d groups expired while no insert landed", form.groups), gap)
			if v := w.view(); out.through != last || v.p != last {
				t.Fatalf("the round after the spell read through %d and left p at %d; want %d", out.through, v.p, last)
			}
			landed := 0
			for _, in := range r.cluster.inserts(fakeGaps)[spell:] {
				if in.Code == 0 && in.Stored {
					landed++
				}
			}
			if landed != 1 {
				t.Fatalf("%d gap inserts were stored since the spell began; want 1", landed)
			}
		})
	}
}

// b has one value: a key whose only new messages are of subjects the writer does not capture
// moves p to the stream's last sequence, so when they expire no gap row is written. Control: a
// key with captured messages, where p follows them.
func TestAKeyWhoseOnlyNewMessagesAreUncapturedMovesPToItsLastSequence(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name, subject string
		stored        int
	}{{"other subjects only", gapUncaptured, 0}, {"control: captured messages", gapSubject, 10}} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			r := newGapRig(t)
			w := r.writer(captureFilters, r.a, r.b)
			r.publish(gapSubject, "g", 1, 3)
			r.setup(w)
			requireMarked(t, w, r.round(w), 3)
			before := len(r.cluster.inserts(fakeBus))
			r.publish(form.subject, "n", 4, 13)
			out := r.round(w)
			if v := w.view(); out.through != 13 || v.p != 13 {
				t.Fatalf("the round over 4..13 read through %d and left p at %d; want 13, the stream's last sequence", out.through, v.p)
			}
			r.purgeBelow(14)
			r.round(w)
			r.requireGaps("the new messages expired")
			if p := w.view().p; p != 13 {
				t.Fatalf("after the expiry p is %d; want 13", p)
			}
			rows := 0
			for _, in := range r.cluster.inserts(fakeBus)[before:] {
				rows += in.Rows
			}
			if rows != form.stored {
				t.Fatalf("the writer inserted %d rows into events.bus; want %d", rows, form.stored)
			}
		})
	}
}

// Every insert, with quorum and under rule 7, into each table is one synchronous part with no
// deduplication: async_insert=0, deduplicate_insert=disable and no token, wait_end_of_query=1,
// materialized_views_ignore_errors=0, and a quorum insert adds insert_quorum,
// insert_quorum_parallel=1 and insert_quorum_timeout. No mark is inserted without quorum.
func TestEveryInsertIsSynchronousAndNotDeduplicated(t *testing.T) {
	t.Parallel()
	r := newGapRig(t)
	w := r.writer(captureFilters, r.a, r.b)
	r.publish(gapSubject, "g", 1, 5)
	r.purgeBelow(3)
	r.setup(w)
	requireMarked(t, w, r.round(w), 5)
	r.b.down()
	r.publish(gapSubject, "g", 6, 8)
	r.purgeBelow(7)
	r.round(w)
	kinds := map[string]int{}
	for _, in := range r.cluster.inserts("") {
		want := url.Values{"wait_end_of_query": {"1"}, "async_insert": {"0"}, "deduplicate_insert": {"disable"}, "materialized_views_ignore_errors": {"0"}}
		kind := in.Table + " without quorum"
		if in.Settings.Has("insert_quorum") {
			kind = in.Table + " with quorum"
			want.Set("insert_quorum", "2")
			want.Set("insert_quorum_parallel", "1")
			want.Set("insert_quorum_timeout", "100")
		}
		if !maps.EqualFunc(in.Settings, want, slices.Equal) {
			t.Errorf("an insert into events.%s on %s sent the settings %v; want %v", in.Table, in.Replica, in.Settings, want)
		}
		kinds[kind]++
	}
	for _, kind := range []string{"bus with quorum", "bus without quorum", "gaps with quorum", "gaps without quorum", "writer_marks with quorum"} {
		if kinds[kind] == 0 {
			t.Errorf("the writer sent no insert into events.%s: the case judges nothing there", kind)
		}
	}
	if n := kinds["writer_marks without quorum"]; n != 0 {
		t.Errorf("the writer inserted %d marks without quorum; want none", n)
	}
}

// An address that answers as another server than the one it first reached: that request fails,
// so the round's replica read gives no quorum and no mark lands, and the address's macro is read
// again before the next request through it.
func TestAnAddressThatAnswersAsAnotherServerIsIdentifiedAgain(t *testing.T) {
	t.Parallel()
	r := newGapRig(t)
	w := r.writer(captureFilters, r.a)
	r.setup(w)
	if n := r.a.requests(fakeIdentify); n != 1 {
		t.Fatalf("setup read the first's macro %d times; want once", n)
	}
	r.a.answerAs("elsewhere.fake")
	msgs := r.publish(gapSubject, "g", 1, 1)
	reads := r.a.requests(fakeReplicaRead)
	before := len(r.cluster.inserts(fakeBus))
	out := r.round(w)
	if n := r.a.requests(fakeReplicaRead); n != reads+1 {
		t.Fatalf("the round sent %d replica reads; want 1: the case judges nothing", n-reads)
	}
	if !out.missed || out.mark != noMark {
		t.Fatalf("the round whose replica read was answered as another server missed %v and appended %q; want the read failed, so no quorum and no mark", out.missed, out.mark)
	}
	if n := r.a.requests(fakeIdentify); n != 2 {
		t.Fatalf("the first's macro was read %d times; want 2: read again after the answer under another name", n)
	}
	if want := []string{"first quorum 0 rows 1 code 0"}; !slices.Equal(insertSummary(r.cluster.inserts(fakeBus)[before:]), want) {
		t.Fatalf("the round sent the events.bus inserts %q; want %q, under rule 7", insertSummary(r.cluster.inserts(fakeBus)[before:]), want)
	}
	requireMarked(t, w, r.round(w), 1)
	r.requireStoredOn("an address identified again", r.a, msgs)
	r.a.answerAs("third.fake")
	prefix := url.Values{"param_prefix": {paramText(streamName + "@")}}
	_, err := w.ch.query(r.ctx, keysStatement, prefix)
	var as errAnsweredAs
	if !errors.As(err, &as) || as.display != "third.fake" || as.want != "elsewhere.fake" || !strings.Contains(err.Error(), r.a.URL()) {
		t.Fatalf("a read answered as third.fake returned %v; want it failed, naming the address and both names", err)
	}
	if id := w.ch.identity(0); id != (replicaIdentity{}) {
		t.Fatalf("after the answer under another name the writer holds the identity %+v; want none", id)
	}
	if _, err := w.ch.query(r.ctx, keysStatement, prefix); err != nil {
		t.Fatalf("the read after the address was identified again: %v", err)
	}
	if n := r.a.requests(fakeIdentify); n != 3 {
		t.Fatalf("the first's macro was read %d times; want 3", n)
	}
}

// A setup catch-up after a filter change: no mark of the old filters is valid, so p starts below
// a backlog of three batches, and the tail started while setup searched the marks stores each new
// message while p's loop is held at its first batch's insert.
func TestTheTailStoresNewMessagesWhileACatchUpAfterAFilterChangeIsHeld(t *testing.T) {
	t.Parallel()
	r := newGapRig(t)
	old := r.writer(captureFilters, r.a, r.b)
	backlog := r.publish(gapSubject, "b", 1, 800)
	r.setup(old)
	requireMarked(t, old, r.round(old), 256)
	w := r.writer(gapFilters(), r.a, r.b)
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.hooks.beforeInsert = func(ctx context.Context, at insertPoint) {
		if at.loop == loopRound && at.table == "bus" {
			once.Do(func() { close(held) })
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	stop := r.serve(w)
	select {
	case <-held:
	case <-time.After(gapWait):
		t.Fatal("p's loop sent no batch insert: the case judges nothing")
	}
	if p := w.view().p; p != 0 {
		t.Fatalf("setup with a filter added started at %d; want 0", p)
	}
	fresh := r.publish(gapSubject, "n", 801, 805)
	waitUntil(t, "the new messages stored while p's catch-up is held", gapWait, func() bool {
		return len(gapUnheld(r.a, fresh)) == 0 && len(gapUnheld(r.b, fresh)) == 0
	})
	if p := w.view().p; p != 0 {
		t.Fatalf("p moved to %d while its loop was held: the case judges nothing", p)
	}
	close(release)
	waitUntil(t, "p's catch-up through the backlog", gapWait, func() bool { return w.view().p == 805 })
	stop()
	r.requireStored("the backlog and the new messages", append(slices.Clone(backlog), fresh...))
}

// A day-old same-id restore: a mark at every sequence above the restore point, so setup searches
// the marks across more than one page of its walk. The tail started at setup stores each new
// message while setup's search is held before the mark at the restore point.
func TestTheTailStoresNewMessagesWhileSetupSearchesTheMarksAboveARestore(t *testing.T) {
	t.Parallel()
	r := newGapRig(t)
	old := r.writer(captureFilters, r.a, r.b)
	r.publish(gapSubject, "old", 1, 100)
	r.setup(old)
	requireMarked(t, old, r.round(old), 100)
	snapshot := snapshotStream(t, r.nc)
	r.publish(gapSubject, "old", 101, 700)
	for range 4 {
		if old.view().p == 700 {
			break
		}
		r.round(old)
	}
	if p := old.view().p; p != 700 {
		t.Fatalf("the writer before the restore is at %d; want 700", p)
	}
	var restorePoint, top *fakeMark
	for _, m := range r.a.marksFinal() {
		switch {
		case m.Writer == old.id && m.Through == 100 && (restorePoint == nil || m.At.After(restorePoint.At)):
			restorePoint = &m
		case m.Writer == old.id && m.Through == 700 && (top == nil || m.At.After(top.At)):
			top = &m
		}
	}
	if restorePoint == nil || top == nil {
		t.Fatal("the writer left no mark at 100 or at 700")
	}
	var day []fakeRow
	for seq := uint64(101); seq <= 700; seq++ {
		msg, err := r.js.GetMsg(streamName, seq)
		if err != nil {
			t.Fatal(err)
		}
		day = append(day, fakeMark{Stream: r.key(), Filters: top.Filters, Through: seq, ThroughKey: contractKey(msg.Subject, msg.Time, string(msg.Data)), Created: top.Created, Seen: 700, SeenKey: top.SeenKey, Canaries: top.Canaries, PrevCanaries: top.PrevCanaries, Writer: "an-earlier-writer", At: restorePoint.At.Add(time.Duration(seq) * time.Millisecond)}.row())
	}
	r.a.seed(fakeMarks, day...)
	r.restore(snapshot)
	restored := r.publish(gapSubject, "new", 101, 110)
	w := r.writer(captureFilters, r.a, r.b)
	get := w.stream.get
	searching, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.stream.get = func(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
		if subject == ">" && seq == 100 {
			first := false
			once.Do(func() { first = true; close(searching) })
			if first {
				select {
				case <-release:
				case <-ctx.Done():
					return bus.StoredMessage{}, ctx.Err()
				}
			}
		}
		return get(ctx, subject, seq)
	}
	stop := r.serve(w)
	select {
	case <-searching:
	case <-time.After(gapWait):
		t.Fatal("setup did not reach the mark at the restore point: the case judges nothing")
	}
	fresh := r.publish(gapSubject, "fresh", 111, 115)
	waitUntil(t, "the new messages stored while setup searches the marks", gapWait, func() bool {
		return len(gapUnheld(r.a, fresh)) == 0 && len(gapUnheld(r.b, fresh)) == 0
	})
	if w.view().ready {
		t.Fatal("setup finished while its search was held: the case judges nothing")
	}
	close(release)
	gap := gapOf(r.key(), 101, 700, reasonRestored+endingCountUnknown)
	waitUntil(t, "p's reading of the restored messages", gapWait, func() bool {
		return w.view().p == 115 && slices.Contains(gapRowsOn(r.a), gap)
	})
	stop()
	r.requireStored("the messages the restored stream holds", append(slices.Clone(restored), fresh...))
}

// A gap row's reason ends with what its range says about the count: "count exact" on a stream
// whose every subject the capture filters cover, for each reason that can be exact, and "count
// unknown" on the notification stream, which carries subjects outside them. "stream recreated" and
// "capture filters changed" end "count unknown" on a fully captured stream too. The ending is
// fixed when the row first lands with quorum: a held row turns unknown in place when an info shows
// a subject outside the filters, and a landed row keeps its ending, so the mark that names it still
// finds it.
func TestAGapRowsEndingSaysWhatItsRangeCounts(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name     string
		subjects []string
		ending   string
	}{{"a fully captured stream", captureFilters, endingCountExact}, {"the notification stream", nil, endingCountUnknown}} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			r := newGapRig(t, form.subjects...)
			w := r.writer(captureFilters, r.a, r.b)
			key := r.key()
			r.publish(gapSubject, "g", 1, 5)
			r.purgeBelow(3)
			r.setup(w)
			requireMarked(t, w, r.round(w), 5)
			r.publish(gapSubject, "g", 6, 10)
			r.deleteMsg(8)
			requireMarked(t, w, r.round(w), 10)
			r.publish(gapSubject, "g", 11, 15)
			r.purgeBelow(13)
			requireMarked(t, w, r.round(w), 15)
			r.publish(gapSubject, "g", 16, 290)
			snapshot := snapshotStream(t, r.nc)
			r.publish(gapSubject, "g", 291, 300)
			requireMarked(t, w, r.round(w), 271)
			r.restore(snapshot)
			if _, err := w.round(r.ctx); !errors.Is(err, errStreamRestored) {
				t.Fatalf("the round after the restore returned %v; want %v", err, errStreamRestored)
			}
			r.setup(w)
			requireMarked(t, w, r.round(w), 290)
			rows := []string{
				gapOf(key, 1, 2, reasonBeforeStore+form.ending),
				gapOf(key, 8, 8, reasonDeleted+form.ending),
				gapOf(key, 11, 12, reasonExpired+form.ending),
				gapOf(key, 272, 300, reasonRestored+form.ending),
			}
			r.requireGaps("one gap of each reason", rows...)
			if form.ending != endingCountExact {
				return
			}
			r.setSubjects(append(slices.Clone(r.info().Config.Subjects), gapAddedFilter)...)
			r.publish(gapSubject, "g", 291, 291)
			if _, err := w.round(r.ctx); err != nil {
				t.Fatalf("the round after the stream gained a subject outside the filters: %v; want its store check to find the rows its mark names", err)
			}
			r.requireGaps("a subject outside the filters added after the rows landed", rows...)
		})
	}
	t.Run("recreated and filters changed on a fully captured stream", func(t *testing.T) {
		t.Parallel()
		r := newGapRig(t, captureFilters...)
		old := r.writer(captureFilters, r.a, r.b)
		r.publish(gapSubject, "g", 1, 300)
		r.setup(old)
		requireMarked(t, old, r.round(old), 256)
		r.purgeBelow(10)
		w := r.writer(gapFilters(), r.a, r.b)
		r.setup(w)
		oldKey := r.key()
		r.recreate("gaps-2")
		r.publish(gapSubject, "r", 1, 3)
		r.setup(w)
		r.requireGaps("a filter change and a recreation", gapOf(oldKey, 1, 9, reasonFiltersChanged+endingCountUnknown), gapOf(oldKey, 257, 300, reasonRecreated+endingCountUnknown))
	})
	t.Run("a held exact row turns unknown in place", func(t *testing.T) {
		t.Parallel()
		r := newGapRig(t, captureFilters...)
		w := r.writer(captureFilters, r.a, r.b)
		r.publish(gapSubject, "g", 1, 5)
		r.purgeBelow(3)
		r.a.refuseInserts()
		r.b.refuseInserts()
		r.setup(w)
		held := gapRow{stream: r.key(), first: 1, last: 2, reason: reasonBeforeStore + endingCountExact}
		if gaps := w.view().gaps; !slices.Equal(gaps, []gapRow{held}) {
			t.Fatalf("setup with every insert refused holds the gaps %+v; want %+v: the case judges nothing", gaps, held)
		}
		r.setSubjects(append(slices.Clone(captureFilters), gapAddedFilter)...)
		r.round(w)
		held.reason = reasonBeforeStore + endingCountUnknown
		if gaps := w.view().gaps; !slices.Equal(gaps, []gapRow{held}) {
			t.Fatalf("after an info showed a subject outside the filters the writer holds the gaps %+v; want %+v", gaps, held)
		}
		r.a.takeInserts()
		r.b.takeInserts()
		requireMarked(t, w, r.round(w), 5)
		r.requireGaps("the held row once inserts land", gapOf(r.key(), 1, 2, reasonBeforeStore+endingCountUnknown))
	})
}
