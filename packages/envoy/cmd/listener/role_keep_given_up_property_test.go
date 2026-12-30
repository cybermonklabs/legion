package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type givenUpOp struct {
	kind     string
	lane     int
	listener int
	n        int
}

func (o givenUpOp) String() string {
	return fmt.Sprintf("%s(lane %d, listener %d, n %d)", o.kind, o.lane, o.listener, o.n)
}

const (
	opKeep         = "keep"
	opFill         = "fill"
	opExpired      = "expired"
	opFresh        = "fresh"
	opPass         = "pass"
	opDrain        = "drain"
	opRestart      = "restart"
	opSnapshot     = "snapshot"
	opRestore      = "restore"
	opReplace      = "replace"
	opAge          = "age"
	opDelete       = "delete"
	opDeleteNamed  = "delete-named"
	opFailWalk     = "fail-walk"
	opFloorAtFirst = "floor-at-first"
)

type givenUpEpoch struct {
	byEvent map[string]uint64
	ever    map[keptLane][]uint64
	ended   map[uint64]bool
	given   map[keptLane][][2]uint64
}

func newGivenUpEpoch() givenUpEpoch {
	return givenUpEpoch{byEvent: map[string]uint64{}, ever: map[keptLane][]uint64{}, ended: map[uint64]bool{}, given: map[keptLane][][2]uint64{}}
}

func (e givenUpEpoch) clone() givenUpEpoch {
	c := newGivenUpEpoch()
	for lane, seqs := range e.ever {
		c.ever[lane] = slices.Clone(seqs)
	}
	maps.Copy(c.byEvent, e.byEvent)
	maps.Copy(c.ended, e.ended)
	for lane, ranges := range e.given {
		c.given[lane] = slices.Clone(ranges)
	}
	return c
}

type givenUpRun struct {
	t        *testing.T
	rig      *hourRig
	proxy    *testnats.Proxy
	lanes    []keptLane
	sender   string
	snapshot *testnats.StreamSnapshot
	saved    givenUpEpoch
	epoch    givenUpEpoch
	kept     []uint64
	filler   []byte
	copies   int
	below    int
	given    int
	ended    int
	removed  int
}

// givenUpFloorBytes bounds the floor of each listener's sweep's own reads (cfg.keptFloorBytes) to
// the stream's newest 16 KB, about eight filler messages: a pass that would walk from below it lists
// the kept lanes in place of the walk, and reads no open stretch below it. No drain reads at that
// floor: a drain reads a lane from its cursor, however old, and gives nothing up there.
const givenUpFloorBytes = 16_000

func newGivenUpRun(t *testing.T, name string) *givenUpRun {
	t.Helper()
	uri := testnats.URL(t)
	proxy := testnats.StartProxy(t, uri)
	rig := newHourRigEach(t, [2]string{proxy.URL(), uri})
	for _, l := range rig.listeners {
		l.cfg.keptFloorBytes = givenUpFloorBytes
	}
	rig.listeners[1].cfg.keptPassReadsMax = 1
	run := &givenUpRun{t: t, rig: rig, proxy: proxy, sender: "ses_given_up_" + name, filler: make([]byte, 2000), epoch: newGivenUpEpoch()}
	for _, role := range []string{"given-up-a-" + name, "given-up-b-" + name} {
		run.lanes = append(run.lanes, keptLane{role: role}, keptLane{role: role, keepFor: 10 * time.Minute})
	}
	return run
}

func (r *givenUpRun) ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.rig.ctx, time.Minute)
}

func (r *givenUpRun) client() *bus.Client { return r.rig.listeners[1].harness.client }

func (r *givenUpRun) apply(op givenUpOp) {
	r.t.Helper()
	ctx, cancel := r.ctx()
	defer cancel()
	client := r.client()
	switch op.kind {
	case opKeep:
		lane := r.lanes[op.lane]
		item := listenerCopy(lane.role, r.sender, "a copy the property test keeps")
		var ack bus.StoredAck
		testwait.Until(r.t, "a copy kept on role "+lane.role+"'s lane", func() (string, bool) {
			var err error
			ack, err = client.PublishStoredAckKeptFor(ctx, lane.subject(), item, bus.KeptMsgID(item.DedupeKey, lane.role), bus.KeepFor(lane.keepFor, item.DedupeKey))
			return fmt.Sprint(err), err == nil
		})
		r.epoch.ever[lane] = append(r.epoch.ever[lane], ack.Sequence)
		r.epoch.byEvent[item.EventID] = ack.Sequence
		r.kept = append(r.kept, ack.Sequence)
	case opFill:
		for range op.n {
			if _, err := client.JS().Publish(sweepBlockFiller, r.filler, natsgo.Context(ctx)); err != nil {
				r.t.Fatalf("%v: store a filler message: %v", op, err)
			}
		}
	case opExpired:
		r.rig.moveClock(roleKeepWindow + time.Minute)
	case opFresh:
		r.rig.moveClock(0)
	case opPass:
		l := r.rig.listeners[op.listener]
		sweepPassEnded(ctx, l.cfg, l.sweep)
	case opDrain:
		l := r.rig.listeners[op.listener]
		if err := drainKeptRole(ctx, l.cfg, r.lanes[op.lane].role, l.cfg.now); err != nil {
			r.t.Logf("%v: the drain ended with %v", op, err)
		}
	case opRestart:
		l := r.rig.listeners[op.listener]
		l.cfg.keptIndex = newKeptLaneIndex()
		l.sweep = newKeptRoleSweep()
	case opSnapshot:
		snap, err := testnats.SnapshotStream(ctx, client.Conn, bus.Stream)
		if err != nil {
			r.t.Fatalf("%v: snapshot the stream: %v", op, err)
		}
		r.snapshot, r.saved = &snap, r.epoch.clone()
	case opRestore:
		if r.snapshot == nil {
			r.t.Fatalf("%v: no snapshot to restore", op)
		}
		restoreNotificationStream(r.t, client, *r.snapshot)
		r.epoch = r.saved.clone()
	case opReplace:
		recreateStream(r.t, client, false)
		r.epoch = newGivenUpEpoch()
	case opAge:
		_, _, last, err := client.StreamPosition(ctx)
		if err != nil {
			r.t.Fatalf("%v: read the stream's last sequence: %v", op, err)
		}
		keep := min(uint64(op.n), last)
		if err := client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: last + 1 - keep}, natsgo.Context(ctx)); err != nil {
			r.t.Fatalf("%v: remove every message but the newest %d, as age removes them: %v", op, keep, err)
		}
	case opDelete:
		lane := r.lanes[op.lane]
		copies, err := readStored(ctx, client, lane.subject())
		if err != nil || op.n >= len(copies) {
			r.t.Fatalf("%v: role %s's lane holds %d copies (%v), want one at index %d to delete", op, lane.role, len(copies), err, op.n)
		}
		r.delete(ctx, op, copies[op.n].Sequence)
	case opDeleteNamed:
		named := r.namedEverywhere(ctx, r.lanes[op.lane])
		if len(named) == 0 {
			r.t.Logf("%v: no copy of the lane is named by both listeners' sweeps and the record, so the step deletes none", op)
			return
		}
		r.delete(ctx, op, named[op.n%len(named)])
	case opFailWalk:
		r.failWalk(ctx, op)
	case opFloorAtFirst:
		cfg := r.rig.listeners[op.listener].cfg
		floor, _, _, err := client.ReadFloor(ctx, cfg.keptReadFloorAge(), cfg.keptReadBytesBound())
		if err != nil {
			r.t.Fatalf("%v: read listener %d's read floor: %v", op, op.listener, err)
		}
		_, first, _, err := client.StreamPosition(ctx)
		if err != nil {
			r.t.Fatalf("%v: read the stream's first sequence: %v", op, err)
		}
		if floor != first {
			r.t.Fatalf("UNKNOWN: listener %d's read floor is %d and the stream's first sequence %d; the row needs them equal, so the floor of the pass's own reads lies at the stream's first sequence, past the copy that aged out", op.listener, floor, first)
		}
	default:
		r.t.Fatalf("unknown step %v", op)
	}
}

func (r *givenUpRun) delete(ctx context.Context, op givenUpOp, seq uint64) {
	r.t.Helper()
	if err := r.client().JS().DeleteMsg(bus.Stream, seq, natsgo.Context(ctx)); err != nil {
		r.t.Fatalf("%v: delete the copy at %d from inside the stream: %v", op, seq, err)
	}
	r.t.Logf("%v: deleted role %s's copy at %d from inside the stream", op, r.lanes[op.lane].role, seq)
}

func (r *givenUpRun) namedEverywhere(ctx context.Context, lane keptLane) []uint64 {
	r.t.Helper()
	client := r.client()
	copies, err := readStored(ctx, client, lane.subject())
	if err != nil {
		r.t.Fatalf("read role %s's lane: %v", lane.role, err)
	}
	stream, _, _, err := client.StreamPosition(ctx)
	if err != nil {
		r.t.Fatalf("read the stream's identity: %v", err)
	}
	record, found, err := client.ReadKeptSweepStart(ctx)
	if err != nil || !found || record.Stream != stream {
		return nil
	}
	ends := []uint64{record.Through}
	var recorded []uint64
	for _, held := range record.Held {
		if held.Subject == lane.subject() {
			for _, c := range held.Copies {
				recorded = append(recorded, c.Seq)
			}
		}
	}
	views := make([]keptIndexView, 0, len(r.rig.listeners))
	for _, l := range r.rig.listeners {
		view := l.cfg.keptIndex.view(lane)
		if !view.ready || view.stream != stream {
			return nil
		}
		views = append(views, view)
		ends = append(ends, view.through)
	}
	var named []uint64
	for _, stored := range copies {
		seq := stored.Sequence
		if slices.Contains(ends, seq) || !slices.Contains(recorded, seq) {
			continue
		}
		if !slices.ContainsFunc(views, func(v keptIndexView) bool { return !slices.Contains(v.copies, seq) }) {
			named = append(named, seq)
		}
	}
	return named
}

// failWalk runs a pass of listener 0, holds its walk's read of the kept prefix from one past the
// second newest copy the run kept (bus.Client.NextStoredMessage, as walkKeptCopies sends it), and
// reconnects listener 0 while that read waits, so the walk loses it with its connection. A drain
// reads a kept copy back at its own sequence with the same request (bus.Client.KeptMessageAt), so
// the message one past that copy must not be a kept copy: the proxy would hold that drain's read
// too, and the pass, which waits for its drains, would not end.
func (r *givenUpRun) failWalk(ctx context.Context, op givenUpOp) {
	r.t.Helper()
	if len(r.kept) < 2 {
		r.t.Fatalf("%v: the step needs two copies kept before it, and the run kept %d", op, len(r.kept))
	}
	first := r.kept[len(r.kept)-2]
	if slices.Contains(r.kept, first+1) {
		r.t.Fatalf("%v: the run kept a copy at %d, one past the copy at %d, so the held read would hold a drain's read of that copy too; store a message between them", op, first+1, first)
	}
	filter, err := json.Marshal(bus.KeptTopicPrefix + ">")
	if err != nil {
		r.t.Fatal(err)
	}
	read := r.proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, fmt.Sprintf(`{"seq":%d,"next_by_subj":%s`, first+1, filter))
	defer read.Release()
	l := r.rig.listeners[0]
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		sweepPassEnded(ctx, l.cfg, l.sweep)
	}()
	testwait.Receive(r.t, fmt.Sprintf("listener 0's walk to send its read past the copy at %d", first), read.Held())
	if err := l.harness.client.Connection().ForceReconnect(); err != nil {
		r.t.Fatalf("%v: reconnect listener 0's connection while its walk's read waits: %v", op, err)
	}
	testwait.Receive(r.t, "listener 0's pass whose walk lost its read with its connection to return", returned)
}

func (r *givenUpRun) uncovered(lane keptLane) ([]uint64, uint64) {
	r.t.Helper()
	ctx, cancel := r.ctx()
	defer cancel()
	client := r.client()
	stored, err := readStored(ctx, client, lane.subject())
	if err != nil {
		r.t.Fatalf("read role %s's lane %s: %v", lane.role, lane.subject(), err)
	}
	retained := map[uint64]bool{}
	for _, held := range stored {
		retained[held.Sequence] = true
		if !slices.Contains(r.epoch.ever[lane], held.Sequence) {
			r.t.Fatalf("UNKNOWN: role %s's lane %s holds a copy at %d that the run never kept, so the oracle's record of every copy kept is incomplete", lane.role, lane.subject(), held.Sequence)
		}
	}
	cursor, err := client.ReadKeptRoleCursorAt(ctx, lane.role, lane.cursorSubject())
	if err != nil {
		r.t.Fatalf("read role %s's cursor on %s: %v", lane.role, lane.cursorSubject(), err)
	}
	noticeSubject, err := native.NoticeSubject(contracts.NoProject, r.sender)
	if err != nil {
		r.t.Fatalf("build the notice subject for %s: %v", r.sender, err)
	}
	letters := append(r.rig.envoyLetters(), r.rig.envelopesOn(noticeSubject)...)
	for _, letter := range letters {
		if seq, ok := r.epoch.byEvent[letter.SourceEventID]; ok && isDeadLetter(letter) {
			r.epoch.ended[seq] = true
		}
	}
	expiries, err := readStored(ctx, client, bus.KeptExpiredSubject(lane.role))
	if err != nil {
		r.t.Fatalf("read role %s's expiry notices: %v", lane.role, err)
	}
	for _, msg := range expiries {
		var notice bus.KeptCopyExpiry
		if err := json.Unmarshal(msg.Data, &notice); err != nil {
			r.t.Fatalf("decode the expiry notice at %d: %v", msg.Sequence, err)
		}
		r.epoch.ended[notice.Sequence] = true
	}
	keepFor := ""
	if lane.keepFor > 0 {
		keepFor = lane.keepFor.String()
	}
	for _, notice := range givenUpNoticesOf(r.t, client, lane.role) {
		stretch := [2]uint64{notice.From, notice.Through}
		if notice.KeepFor == keepFor && !slices.Contains(r.epoch.given[lane], stretch) {
			r.epoch.given[lane] = append(r.epoch.given[lane], stretch)
		}
	}
	var missing []uint64
	k := cursor.Cursor.Kept
	for _, s := range r.epoch.ever[lane] {
		r.copies++
		if s > k {
			continue
		}
		r.below++
		if !retained[s] {
			r.removed++
		}
		covered := slices.ContainsFunc(r.epoch.given[lane], func(g [2]uint64) bool { return g[0] <= s && s <= g[1] })
		if covered {
			r.given++
		}
		if r.epoch.ended[s] {
			r.ended++
		}
		if !covered && !r.epoch.ended[s] {
			missing = append(missing, s)
		}
	}
	return missing, k
}

func (r *givenUpRun) check(step int, op givenUpOp, label string) {
	r.t.Helper()
	for _, lane := range r.lanes {
		if missing, k := r.uncovered(lane); len(missing) != 0 {
			r.t.Fatalf("%s, step %d %v: role %s's lane %s was kept the copies %v at or below its cursor %d, with neither a dead letter, an expiry notice nor a given-up notice whose stretch holds them: they were skipped silently", label, step, op, lane.role, lane.subject(), missing, k)
		}
	}
}

// givenUpWant names the kinds of judged copy a run's steps exist to cause, each one at or below a
// lane's cursor: one a given-up notice holds, one with a dead letter or expiry notice, one that
// left the stream. A run that judged none of a kind it wants is not evidence of that kind.
type givenUpWant struct {
	given, ended, removed bool
}

func (r *givenUpRun) play(ops []givenUpOp, label string, want givenUpWant) {
	r.t.Helper()
	for i, op := range ops {
		r.apply(op)
		r.check(i, op, label)
	}
	judged := fmt.Sprintf("%d copies judged, %d at or below a cursor, %d given up, %d with a dead letter or expiry notice, %d that left the stream", r.copies, r.below, r.given, r.ended, r.removed)
	switch {
	case r.copies == 0 || r.below == 0:
		r.t.Fatalf("UNKNOWN: %s enumerated nothing to judge: %s", label, judged)
	case want.given && r.given == 0:
		r.t.Fatalf("UNKNOWN: %s gives a stretch up, and judged no copy a given-up notice holds: %s", label, judged)
	case want.ended && r.ended == 0:
		r.t.Fatalf("UNKNOWN: %s ends copies, and judged none with a dead letter or expiry notice: %s", label, judged)
	case want.removed && r.removed == 0:
		r.t.Fatalf("UNKNOWN: %s removes copies from the stream, and judged none that left it at or below a cursor: %s", label, judged)
	}
}

var givenUpTail = []givenUpOp{
	{kind: opRestart}, {kind: opFresh}, {kind: opKeep}, {kind: opFill, n: 20}, {kind: opKeep}, {kind: opExpired}, {kind: opDrain},
}

func givenUpSeed(seed uint64, steps, lanes int) []givenUpOp {
	rng := rand.New(rand.NewPCG(seed, 0x67697665))
	kinds := []struct {
		kind   string
		weight int
	}{
		{opKeep, 6}, {opFill, 4}, {opExpired, 1}, {opFresh, 1}, {opPass, 2}, {opDrain, 5},
		{opRestart, 1}, {opSnapshot, 1}, {opRestore, 1}, {opReplace, 1}, {opAge, 1}, {opDeleteNamed, 1},
	}
	total := 0
	for _, k := range kinds {
		total += k.weight
	}
	var ops []givenUpOp
	snapshot := false
	for range steps {
		pick := rng.IntN(total)
		var kind string
		for _, k := range kinds {
			if pick < k.weight {
				kind = k.kind
				break
			}
			pick -= k.weight
		}
		if kind == opRestore && !snapshot {
			kind = opSnapshot
		}
		snapshot = snapshot || kind == opSnapshot
		op := givenUpOp{kind: kind, lane: rng.IntN(lanes), listener: rng.IntN(2), n: 1 + rng.IntN(25)}
		ops = append(ops, op)
	}
	return append(ops, givenUpTail...)
}

func givenUpRow(ops ...givenUpOp) []givenUpOp {
	return append(ops, givenUpTail...)
}

// TestNoKeptCopyIsSkippedWithoutANotice plays fixed and seeded sequences of steps over two
// listeners, the first behind a proxy and the second with a pass budget too small to read a lane
// no read has read: keep a copy on one of four lanes, store filler that moves the floor of the
// sweep's own reads (a few filler messages back, by bytes; a drain reads from its cursor however
// old), move the clock past the keep windows or back, run a sweep pass, drain a role, restart a
// listener, snapshot and restore the stream (its sequences go back), replace it (a new identity),
// remove all but its newest messages as age does, delete a copy from inside it, or lose a walk's
// read with its connection. After every step, no lane's stored cursor may stand at or past any copy
// ever kept on it, removed from the stream since or not, that has neither its dead letter or expiry
// notice nor a given-up notice whose stretch holds it. A seeded run deletes only a copy both
// listeners' sweeps and the record name, the copies the sweep can know were there. A run that
// judged no copy at or below a cursor enumerated nothing and fails as UNKNOWN, and so does a fixed
// row that judged none of a kind its steps exist to cause (givenUpWant). A seeded run must end
// copies and need not give any up; the seeded runs together must judge a removed copy. The control
// row writes a cursor past copies deleted from the stream, one a notice covers and one none does,
// and the checker must report exactly the one no notice covers.
func TestNoKeptCopyIsSkippedWithoutANotice(t *testing.T) {
	t.Parallel()
	t.Run("control: the checker reports a cursor written past a copy that left the stream with no notice", func(t *testing.T) {
		t.Parallel()
		run := newGivenUpRun(t, "control")
		lane := run.lanes[0]
		ctx := testwait.Context(t)
		for range 3 {
			run.apply(givenUpOp{kind: opKeep})
		}
		covered, skipped, pending := run.kept[0], run.kept[1], run.kept[2]
		if err := run.client().PublishKeptLaneGivenUp(ctx, bus.KeptLaneGivenUp{Role: lane.role, From: covered, Through: covered, Reason: bus.KeptGivenUpMissing}); err != nil {
			t.Fatalf("write a given-up notice of the copy at %d: %v", covered, err)
		}
		run.apply(givenUpOp{kind: opDelete, n: 0})
		run.apply(givenUpOp{kind: opDelete, n: 0})
		if copies, err := readStored(ctx, run.client(), lane.subject()); err != nil || len(copies) != 1 || copies[0].Sequence != pending {
			t.Fatalf("UNKNOWN: role %s's lane holds %d copies (%v) after the deletes, want only the copy at %d", lane.role, len(copies), err, pending)
		}
		writeCursorOn(t, run.client(), lane, bus.KeptRoleCursor{Kept: skipped}, 0)
		missing, k := run.uncovered(lane)
		if !slices.Equal(missing, []uint64{skipped}) || k != skipped {
			t.Fatalf("the checker reports %v at or below the cursor %d, want exactly the copy at %d: the copies at %d and %d left the stream, and only the one at %d has a notice; the one at %d lies above the cursor", missing, k, skipped, covered, skipped, covered, pending)
		}
	})

	l0, l1 := 0, 1
	other := 2
	ends := givenUpWant{ended: true}
	givesUp := givenUpWant{given: true, ended: true, removed: true}
	fixed := []struct {
		name string
		ops  []givenUpOp
		want givenUpWant
	}{
		{name: "a pass over a lane with copies on both sides of the floor", want: ends, ops: []givenUpOp{
			{kind: opFresh}, {kind: opKeep}, {kind: opFill, n: 20}, {kind: opKeep}, {kind: opPass, listener: l0},
			{kind: opPass, listener: l1}, {kind: opExpired}, {kind: opPass, listener: l0},
		}},
		{name: "r19-replace: a give-up, then a new stream", want: givesUp, ops: givenUpR19(givenUpOp{kind: opReplace}, nil, givenUpOp{kind: opDrain, listener: l0})},
		{name: "r19-restore: a give-up, then the stream's sequences go back", want: givesUp, ops: append([]givenUpOp{{kind: opFill, n: 1}, {kind: opSnapshot}},
			givenUpR19(givenUpOp{kind: opRestore}, nil, givenUpOp{kind: opDrain, listener: l0})...)},
		{name: "r19-record: a give-up, a new stream, a pass, then the other listener's drain", want: givesUp, ops: givenUpR19(givenUpOp{kind: opReplace},
			[]givenUpOp{{kind: opPass, listener: l0}}, givenUpOp{kind: opDrain, listener: l1})},
		{name: "r19 with a restart before the last drain", want: givesUp, ops: givenUpR19(givenUpOp{kind: opReplace},
			[]givenUpOp{{kind: opRestart, listener: l0}}, givenUpOp{kind: opDrain, listener: l0})},
		{name: "r19 with the last drain on the other listener", want: givesUp, ops: givenUpR19(givenUpOp{kind: opReplace}, nil, givenUpOp{kind: opDrain, listener: l1})},
		{name: "a copy ages out before any pass lists its lane", want: givesUp, ops: givenUpRow(
			givenUpOp{kind: opFresh}, givenUpOp{kind: opKeep}, givenUpOp{kind: opFill, n: 3}, givenUpOp{kind: opAge, n: 2},
			givenUpOp{kind: opKeep, lane: other}, givenUpOp{kind: opRestart, listener: l0}, givenUpOp{kind: opPass, listener: l0},
			givenUpOp{kind: opKeep}, givenUpOp{kind: opDrain, listener: l0})},
		{name: "a copy ages out before a pass reads its listed lane, and the floor is the first sequence", want: givesUp, ops: givenUpRow(
			givenUpOp{kind: opFresh}, givenUpOp{kind: opKeep}, givenUpOp{kind: opFill, n: 3}, givenUpOp{kind: opKeep}, givenUpOp{kind: opAge, n: 3},
			givenUpOp{kind: opFloorAtFirst, listener: l1}, givenUpOp{kind: opPass, listener: l1}, givenUpOp{kind: opDrain, listener: l1})},
		{name: "a named copy deleted from inside the stream before a copy that waits", want: givesUp, ops: givenUpRow(
			givenUpOp{kind: opFresh}, givenUpOp{kind: opKeep, lane: other}, givenUpOp{kind: opPass, listener: l0},
			givenUpOp{kind: opKeep}, givenUpOp{kind: opKeep}, givenUpOp{kind: opPass, listener: l0},
			givenUpOp{kind: opDelete, n: 0}, givenUpOp{kind: opDrain, listener: l0})},
		{name: "a named copy deleted from inside the stream before a copy whose hour ended", want: givesUp, ops: givenUpRow(
			givenUpOp{kind: opFresh}, givenUpOp{kind: opKeep, lane: other}, givenUpOp{kind: opPass, listener: l0},
			givenUpOp{kind: opKeep}, givenUpOp{kind: opKeep}, givenUpOp{kind: opPass, listener: l0},
			givenUpOp{kind: opDelete, n: 0}, givenUpOp{kind: opExpired}, givenUpOp{kind: opDrain, listener: l0})},
		// A drain whose next copy waits writes no cursor, so the filler after the first drain is the
		// newest message, which age keeps, and the copy before it leaves the stream.
		{name: "a drain's read by subject starts below the stream's first sequence", want: givesUp, ops: givenUpRow(
			givenUpOp{kind: opFresh}, givenUpOp{kind: opFill, n: 1}, givenUpOp{kind: opKeep}, givenUpOp{kind: opDrain, listener: l0},
			givenUpOp{kind: opFill, n: 1}, givenUpOp{kind: opAge, n: 1}, givenUpOp{kind: opKeep}, givenUpOp{kind: opExpired}, givenUpOp{kind: opDrain, listener: l0})},
		// The filler between the two copies keeps the walk's held read (failWalk) from also holding a
		// drain's read of the second copy back at its sequence.
		{name: "an adopted record, then a walk that fails part way", want: ends, ops: givenUpRow(
			givenUpOp{kind: opFresh}, givenUpOp{kind: opKeep, lane: other}, givenUpOp{kind: opPass, listener: l0}, givenUpOp{kind: opRestart, listener: l0},
			givenUpOp{kind: opKeep}, givenUpOp{kind: opFill, n: 1}, givenUpOp{kind: opKeep}, givenUpOp{kind: opFailWalk}, givenUpOp{kind: opPass, listener: l0},
			givenUpOp{kind: opDrain, listener: l0})},
	}
	for i, row := range fixed {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			newGivenUpRun(t, "fixed-"+strconv.Itoa(i)).play(row.ops, row.name, row.want)
		})
	}
	var removed atomic.Int64
	seeds := t.Name()
	t.Cleanup(func() {
		if !t.Failed() && removed.Load() == 0 {
			t.Errorf("UNKNOWN: the seeded runs of %s judged no copy that left the stream at or below a cursor", seeds)
		}
	})
	for seed := uint64(1); seed <= 16; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			ops := givenUpSeed(seed, 24, 4)
			t.Logf("seed %d plays %v", seed, ops)
			run := newGivenUpRun(t, "seed-"+strconv.FormatUint(seed, 10))
			run.play(ops, fmt.Sprintf("seed %d", seed), ends)
			removed.Add(int64(run.removed))
		})
	}
}

// givenUpR19 keeps a copy, stores a filler past it and removes every message below the filler, as
// age removes them, then keeps a second copy and drains the lane on listener 0: the drain's read
// from the lane's cursor starts below the stream's first sequence, so it gives the stretch that
// held the first copy up (below_base), and the second copy waits. The stream then changes, two
// copies are kept with filler between them, the steps between run, the keep windows end, and the
// last drain runs.
func givenUpR19(change givenUpOp, between []givenUpOp, last givenUpOp) []givenUpOp {
	ops := []givenUpOp{
		{kind: opFresh}, {kind: opKeep}, {kind: opFill, n: 1}, {kind: opAge, n: 1}, {kind: opKeep}, {kind: opDrain, listener: 0},
		change, {kind: opKeep}, {kind: opFill, n: 20}, {kind: opKeep},
	}
	ops = append(ops, between...)
	return append(ops, givenUpOp{kind: opExpired}, last)
}
