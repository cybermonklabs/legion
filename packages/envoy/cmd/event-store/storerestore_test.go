//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

// These tests restore the fake replicas' tables from a backup, with the writer stopped and under
// a running writer, and check that the canaries of the marks find every restore that removed rows
// a mark claims: setup then starts below them, so every message is in events.bus or inside a gap
// row again.

// srSubject is the captured subject every message of these tests is published on.
const srSubject = "notifications.legion.p.state"

// srStepLimit bounds the steps a test drives while it waits for the writer to get somewhere.
const srStepLimit = 40

// srTiming is the writer's timing with insert_quorum_timeout cut short. The tests call the steps
// themselves, so no other period is waited out.
func srTiming() timing {
	tm := defaultTiming()
	tm.quorumTimeout = 100 * time.Millisecond
	return tm
}

// srMsg is one published message: its payload, unique within its test, and its sequence.
type srMsg struct {
	raw string
	seq uint64
}

// srRig is one test's notification stream, in a NATS account no other test uses, and one fake
// replica.
type srRig struct {
	t       *testing.T
	url     string
	nc      *nats.Conn
	js      nats.JetStreamContext
	key     string
	cluster *fakeCluster
	replica *fakeReplica
	// msgs is every message the test published, in order.
	msgs []srMsg
}

func newSRRig(t *testing.T, id string) *srRig {
	t.Helper()
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, id)
	cluster := newFakeCluster(t)
	return &srRig{t: t, url: url, nc: nc, js: js, key: streamKey(streamName, id), cluster: cluster, replica: cluster.replica("only")}
}

// publish publishes prefix-from to prefix-to in order and returns them with their sequences.
func (r *srRig) publish(prefix string, from, to int) []srMsg {
	r.t.Helper()
	var msgs []srMsg
	for i := from; i <= to; i++ {
		raw := fmt.Sprintf("%s-%d", prefix, i)
		ack, err := r.js.Publish(srSubject, []byte(raw))
		if err != nil {
			r.t.Fatal(err)
		}
		msgs = append(msgs, srMsg{raw: raw, seq: ack.Sequence})
	}
	r.msgs = append(r.msgs, msgs...)
	return msgs
}

func (r *srRig) last() uint64 {
	r.t.Helper()
	info, err := r.js.StreamInfo(streamName)
	if err != nil {
		r.t.Fatal(err)
	}
	return info.State.LastSeq
}

// purgeBelow removes every message below seq, as the stream's retention does.
func (r *srRig) purgeBelow(seq uint64) {
	r.t.Helper()
	if err := r.js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: seq}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *srRig) deleteMsg(seq uint64) {
	r.t.Helper()
	if err := r.js.DeleteMsg(streamName, seq); err != nil {
		r.t.Fatal(err)
	}
}

func (r *srRig) snapshot() testnats.StreamSnapshot { return snapshotStream(r.t, r.nc) }

// restoreStream restores the stream under its id from snapshot, which changes its created time.
func (r *srRig) restoreStream(snapshot testnats.StreamSnapshot) {
	r.t.Helper()
	before, err := r.js.StreamInfo(streamName)
	if err != nil {
		r.t.Fatal(err)
	}
	restoreStream(r.t, r.nc, r.js, snapshot)
	after, err := r.js.StreamInfo(streamName)
	if err != nil {
		r.t.Fatal(err)
	}
	if after.Created.Equal(before.Created) {
		r.t.Fatalf("the restore kept the stream's created time %s", before.Created)
	}
}

// inStream reports whether the stream still holds m at its sequence.
func (r *srRig) inStream(m srMsg) bool {
	raw, err := r.js.GetMsg(streamName, m.seq)
	return err == nil && string(raw.Data) == m.raw
}

// gaps is the replica's events.gaps FINAL rows of the key.
func (r *srRig) gaps() []fakeGap {
	return slices.DeleteFunc(r.replica.gapsFinal(), func(g fakeGap) bool { return g.Stream != r.key })
}

// gapOver reports whether a gap row of the key covers first through last.
func (r *srRig) gapOver(first, last uint64) bool {
	return slices.ContainsFunc(r.gaps(), func(g fakeGap) bool { return g.First <= first && last <= g.Last })
}

// lacking is the payload of each of msgs that the replica does not hold in events.bus FINAL and,
// unless the stream no longer holds it, inside a gap row of the key: a gap excuses no message the
// stream still holds.
func (r *srRig) lacking(msgs []srMsg) []string {
	held, gaps := r.replica.raws(), r.gaps()
	var lacking []string
	for _, m := range msgs {
		if held[m.raw] > 0 {
			continue
		}
		if !r.inStream(m) && slices.ContainsFunc(gaps, func(g fakeGap) bool { return g.First <= m.seq && m.seq <= g.Last }) {
			continue
		}
		lacking = append(lacking, m.raw)
	}
	return lacking
}

// lacksNone fails the test when any message the test published is lacking.
func (r *srRig) lacksNone() {
	r.t.Helper()
	if lacking := r.lacking(r.msgs); len(lacking) > 0 {
		r.t.Errorf("the replica holds neither the row nor a gap over %d messages: %s", len(lacking), srSample(lacking))
	}
}

// srSample is the first few of names, and how many more there are.
func srSample(names []string) string {
	if len(names) <= 8 {
		return strings.Join(names, " ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:8], " "), len(names)-8)
}

// storedSince is the row count of each insert into table after the first since that left a
// part, and fails the test on any of them that was not a quorum insert answered with success.
func (r *srRig) storedSince(table string, since int) []int {
	r.t.Helper()
	var rows []int
	for _, insert := range r.cluster.inserts(table)[since:] {
		if !insert.Stored {
			continue
		}
		if insert.Quorum == 0 || insert.Code != 0 {
			r.t.Errorf("an insert into events.%s left a part without a quorum success: %+v", table, insert)
		}
		rows = append(rows, insert.Rows)
	}
	return rows
}

// wantStored fails the test unless the inserts into table after the first since that left a part
// are exactly rows, in order.
func (r *srRig) wantStored(table string, since int, rows ...int) {
	r.t.Helper()
	if got := r.storedSince(table, since); !slices.Equal(got, rows) {
		r.t.Errorf("inserts into events.%s that left a part: %v rows, want %v", table, got, rows)
	}
}

func (r *srRig) inserts(table string) int { return len(r.cluster.inserts(table)) }

// writer is a new writer process over the replica.
func (r *srRig) writer() *srWriter {
	return &srWriter{t: r.t, r: r, w: stepWriter(r.t, r.js, r.url, srTiming(), r.replica)}
}

// srWriter drives a writer's loop of p one step at a time, as roundLoop does: setup when none ran
// yet or the last step failed, then one step. The tail's loop does not run, so what the test reads
// after a step is what p's loop did.
type srWriter struct {
	t     *testing.T
	r     *srRig
	w     *writer
	ready bool
	// errs is each step's error, which sent the next step to setup.
	errs []error
}

func (d *srWriter) setup() error {
	if err := d.w.setup(context.Background()); err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	d.ready = true
	return nil
}

func (d *srWriter) fail(err error) error {
	d.ready = false
	d.errs = append(d.errs, err)
	return err
}

func (d *srWriter) step() error {
	if !d.ready {
		if err := d.setup(); err != nil {
			return d.fail(err)
		}
	}
	if _, err := d.w.step(context.Background()); err != nil {
		return d.fail(err)
	}
	return nil
}

// round runs one round of p after a setup.
func (d *srWriter) round() (roundOutcome, error) {
	out, err := d.w.round(context.Background())
	if err != nil {
		return out, d.fail(err)
	}
	return out, nil
}

// until steps until done holds, and fails the test when srStepLimit steps do not get there.
func (d *srWriter) until(what string, done func() bool) {
	d.t.Helper()
	for range srStepLimit {
		if err := d.step(); err != nil {
			d.t.Logf("while waiting for %s: %v", what, err)
		}
		if done() {
			return
		}
	}
	d.t.Fatalf("%s: not reached in %d steps", what, srStepLimit)
}

// markedAt reports whether the writer's p and its newest mark are at through.
func (d *srWriter) markedAt(through uint64) func() bool {
	return func() bool {
		v := d.w.view()
		return d.ready && v.p == through && v.newest != nil && v.newest.through == through
	}
}

// catchUp steps at least twice, so a restore is found by a round and the setup after it, then
// until p is at the stream's last sequence with no gap held, and reports whether it got there.
func (d *srWriter) catchUp() bool {
	for i := range srStepLimit {
		if err := d.step(); err != nil {
			d.t.Logf("catching up: %v", err)
		}
		v := d.w.view()
		if i > 0 && d.ready && v.ready && v.p >= d.r.last() && len(v.gaps) == 0 {
			return true
		}
	}
	return false
}

// mustCatchUp is catchUp for a writer the case expects to catch up; a writer that does not is
// reported and the case's assertions still run.
func (d *srWriter) mustCatchUp() {
	d.t.Helper()
	if !d.catchUp() {
		v := d.w.view()
		d.t.Errorf("the writer did not catch up in %d steps: p %d, last %d, gaps held %v, errors %v", srStepLimit, v.p, d.r.last(), v.gaps, d.errs)
	}
}

// restoreAt makes the writer's first insert that matches at restore the replica's tables to saved
// before it is sent, and returns whether that happened.
func (d *srWriter) restoreAt(match func(insertPoint) bool, saved fakeBackup, tables ...string) (done func() bool) {
	restored := false
	d.w.hooks.beforeInsert = func(_ context.Context, at insertPoint) {
		if !restored && match(at) {
			restored = true
			d.r.cluster.restore(saved, tables...)
		}
	}
	return func() bool { return restored }
}

// A ClickHouse restore while the writer is stopped, in each order its tables can come back in:
// the marks from an earlier backup than the rows (the backup's own order), the marks from a later
// one, events.bus alone, events.gaps alone, and the rows restored with the marks left as they
// were. Every message is stored again or inside a gap again: the cold start takes the highest mark
// whose canaries are all present, so it reads the restored-away rows again and writes the expiry
// gap again.
func TestAStoreRestoreWhileTheWriterIsStoppedLacksNothingInEachTableOrder(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name    string
		restore func(c *fakeCluster, early, late fakeBackup)
	}{
		{"marks first", func(c *fakeCluster, early, late fakeBackup) {
			c.restore(early, fakeMarks)
			c.restore(late, fakeBus, fakeItems, fakeGaps)
		}},
		{"marks last", func(c *fakeCluster, early, late fakeBackup) {
			c.restore(early, fakeBus, fakeItems, fakeGaps)
			c.restore(late, fakeMarks)
		}},
		{"bus only", func(c *fakeCluster, early, _ fakeBackup) { c.restore(early, fakeBus, fakeItems) }},
		{"gaps only", func(c *fakeCluster, early, _ fakeBackup) { c.restore(early, fakeGaps) }},
		{"marks unrestored", func(c *fakeCluster, early, _ fakeBackup) { c.restore(early, fakeBus, fakeItems, fakeGaps) }},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			r := newSRRig(t, "table-order")
			first := r.writer()
			r.publish("a", 1, 3)
			first.until("a-1..3 marked", first.markedAt(3))
			early := r.replica.backup()
			r.publish("b", 1, 4)
			first.until("b-1..4 marked", first.markedAt(7))
			r.publish("c", 1, 3)
			r.purgeBelow(11)
			first.until("the expiry gap over c-1..3 marked", first.markedAt(10))
			if !r.gapOver(8, 10) {
				t.Fatalf("no gap over c-1..3 before the restore: %v", r.gaps())
			}
			r.publish("d", 1, 4)
			first.until("d-1..4 marked", first.markedAt(14))
			late := r.replica.backup()
			r.publish("e", 1, 3)
			first.until("e-1..3 marked", first.markedAt(17))
			r.wantStored(fakeBus, 0, 3, 4, 4, 3)

			order.restore(r.cluster, early, late)
			if lacking := r.lacking(r.msgs); len(lacking) == 0 {
				t.Fatal("the restore removed nothing, so the case judges nothing")
			}
			bus, gaps := r.inserts(fakeBus), r.inserts(fakeGaps)
			cold := r.writer()
			cold.mustCatchUp()
			r.lacksNone()
			if !r.gapOver(8, 10) {
				t.Errorf("no gap over c-1..3 after the cold start: %v", r.gaps())
			}
			r.wantStored(fakeGaps, gaps, 1)
			r.wantStored(fakeBus, bus, 7)
		})
	}
}

// A ClickHouse restore of every table under a running writer, between a round's store check and
// its mark, between two rounds, and between two rounds of a catch-up. The next round's store
// check finds the restore through the newest mark's canaries or, where the mark was appended over
// rows inserted after the restore, through its prev_canaries; setup then starts below the
// restored-away rows and reads them again.
func TestAStoreRestoreUnderARunningWriterIsFound(t *testing.T) {
	t.Parallel()
	t.Run("between a round's store check and its mark", func(t *testing.T) {
		t.Parallel()
		r := newSRRig(t, "check-to-mark")
		w := r.writer()
		r.publish("a", 1, 3)
		w.until("a-1..3 marked", w.markedAt(3))
		saved := r.replica.backup()
		r.publish("b", 1, 4)
		w.until("b-1..4 marked", w.markedAt(7))
		r.publish("c", 1, 2)
		bus := r.inserts(fakeBus)
		restored := w.restoreAt(func(at insertPoint) bool { return at.loop == loopRound && at.table == "bus" && at.quorum > 0 }, saved)
		if err := w.step(); err != nil {
			t.Fatalf("the round over c-1..2: %v", err)
		}
		if !restored() {
			t.Fatal("the round sent no insert to restore before")
		}
		w.w.hooks = hooks{}
		if v := w.w.view(); v.p != 9 || v.newest == nil || v.newest.through != 9 {
			t.Errorf("the round over c-1..2 left p %d and its newest mark %+v, want its own mark at 9 over rows inserted after the restore", v.p, v.newest)
		}
		w.mustCatchUp()
		r.lacksNone()
		r.wantStored(fakeBus, bus, 2, 6)
	})
	t.Run("between two rounds", func(t *testing.T) {
		t.Parallel()
		r := newSRRig(t, "between-rounds")
		w := r.writer()
		r.publish("a", 1, 3)
		w.until("a-1..3 marked", w.markedAt(3))
		saved := r.replica.backup()
		r.publish("late", 1, 2)
		w.until("late-1..2 marked", w.markedAt(5))
		r.cluster.restore(saved)
		if lacking := r.lacking(r.msgs); len(lacking) != 2 {
			t.Fatalf("after the restore %v lack, want late-1..2", lacking)
		}
		r.publish("after", 1, 1)
		bus := r.inserts(fakeBus)
		w.mustCatchUp()
		r.lacksNone()
		if gaps := r.gaps(); len(gaps) > 0 {
			t.Errorf("gaps %v, want none: the stream holds every message", gaps)
		}
		r.wantStored(fakeBus, bus, 3)
	})
	t.Run("inside a catch-up of several rounds", func(t *testing.T) {
		t.Parallel()
		r := newSRRig(t, "catch-up")
		w := r.writer()
		r.publish("a", 1, 3)
		w.until("a-1..3 marked", w.markedAt(3))
		saved := r.replica.backup()
		r.publish("b", 1, 600)
		bus := r.inserts(fakeBus)
		if err := w.step(); err != nil {
			t.Fatalf("the catch-up's first round: %v", err)
		}
		if got := r.storedSince(fakeBus, bus); !slices.Equal(got, []int{fetchBatch}) {
			t.Fatalf("the catch-up's first round stored %v rows, want one batch of %d", got, fetchBatch)
		}
		r.cluster.restore(saved)
		w.mustCatchUp()
		r.lacksNone()
		r.wantStored(fakeBus, bus, fetchBatch, fetchBatch, fetchBatch, 600-2*fetchBatch)
	})
}

// A gap row rolled back while the writer is down, with Keeper keeping the block history of every
// insert since: the cold start finds the gap canary of the newest marks missing, takes the mark
// below the gap and writes the same gap row again, which lands because no insert is deduplicated.
func TestAGapRolledBackWhileTheWriterIsDownIsWrittenAgain(t *testing.T) {
	t.Parallel()
	r := newSRRig(t, "rolled-back-gap")
	first := r.writer()
	r.publish("a", 1, 3)
	first.until("a-1..3 marked", first.markedAt(3))
	r.publish("b", 1, 4)
	first.until("b-1..4 marked", first.markedAt(7))
	saved := r.replica.backup()
	r.publish("c", 1, 3)
	r.purgeBelow(11)
	first.until("the expiry gap over c-1..3 marked", first.markedAt(10))
	if !r.gapOver(8, 10) {
		t.Fatalf("no gap over c-1..3 before the rollback: %v", r.gaps())
	}
	r.publish("d", 1, 2)
	first.until("d-1..2 marked", first.markedAt(12))

	r.cluster.restoreKeepingBlockHistory(saved, fakeGaps)
	if gaps := r.gaps(); len(gaps) > 0 {
		t.Fatalf("the rollback left gaps %v", gaps)
	}
	gaps := r.cluster.inserts(fakeGaps)
	cold := r.writer()
	cold.mustCatchUp()
	r.lacksNone()
	if !r.gapOver(8, 10) {
		t.Errorf("no gap over c-1..3 after the cold start: %v", r.gaps())
	}
	again := r.cluster.inserts(fakeGaps)[len(gaps):]
	if len(again) != 1 || again[0].Rows != 1 || again[0].Quorum == 0 || again[0].Code != 0 || !again[0].Stored || again[0].Deduplicated {
		t.Errorf("the cold start's inserts into events.gaps were %+v, want one quorum insert of the gap row that left a part", again)
	}
}

// A ClickHouse restore lands between setup's choice of a mark and its start mark: the restore
// removes the chosen mark's batch, and setup appends the start mark over it and stops. The start
// mark names the chosen mark's canaries, so the next process's setup finds both marks invalid,
// starts below them and reads the batch again.
func TestARestoreBetweenSetupsChoiceAndItsStartMarkIsFoundAtTheNextStart(t *testing.T) {
	t.Parallel()
	r := newSRRig(t, "before-start-mark")
	first := r.writer()
	r.publish("a", 1, 3)
	first.until("a-1..3 marked", first.markedAt(3))
	saved := r.replica.backup()
	r.publish("b", 1, 4)
	first.until("b-1..4 marked", first.markedAt(7))

	second := r.writer()
	restored := second.restoreAt(func(at insertPoint) bool { return at.loop == loopSetup && at.table == "writer_marks" }, saved, fakeBus, fakeItems)
	if err := second.setup(); err != nil {
		t.Fatal(err)
	}
	if !restored() {
		t.Fatal("setup appended no start mark to restore before")
	}
	if v := second.w.view(); v.p != 7 {
		t.Fatalf("setup chose p %d, want the mark at 7", v.p)
	}
	if lacking := r.lacking(r.msgs); len(lacking) != 4 {
		t.Fatalf("after the restore %v lack, want b-1..4", lacking)
	}

	bus := r.inserts(fakeBus)
	cold := r.writer()
	cold.mustCatchUp()
	r.lacksNone()
	r.wantStored(fakeBus, bus, 4)
}

// As above, with setup writing a gap before its start mark: the stream was restored under its id
// over a mark's through, so setup writes the "stream restored" gap and its start mark claims it
// beside the chosen mark's canaries. The next process's setup still finds the start mark invalid
// and reads the restored-away batch again, and the gap stays.
func TestARestoreBeforeAStartMarkThatClaimsASetupGapIsFoundAtTheNextStart(t *testing.T) {
	t.Parallel()
	r := newSRRig(t, "start-mark-gap")
	first := r.writer()
	r.publish("a", 1, 3)
	first.until("a-1..3 marked", first.markedAt(3))
	saved := r.replica.backup()
	r.publish("b", 1, 4)
	first.until("b-1..4 marked", first.markedAt(7))
	at7 := r.snapshot()
	r.publish("c", 1, 2)
	first.until("c-1..2 marked", first.markedAt(9))
	r.restoreStream(at7)
	if reused := r.publish("n", 1, 2); reused[0].seq != 8 {
		t.Fatalf("the restored stream reused sequences from %d, want 8", reused[0].seq)
	}

	second := r.writer()
	restored := second.restoreAt(func(at insertPoint) bool { return at.loop == loopSetup && at.table == "writer_marks" }, saved, fakeBus, fakeItems)
	if err := second.setup(); err != nil {
		t.Fatal(err)
	}
	if !restored() {
		t.Fatal("setup appended no start mark to restore before")
	}
	setupGap := fakeGap{Stream: r.key, First: 8, Last: 9, Reason: reasonRestored + endingCountUnknown}
	hasSetupGap := func() bool {
		return slices.ContainsFunc(r.gaps(), func(g fakeGap) bool { return g.key() == setupGap.key() })
	}
	if v := second.w.view(); v.p != 7 || !hasSetupGap() {
		t.Fatalf("setup chose p %d with gaps %v, want the mark at 7 and the gap %s", v.p, r.gaps(), setupGap.key())
	}

	bus := r.inserts(fakeBus)
	cold := r.writer()
	cold.mustCatchUp()
	r.lacksNone()
	if !hasSetupGap() {
		t.Errorf("the gap %s is gone: %v", setupGap.key(), r.gaps())
	}
	r.wantStored(fakeBus, bus, 6)
}

// Two gap rows inserted in one round: a deleted-sequence gap the round before could not insert,
// which this round inserts first, and an expiry gap the round finds during its read and inserts
// after. events.gaps is then restored to a point between the two inserts, so only the expiry gap
// is gone. The round's mark names both, so the cold start finds it invalid and writes the expiry
// gap again: both gaps are present, over messages that expired before any insert stored them.
func TestTwoGapRowsOfOneRoundArePresentAfterAGapsRestoreBetweenThem(t *testing.T) {
	t.Parallel()
	r := newSRRig(t, "two-gaps")
	w := r.writer()
	r.publish("a", 1, 3)
	w.until("a-1..3 marked", w.markedAt(3))
	r.publish("x", 1, 5)
	r.publish("y", 1, 3)
	deleted := r.publish("z", 1, 1)[0]
	r.publish("w", 1, 1)
	r.deleteMsg(deleted.seq)

	r.replica.refuseInserts(fakeBus, fakeGaps)
	bus := r.inserts(fakeBus)
	if out, err := w.round(); err != nil || out.mark != noInsertMark {
		t.Fatalf("the round with every row refused: %+v, %v; want its no-insert mark", out, err)
	}
	if got := r.storedSince(fakeBus, bus); len(got) > 0 {
		t.Fatalf("the refused round stored %v rows, want none", got)
	}
	if v := w.w.view(); len(v.gaps) != 1 || v.gaps[0].first != deleted.seq || v.gaps[0].last != deleted.seq {
		t.Fatalf("the refused round holds gaps %v, want the deleted sequence %d", v.gaps, deleted.seq)
	}
	r.replica.takeInserts(fakeBus, fakeGaps)

	purged, quorumGaps := false, 0
	var between fakeBackup
	w.w.hooks = hooks{
		beforeGet: func(_ context.Context, at getPoint) {
			if !purged && at.loop == loopRound {
				purged = true
				r.purgeBelow(9)
			}
		},
		beforeInsert: func(_ context.Context, at insertPoint) {
			if at.loop == loopRound && at.table == "gaps" && at.quorum > 0 {
				if quorumGaps++; quorumGaps == 2 {
					between = r.replica.backup()
				}
			}
		},
	}
	bus = r.inserts(fakeBus)
	out, err := w.round()
	w.w.hooks = hooks{}
	if err != nil || out.mark != roundMark || quorumGaps != 2 {
		t.Fatalf("the round that inserts both gaps: %+v, %v, %d quorum inserts into events.gaps; want its mark after two", out, err, quorumGaps)
	}
	r.wantStored(fakeBus, bus, 4)

	r.cluster.restore(between, fakeGaps)
	if !r.gapOver(deleted.seq, deleted.seq) || r.gapOver(4, 8) {
		t.Fatalf("the restore to between the two inserts left gaps %v, want the deleted sequence's alone", r.gaps())
	}
	cold := r.writer()
	cold.mustCatchUp()
	if !r.gapOver(deleted.seq, deleted.seq) || !r.gapOver(4, 8) {
		t.Errorf("after the cold start gaps are %v, want one over x-1..5 (4..8) and one over %d", r.gaps(), deleted.seq)
	}
	r.lacksNone()
}

// srGapThreeBelow builds the stream and store of the gap claimed three marks below the top: a
// mark at 10, the expiry gap [11, 20] and its mark, then three batches marked each in its round,
// with the writer restarted after the gap's mark when restart is set. It returns the backup taken
// before the gap.
func srGapThreeBelow(t *testing.T, r *srRig, restart bool) fakeBackup {
	t.Helper()
	w := r.writer()
	r.publish("x", 1, 10)
	w.until("x-1..10 marked", w.markedAt(10))
	saved := r.replica.backup()
	r.publish("y", 1, 10)
	r.purgeBelow(21)
	w.until("the expiry gap over y-1..10 marked", w.markedAt(20))
	if !r.gapOver(11, 20) {
		t.Fatalf("no gap over y-1..10: %v", r.gaps())
	}
	if restart {
		w = r.writer()
	}
	for i := 1; i <= 3; i++ {
		r.publish(fmt.Sprintf("z%d", i), 1, 3)
		w.until(fmt.Sprintf("z%d-1..3 marked", i), w.markedAt(uint64(20+3*i)))
	}
	return saved
}

// The expiry gap [11, 20] claimed three marks below the top, with later rounds inserting batches,
// and events.gaps restored to before the gap: every mark since names the gap among its canaries,
// so a restart finds them invalid, takes the mark below the gap and writes it again.
func TestAGapClaimedThreeMarksBelowTheTopIsWrittenAgainAfterAGapsRestore(t *testing.T) {
	t.Parallel()
	r := newSRRig(t, "gap-three-below")
	saved := srGapThreeBelow(t, r, false)
	r.cluster.restore(saved, fakeGaps)
	if r.gapOver(11, 20) {
		t.Fatal("the restore kept the gap over y-1..10")
	}
	gaps := r.inserts(fakeGaps)
	restarted := r.writer()
	restarted.mustCatchUp()
	r.lacksNone()
	r.wantStored(fakeGaps, gaps, 1)
}

// As above across a writer restart after the gap's mark: the new process's start mark carries the
// chosen mark's canaries, the gap's among them, so its marks still name the gap.
func TestAGapClaimedBeforeAWriterRestartIsWrittenAgainAfterAGapsRestore(t *testing.T) {
	t.Parallel()
	r := newSRRig(t, "gap-before-restart")
	saved := srGapThreeBelow(t, r, true)
	r.cluster.restore(saved, fakeGaps)
	if r.gapOver(11, 20) {
		t.Fatal("the restore kept the gap over y-1..10")
	}
	gaps := r.inserts(fakeGaps)
	restarted := r.writer()
	restarted.mustCatchUp()
	r.lacksNone()
	r.wantStored(fakeGaps, gaps, 1)
}

// A writer that marked old-1..256 with old-300 seen ends before it stores more; the stream is
// restored under its id to 280 and new messages take 281..300. The next setup writes the
// "stream restored" gap from the chosen mark's seen and its start mark claims it; events.gaps is
// then restored to before that gap. The start mark names the gap, so the next process finds it
// invalid, takes the mark at 256 again and writes the gap again: the replaced old-281..300 are in
// a gap.
func TestASetupGapOverARestoredStreamIsWrittenAgainAfterAGapsRestore(t *testing.T) {
	t.Parallel()
	r := newSRRig(t, "setup-gap")
	first := r.writer()
	r.publish("old", 1, 280)
	at280 := r.snapshot()
	r.publish("old", 281, 300)
	first.until("old-1..256 marked", first.markedAt(fetchBatch))
	if v := first.w.view(); v.newest.seen != 300 {
		t.Fatalf("the mark at %d holds seen %d, want 300", fetchBatch, v.newest.seen)
	}
	// A crash after the next read leaves the store as it is here.
	saved := r.replica.backup()
	r.restoreStream(at280)
	r.publish("new", 281, 300)

	second := r.writer()
	if err := second.setup(); err != nil {
		t.Fatal(err)
	}
	if !r.gapOver(fetchBatch+1, 300) {
		t.Errorf("setup wrote no gap over %d..300: %v", fetchBatch+1, r.gaps())
	}
	r.cluster.restore(saved, fakeGaps)
	if gaps := r.gaps(); len(gaps) > 0 {
		t.Fatalf("the restore left gaps %v", gaps)
	}

	bus, gaps := r.inserts(fakeBus), r.inserts(fakeGaps)
	third := r.writer()
	third.mustCatchUp()
	r.lacksNone()
	r.wantStored(fakeGaps, gaps, 1)
	r.wantStored(fakeBus, bus, 300-fetchBatch)
}

// Two writers across an events.bus restore: writer B's earlier batch is in the backup, writer A's
// batch and B's next batch come after it, and B's insert of that next batch lands after the
// restore. This documents residual (f), a ClickHouse restore under running writers against the
// restore procedure: it records what each writer and a cold start then hold, and asserts nothing.
// A batch's canaries are its first and last key, which a single writer's restore cannot split, so
// only another writer's, or this writer's tail's, copy of the same rows can put both back.
func TestABusRestoreUnderTwoWritersIsRecorded(t *testing.T) {
	t.Parallel()
	r := newSRRig(t, "two-writers")
	a, b := r.writer(), r.writer()
	r.publish("m", 1, 3)
	b.until("B's earlier batch marked", b.markedAt(3))
	saved := r.replica.backup()
	r.publish("m", 4, 6)
	a.until("A's batch marked", a.markedAt(6))
	r.publish("m", 7, 9)
	restored := b.restoreAt(func(at insertPoint) bool { return at.loop == loopRound && at.table == "bus" && at.quorum > 0 }, saved, fakeBus, fakeItems)
	if err := b.step(); err != nil {
		t.Logf("B's round over its next batch: %v", err)
	}
	b.w.hooks = hooks{}
	var bThrough uint64
	if newest := b.w.view().newest; newest != nil {
		bThrough = newest.through
	}
	t.Logf("restored before B's insert: %t; B's newest mark at %d; lacking after B's insert %v", restored(), bThrough, r.lacking(r.msgs))
	for _, d := range []*srWriter{a, b} {
		if err := d.step(); err != nil {
			t.Logf("a step after the restore: %v", err)
		}
	}
	t.Logf("A at p %d, B at p %d; lacking %v", a.w.view().p, b.w.view().p, r.lacking(r.msgs))
	cold := r.writer()
	caught := cold.catchUp()
	v := cold.w.view()
	chosenBy := "none"
	if v.newest != nil {
		switch v.newest.writer {
		case a.w.id:
			chosenBy = "A"
		case b.w.id:
			chosenBy = "B"
		case cold.w.id:
			chosenBy = "the cold start"
		}
	}
	t.Logf("cold start: caught up %t, p %d, newest mark by %s; lacking %v; gaps %v", caught, v.p, chosenBy, r.lacking(r.msgs), r.gaps())
}

// A gap written before a return to setup: step 2.4 inserts an expiry gap and p passes it, the
// round's batch then reaches no address, so the round appends the "no insert lands" mark, and a
// later round's mark lands with no gap of its own. With events.gaps alone restored to before the
// expiry gap, the chain names the gap through the "no insert lands" mark, so the next setup finds
// it invalid and writes the range again. Control: the same with no restore, where the gap is
// written once.
func TestAGapBeforeANoInsertMarkIsWrittenAgainAfterAGapsRestore(t *testing.T) {
	t.Parallel()
	for _, restore := range []bool{true, false} {
		name := "gaps restored"
		if !restore {
			name = "control: no restore"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newSRRig(t, "no-insert-gap")
			w := r.writer()
			r.publish("a", 1, 3)
			w.until("a-1..3 marked", w.markedAt(3))
			saved := r.replica.backup()
			r.publish("b", 1, 4)
			r.publish("c", 1, 3)
			r.purgeBelow(8)

			r.replica.refuseInserts(fakeBus)
			bus, gaps := r.inserts(fakeBus), r.inserts(fakeGaps)
			out, err := w.round()
			if err != nil || out.mark != noInsertMark || w.w.view().p != 7 {
				t.Fatalf("the round whose batch reached no address: %+v, %v, p %d; want its no-insert mark with p past the gap at 7", out, err, w.w.view().p)
			}
			r.wantStored(fakeGaps, gaps, 1)
			if got := r.storedSince(fakeBus, bus); len(got) > 0 {
				t.Fatalf("the refused batch stored %v rows, want none", got)
			}
			r.replica.takeInserts(fakeBus)
			if out, err := w.round(); err != nil || out.mark != roundMark || w.w.view().p != 10 {
				t.Fatalf("the round after the refusal: %+v, %v, p %d; want its mark at 10", out, err, w.w.view().p)
			}
			r.wantStored(fakeGaps, gaps, 1)
			r.wantStored(fakeBus, bus, 3)

			if restore {
				r.cluster.restore(saved, fakeGaps)
				if r.gapOver(4, 7) {
					t.Fatal("the restore kept the gap over b-1..4")
				}
			}
			w.mustCatchUp()
			r.lacksNone()
			restoredFound := slices.ContainsFunc(w.errs, func(err error) bool { return errors.Is(err, errStoreRestored) })
			if restore {
				if !restoredFound {
					t.Errorf("no round went back to setup for the restore: errors %v", w.errs)
				}
				r.wantStored(fakeGaps, gaps, 1, 1)
				r.wantStored(fakeBus, bus, 3, 3)
			} else {
				if len(w.errs) > 0 {
					t.Errorf("rounds went back to setup with nothing restored: %v", w.errs)
				}
				r.wantStored(fakeGaps, gaps, 1)
				r.wantStored(fakeBus, bus, 3)
			}
		})
	}
}
