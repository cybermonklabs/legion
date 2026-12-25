package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// givenUpOp is one step of TestNoKeptCopyIsSkippedWithoutANotice.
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
	opKeep     = "keep"
	opFill     = "fill"
	opExpired  = "expired"
	opFresh    = "fresh"
	opPass     = "pass"
	opDrain    = "drain"
	opRestart  = "restart"
	opSnapshot = "snapshot"
	opRestore  = "restore"
	opReplace  = "replace"
)

// givenUpRun drives two listeners over two roles' default and 10-minute lanes, with a read
// floor a few filler messages back, and checks after every step that no lane's stored cursor
// passed a copy that has neither its dead letter nor a given-up notice whose stretch holds it.
type givenUpRun struct {
	t        *testing.T
	rig      *hourRig
	lanes    []keptLane
	sender   string
	snapshot *testnats.StreamSnapshot
	filler   []byte
	// below, given and ended count, over the run, the copies at or below their lane's cursor, those
	// a given-up notice covers, and those with a dead letter: the run proves nothing without them.
	below, given, ended int
	copies              int
}

const givenUpFloorBytes = 16_000

func newGivenUpRun(t *testing.T, name string) *givenUpRun {
	t.Helper()
	rig := newHourRig(t)
	for _, l := range rig.listeners {
		l.cfg.keptFloorBytes = givenUpFloorBytes
	}
	run := &givenUpRun{t: t, rig: rig, sender: "ses_given_up_" + name, filler: make([]byte, 2000)}
	for _, role := range []string{"given-up-a-" + name, "given-up-b-" + name} {
		run.lanes = append(run.lanes, keptLane{role: role}, keptLane{role: role, keepFor: 10 * time.Minute})
	}
	return run
}

func (r *givenUpRun) ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.rig.ctx, time.Minute)
}

func (r *givenUpRun) apply(op givenUpOp) {
	r.t.Helper()
	ctx, cancel := r.ctx()
	defer cancel()
	client := r.rig.client()
	switch op.kind {
	case opKeep:
		lane := r.lanes[op.lane]
		item := listenerCopy(lane.role, r.sender, "a copy the property test keeps")
		testwait.Until(r.t, "a copy kept on role "+lane.role+"'s lane", func() (string, bool) {
			_, err := client.PublishStoredAckKeptFor(ctx, lane.subject(), item, bus.KeptMsgID(item.DedupeKey, lane.role), bus.KeepFor(lane.keepFor, item.DedupeKey))
			return fmt.Sprint(err), err == nil
		})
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
		r.snapshot = &snap
	case opRestore:
		if r.snapshot == nil {
			r.t.Fatalf("%v: no snapshot to restore", op)
		}
		restoreNotificationStream(r.t, client, *r.snapshot)
	case opReplace:
		recreateStream(r.t, client, false)
	default:
		r.t.Fatalf("unknown step %v", op)
	}
}

// uncovered is every copy of lane at or below the lane's stored cursor that has neither its dead
// letter nor a given-up notice of the lane whose stretch holds it, read from the stream as stored
// with reads by subject from its first sequence.
func (r *givenUpRun) uncovered(lane keptLane) ([]uint64, uint64) {
	r.t.Helper()
	ctx, cancel := r.ctx()
	defer cancel()
	client := r.rig.client()
	copies, err := readStored(ctx, client, lane.subject())
	if err != nil {
		r.t.Fatalf("read role %s's lane %s: %v", lane.role, lane.subject(), err)
	}
	cursor, err := client.ReadKeptRoleCursorAt(ctx, lane.role, lane.cursorSubject())
	if err != nil {
		r.t.Fatalf("read role %s's cursor on %s: %v", lane.role, lane.cursorSubject(), err)
	}
	ended := map[uint64]bool{}
	for _, letter := range r.rig.envoyLetters() {
		if seq, ok := strings.CutPrefix(letter.DedupeKey, deadLetterKeyPrefix+lane.role+"."); ok {
			if n, err := strconv.ParseUint(seq, 10, 64); err == nil {
				ended[n] = true
			}
		}
	}
	notices, err := readStored(ctx, client, bus.KeptGivenUpSubject(lane.role))
	if err != nil {
		r.t.Fatalf("read role %s's given-up notices: %v", lane.role, err)
	}
	keepFor := ""
	if lane.keepFor > 0 {
		keepFor = lane.keepFor.String()
	}
	var given [][2]uint64
	for _, msg := range notices {
		var notice bus.KeptLaneGivenUp
		if err := json.Unmarshal(msg.Data, &notice); err != nil {
			r.t.Fatalf("decode the given-up notice at %d: %v", msg.Sequence, err)
		}
		if notice.KeepFor == keepFor {
			given = append(given, [2]uint64{notice.From, notice.Through})
		}
	}
	var missing []uint64
	k := cursor.Cursor.Kept
	for _, stored := range copies {
		r.copies++
		s := stored.Sequence
		if s > k {
			continue
		}
		r.below++
		covered := slices.ContainsFunc(given, func(g [2]uint64) bool { return g[0] <= s && s <= g[1] })
		if covered {
			r.given++
		}
		if ended[s] {
			r.ended++
		}
		if !covered && !ended[s] {
			missing = append(missing, s)
		}
	}
	return missing, k
}

func (r *givenUpRun) check(step int, op givenUpOp, label string) {
	r.t.Helper()
	for _, lane := range r.lanes {
		if missing, k := r.uncovered(lane); len(missing) != 0 {
			r.t.Fatalf("%s, step %d %v: role %s's lane %s holds the copies %v at or below its cursor %d with neither a dead letter nor a given-up notice: they were skipped silently", label, step, op, lane.role, lane.subject(), missing, k)
		}
	}
}

func (r *givenUpRun) play(ops []givenUpOp, label string) {
	r.t.Helper()
	for i, op := range ops {
		r.apply(op)
		r.check(i, op, label)
	}
	if r.copies == 0 || r.below == 0 || r.given == 0 || r.ended == 0 {
		r.t.Fatalf("UNKNOWN: enumerated nothing to judge in %s: %d copies read, %d at or below a cursor, %d given up, %d with a dead letter", label, r.copies, r.below, r.given, r.ended)
	}
}

// givenUpTail ends every seeded run with a copy the floor passes and one a drain ends with its
// dead letter, so each run has something of both kinds to judge. It restarts listener 0 first: a
// floor that listener read earlier in the run, reused for up to streamfloor.Reuse, can lie below the
// copy the tail means the floor to pass.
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
		{opRestart, 1}, {opSnapshot, 1}, {opRestore, 1}, {opReplace, 1},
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

// TestNoKeptCopyIsSkippedWithoutANotice plays fixed and seeded sequences of steps over two
// listeners: keep a copy on one of four lanes, store filler that moves the read floor (a few
// filler messages back, by bytes), move the clock past the keep windows or back, run a sweep pass,
// drain a role, restart a listener, snapshot and restore the stream (its sequences go back), or
// replace it (a new identity). After every step, no lane's stored cursor may stand past a copy
// with neither its dead letter nor a given-up notice whose stretch holds it, read from the stream
// as stored. A run that judged no copy at or below a cursor, none given up or none with a dead
// letter fails as UNKNOWN. The control row writes a cursor past a copy by hand, with no notice,
// and the checker must report exactly that copy, not one a notice covers or one above the cursor.
func TestNoKeptCopyIsSkippedWithoutANotice(t *testing.T) {
	t.Parallel()
	t.Run("control: the checker reports a cursor written past a copy with no notice", func(t *testing.T) {
		t.Parallel()
		run := newGivenUpRun(t, "control")
		lane := run.lanes[0]
		ctx := testwait.Context(t)
		run.apply(givenUpOp{kind: opKeep})
		run.apply(givenUpOp{kind: opKeep})
		run.apply(givenUpOp{kind: opKeep})
		copies, err := readStored(ctx, run.rig.client(), lane.subject())
		if err != nil || len(copies) != 3 {
			t.Fatalf("read role %s's lane: %d copies, %v; want 3", lane.role, len(copies), err)
		}
		covered, skipped, pending := copies[0].Sequence, copies[1].Sequence, copies[2].Sequence
		if err := run.rig.client().PublishKeptLaneGivenUp(ctx, bus.KeptLaneGivenUp{Role: lane.role, From: covered, Through: covered, Floor: covered + 1}); err != nil {
			t.Fatalf("write a given-up notice of the copy at %d: %v", covered, err)
		}
		writeCursorOn(t, run.rig.client(), lane, bus.KeptRoleCursor{Kept: skipped}, 0)
		missing, k := run.uncovered(lane)
		if !slices.Equal(missing, []uint64{skipped}) || k != skipped {
			t.Fatalf("the checker reports %v at or below the cursor %d, want exactly the copy at %d: the copy at %d has a notice and the one at %d lies above the cursor", missing, k, skipped, covered, pending)
		}
	})

	l0, l1 := 0, 1
	fixed := []struct {
		name string
		ops  []givenUpOp
	}{
		{name: "r17: a copy the floor passed, then one a drain ends", ops: []givenUpOp{
			{kind: opKeep}, {kind: opFill, n: 20}, {kind: opKeep}, {kind: opExpired}, {kind: opDrain},
		}},
		{name: "a pass over a lane with copies on both sides of the floor", ops: []givenUpOp{
			{kind: opFresh}, {kind: opKeep}, {kind: opFill, n: 20}, {kind: opKeep}, {kind: opPass, listener: l0},
			{kind: opPass, listener: l1}, {kind: opExpired}, {kind: opPass, listener: l0},
		}},
		{name: "r18: the floor moves past a waiting copy, drains on both listeners", ops: []givenUpOp{
			{kind: opFresh}, {kind: opKeep}, {kind: opFill, n: 20}, {kind: opKeep}, {kind: opDrain},
			{kind: opFill, n: 20}, {kind: opKeep}, {kind: opDrain, listener: l0}, {kind: opDrain, listener: l1},
			{kind: opExpired}, {kind: opDrain, listener: l1},
		}},
		{name: "r19-replace: a give-up, then a new stream", ops: givenUpR19(givenUpOp{kind: opReplace}, nil, givenUpOp{kind: opDrain, listener: l0})},
		{name: "r19-restore: a give-up, then the stream's sequences go back", ops: append([]givenUpOp{{kind: opFill, n: 1}, {kind: opSnapshot}},
			givenUpR19(givenUpOp{kind: opRestore}, nil, givenUpOp{kind: opDrain, listener: l0})...)},
		{name: "r19-record: a give-up, a new stream, a pass, then the other listener's drain", ops: givenUpR19(givenUpOp{kind: opReplace},
			[]givenUpOp{{kind: opPass, listener: l0}}, givenUpOp{kind: opDrain, listener: l1})},
		{name: "r19 with a restart before the last drain", ops: givenUpR19(givenUpOp{kind: opReplace},
			[]givenUpOp{{kind: opRestart, listener: l0}}, givenUpOp{kind: opDrain, listener: l0})},
		{name: "r19 with the last drain on the other listener", ops: givenUpR19(givenUpOp{kind: opReplace}, nil, givenUpOp{kind: opDrain, listener: l1})},
	}
	for i, row := range fixed {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			newGivenUpRun(t, "fixed-"+strconv.Itoa(i)).play(row.ops, row.name)
		})
	}
	for seed := uint64(1); seed <= 16; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			ops := givenUpSeed(seed, 24, 4)
			t.Logf("seed %d plays %v", seed, ops)
			newGivenUpRun(t, "seed-"+strconv.FormatUint(seed, 10)).play(ops, fmt.Sprintf("seed %d", seed))
		})
	}
}

// givenUpR19 is a drain that gives up a copy on the first stream, then change, a new copy below
// the old give-up's end and one past the floor, then between, the clock past the keep windows and
// last.
func givenUpR19(change givenUpOp, between []givenUpOp, last givenUpOp) []givenUpOp {
	ops := []givenUpOp{
		{kind: opFresh}, {kind: opKeep}, {kind: opFill, n: 20}, {kind: opKeep}, {kind: opDrain, listener: 0},
		change, {kind: opKeep}, {kind: opFill, n: 20}, {kind: opKeep},
	}
	ops = append(ops, between...)
	return append(ops, givenUpOp{kind: opExpired}, last)
}
