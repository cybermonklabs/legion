package main

import (
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func streamLastSeqOn(t *testing.T, client *bus.Client, subject string) uint64 {
	t.Helper()
	stored, err := client.LastStoredMessage(testwait.Context(t), subject)
	if err != nil {
		t.Fatalf("read the newest message of %s: %v", subject, err)
	}
	return stored.Sequence
}

func (b *blockedLanes) drain(t *testing.T, role string) {
	t.Helper()
	if err := drainKeptRole(testwait.Context(t), b.cfg, role, time.Now); err != nil {
		t.Fatalf("the drain of role %s ended with %v", role, err)
	}
}

func TestAClaimIsServedThoughTheFirstCountFails(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	b.reads.Block(b.block)
	b.countFails.Store(1)
	startWalksThatOnlyClaimsWake(t, b.cfg)

	b.lane.register(t, keptHolderOf(blockedFirst))
	b.lane.claim(t, keptHolderOf(blockedFirst), blockedFirst)

	b.lane.await(t, 1+behindEach)
	awaitKeptHandoversIdle(t, &b.cfg, blockedFirst)
	b.requireGaps(t, "after a count that failed", blockedFirst, b.block)
	if lines := linesIn(b.lane.harness.logs.String(), "listener could not count the kept messages that this server cannot read", map[string]any{"level": "WARN"}); len(lines) != 1 {
		t.Errorf("the listener wrote %d lines on the count that failed, want one: %v", len(lines), lines)
	}
}

func TestABlockThatIsFoundDuringTheCountIsCountedToo(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	b.keep(t, blockedNone, "late")
	late := bus.KeptGap{From: streamLastSeq(t, b.direct), Through: streamLastSeq(t, b.direct)}
	end := b.keep(t, blockedSecond, "end")
	b.reads.Block(b.block)
	b.hold(t, blockedFirst, blockedSecond, blockedNone)
	var asked atomic.Int32
	found := func(filter string) {
		if filter == bus.KeptFilter() && asked.Add(1) == 2 {
			walks := &b.cfg.roleKeepDrains.walks
			b.reads.Block(late)
			walks.noteUnread(walks.view(keptLane{role: blockedNone}, 0).led.leader, late)
		}
	}
	b.onInfo.Store(&found)

	sweepAgain(t, b.cfg, newKeptRoleSweep())

	if asked.Load() < 3 {
		t.Errorf("the stream was asked %d times to count the kept messages, want it asked again after the second block", asked.Load())
	}
	b.requireHanded(t, "with a block found during the count", blockedNone, append([]string{b.before[blockedNone]}, b.behind[blockedNone]...)...)
	b.requireHanded(t, "with a block found during the count", blockedSecond, slices.Concat([]string{b.before[blockedSecond]}, b.behind[blockedSecond], []string{end})...)
	b.requireGaps(t, "with a block found during the count", blockedFirst, b.block)
	for _, role := range []string{blockedSecond, blockedNone} {
		b.requireGaps(t, "with a block found during the count", role, b.block, late)
	}
}

func TestWhatAFormerLeaderCouldNotReadIsForgottenAtTheCount(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	b.reads.Block(b.block)
	finishKeptWalk(t, b.cfg)
	walks := &b.cfg.roleKeepDrains.walks
	if view := walks.view(keptLane{role: blockedFirst}, 0); len(view.led.stretches) != 1 {
		t.Fatalf("the walk noted %+v, want one stretch", view.led.stretches)
	}
	leadAnew(b.cfg, newKeptRoleSweep())

	counted := countUnreadKept(testwait.Context(t), b.cfg)

	if view := walks.view(keptLane{role: blockedFirst}, 0); !counted || len(view.led.stretches) != 0 {
		t.Errorf("after a count that another leader answered, to be told: %t, the listener still notes %+v, want the lanes told and nothing noted", counted, view.led.stretches)
	}
}

func TestAClaimIsServedBeforeTheCountGoesOn(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	b.reads.Block(b.block)
	finishKeptWalk(t, b.cfg)
	walks := &b.cfg.roleKeepDrains.walks
	walks.ask(&keptWalkAwaited{news: walks.view(keptLane{role: blockedFirst}, 0).news, from: 1})
	var waits atomic.Bool
	waits.Store(true)
	counts := func(filter string) {
		if filter == bus.KeptFilter() {
			walks.mu.Lock()
			defer walks.mu.Unlock()
			waits.Store(walks.wanted != 0)
		}
	}
	b.onInfo.Store(&counts)

	counted := countUnreadKept(testwait.Context(t), b.cfg)

	if !counted || waits.Load() {
		t.Errorf("the kept messages were counted: %t, while a claim still waited for its walk: %t; want them counted once the claim was served", counted, waits.Load())
	}
}

func TestALaneWithItsOwnKeepTimeGetsItsGap(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	lane := keptLane{role: blockedFirst, keepFor: 3 * time.Hour}
	keepUnendedOn(t, b.direct, lane)
	inside := keepUnendedOn(t, b.direct, lane)
	behind := keepUnendedOn(t, b.direct, lane)
	b.reads.Block(bus.KeptGap{From: inside, Through: inside})
	b.hold(t, lane.role)

	sweepAgain(t, b.cfg, newKeptRoleSweep())

	stored, err := b.direct.ReadKeptRoleCursorAt(testwait.Context(t), lane.role, lane.cursorSubject())
	if err != nil || stored.Cursor.Kept != behind || !slices.Equal(stored.Cursor.Gaps, []bus.KeptGap{{From: inside, Through: inside}}) || len(b.handed(lane.role)) != 2 {
		t.Errorf("the lane's cursor is %+v (%v) and its holder has %v, want it kept at %d with a gap at %d, and two messages", stored.Cursor, err, b.handed(lane.role), behind, inside)
	}
	if lines := linesIn(b.lane.harness.logs.String(), keptGapLine, map[string]any{"role": lane.role, "keep_for": lane.keepFor.String(), "level": "ERROR"}); len(lines) != 1 {
		t.Errorf("the listener wrote %d lines on the gap that name the lane's keep time, want one", len(lines))
	}
}

func TestARoleWithNothingBehindTheBlockWaitsForNoCount(t *testing.T) {
	t.Parallel()
	const role = "blocked-ahead"
	b := newBlockedLanes(t, takesAll)
	key := b.keep(t, role, "before")
	b.keepAroundABlock(t)
	b.reads.Block(b.block)
	finishKeptWalk(t, b.cfg)
	b.hold(t, role)

	b.drain(t, role)

	b.requireHanded(t, "with nothing behind the block", role, key)
	b.requireGaps(t, "with nothing behind the block", role)
}

func TestAClaimedMessageBehindTheBlockWaitsForNoCount(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	kept, err := readStored(testwait.Context(t), b.direct, bus.KeptRoleSubject(blockedNone))
	if err != nil || len(kept) != 1+behindEach {
		t.Fatalf("read the lane of %s: %d messages (%v), want %d", blockedNone, len(kept), err, 1+behindEach)
	}
	writeCursor(t, b.direct, blockedNone, bus.KeptRoleCursor{Kept: kept[0].Sequence, ForwardUnconfirmed: kept[1].Sequence}, 0)
	b.reads.Block(b.block)
	finishKeptWalk(t, b.cfg)
	b.hold(t, blockedNone)

	b.drain(t, blockedNone)

	b.requireHanded(t, "with a claimed message behind the block", blockedNone, b.behind[blockedNone]...)
	b.requireGaps(t, "with a claimed message behind the block", blockedNone)
}

func TestAGapIsTriedOnceTheClaimedMessagePastItHasLeft(t *testing.T) {
	t.Parallel()
	const role = "blocked-claim-left"
	b := newBlockedLanes(t, takesAll)
	key := b.keep(t, role, "inside")
	inside := streamLastSeq(t, b.direct)
	claimed := keepUnended(t, b.direct, role)
	writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: inside, ForwardUnconfirmed: claimed, Gaps: []bus.KeptGap{{From: inside, Through: inside}}}, 0)
	b.remove(t, claimed)
	finishKeptWalk(t, b.cfg)
	b.hold(t, role)

	b.drain(t, role)

	b.requireHanded(t, "once the claimed message has left", role, key)
	b.requireGaps(t, "once the claimed message has left", role)
}

func TestAListedCopyOfAGapThatHasLeftIsPassed(t *testing.T) {
	t.Parallel()
	const role = "blocked-copy-left"
	b := newBlockedLanes(t, takesAll)
	leaves := keepUnended(t, b.direct, role)
	key := b.keep(t, role, "stays")
	stays := streamLastSeq(t, b.direct)
	last := keepUnended(t, b.direct, role)
	writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: last, Gaps: []bus.KeptGap{{From: leaves, Through: stays}}}, 0)
	finishKeptWalk(t, b.cfg)
	b.remove(t, leaves)
	b.hold(t, role)

	b.drain(t, role)

	b.requireHanded(t, "past a copy that has left", role, key)
	b.requireGaps(t, "past a copy that has left", role)
}

func TestARoleWithNothingBehindItsUnreadRecordIsToldOfOnce(t *testing.T) {
	t.Parallel()
	const role = "blocked-record-alone"
	b := newBlockedLanes(t, takesAll)
	done := keepUnended(t, b.direct, role)
	owed := b.keep(t, role, "owed")
	at := writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: done}, 0)
	b.reads.Block(bus.KeptGap{From: at, Through: at})
	keepUnended(t, b.direct, role+"-other")
	b.hold(t, role)
	sweep := newKeptRoleSweep()

	for range 3 {
		sweepAgain(t, b.cfg, sweep)
	}

	b.requireHanded(t, "with nothing behind the unread record", role)
	b.requireGaps(t, "with nothing behind the unread record", role, bus.KeptGap{Through: at, Cursor: at})
	if lines := linesIn(b.lane.harness.logs.String(), keptCursorGapLine, map[string]any{"role": role, "level": "ERROR"}); len(lines) != 1 {
		t.Errorf("three sweeps wrote %d ERROR lines on the unread record, want one", len(lines))
	}
	if counted := b.counted(t); counted != 1 {
		t.Errorf("three sweeps counted %d unreadable subjects, want one", counted)
	}

	b.reads.Heal()
	sweepAgain(t, b.cfg, sweep)
	b.requireHanded(t, "once the record can be read", role, owed)
	b.requireGaps(t, "once the record can be read", role)
}

func TestTheSweepThatReadsARecordAgainWakesTheRoleForWhatItOwes(t *testing.T) {
	t.Parallel()
	const role = "blocked-record-wake"
	b := newBlockedLanes(t, takesAll)
	done := keepUnended(t, b.direct, role)
	keepUnended(t, b.direct, role)
	at := writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: done}, 0)
	b.reads.Block(bus.KeptGap{From: at, Through: at})
	keepUnended(t, b.direct, role+"-other")
	sweep := newKeptRoleSweep()

	for range 2 {
		sweepAgain(t, b.cfg, sweep)
	}
	b.requireGaps(t, "while nobody can read the record", role, bus.KeptGap{Through: at, Cursor: at})
	if wakes := sweptRoleWakes(t, b.direct, role); len(wakes) != 0 {
		t.Errorf("while nobody can read the record the sweeps woke the role %d times, want none: what it owes is not known", len(wakes))
	}

	b.reads.Heal()
	sweepAgain(t, b.cfg, sweep)
	if wakes := sweptRoleWakes(t, b.direct, role); len(wakes) != 1 {
		t.Errorf("the sweep that read the record again woke the role %d times, want once", len(wakes))
	}
}

func TestARecordThatCanBeReadAgainIsNotReplaced(t *testing.T) {
	t.Parallel()
	s := serveInsideABlock(t, false)
	s.hold(t, s.role)
	end := finishKeptWalk(t, s.cfg).end.Sequence
	startWalksThatOnlyClaimsWake(t, s.cfg)
	var healed atomic.Bool
	s.reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.SequenceRead && read.Seq == end && !healed.Swap(true) {
			s.reads.Heal()
		}
	})

	s.drain(t, s.role)

	if !healed.Load() {
		t.Error("the drain did not read the walk's end, want it to find the record unread first")
	}
	s.requireHanded(t, "with a record that could be read again", s.role, append([]string{s.owed, s.insideKey}, s.behindKeys...)...)
	s.requireGaps(t, "with a record that could be read again", s.role)
	s.requireLines(t, "with a record that could be read again", keptCursorGapLine, 0)
}

func TestWhatCameAfterARecordThatLeftGoesOutThoughItsNumberIsNotKnown(t *testing.T) {
	t.Parallel()
	s := serveInsideABlock(t, false)
	s.hold(t, s.role)
	writeCursor(t, s.direct, s.role, bus.KeptRoleCursor{Kept: s.block.Through, Gaps: []bus.KeptGap{{Through: s.block.Through, Cursor: s.block.Through}}}, s.cursorAt)
	if err := s.direct.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: s.cursorAt + 1}); err != nil {
		t.Fatalf("purge the stream up to the record at %d: %v", s.cursorAt, err)
	}
	s.reads.Heal()
	sweep := newKeptRoleSweep()

	sweepAgain(t, s.cfg, sweep)
	sweepAgain(t, s.cfg, sweep)

	s.requireHanded(t, "after the record has left", s.role, append([]string{s.insideKey}, s.behindKeys...)...)
	s.requireGaps(t, "after the record has left", s.role)
	s.requireLines(t, "after the record has left", keptCursorGoneLine, 1)
}

func TestARecordThatIsReadAgainKeepsTheLanesOtherGaps(t *testing.T) {
	t.Parallel()
	const role = "blocked-two-gaps"
	client := setupPublishTestClient(t)
	harness, _ := heldSessionHarness(t, client)
	unknown, other := bus.KeptGap{Through: 9, Cursor: 7}, bus.KeptGap{From: 12, Through: 14}
	head := bus.KeptRoleCursor{Kept: 20, Gaps: []bus.KeptGap{unknown, other}}
	at := writeCursor(t, client, role, head, 0)
	resolve := func() (*roleKeepLaneCursor, error) {
		lane := &roleKeepLaneCursor{cfg: harness.config, role: role, subject: bus.KeptRoleCursorSubject(role), seq: at,
			cursor: bus.KeptRoleCursor{Kept: head.Kept, Gaps: slices.Clone(head.Gaps)}}
		return lane, lane.resolve(testwait.Context(t), unknown, []bus.KeptGap{{From: 3, Through: 9}})
	}
	want := []bus.KeptGap{{From: 3, Through: 9}, other}

	_, err := resolve()

	if stored, readErr := client.ReadKeptRoleCursor(testwait.Context(t), role); err != nil || readErr != nil || stored.Cursor.Kept != head.Kept || !slices.Equal(stored.Cursor.Gaps, want) {
		t.Errorf("the record is %+v (%v, %v), want it kept at %d with the gaps %+v", stored.Cursor, err, readErr, head.Kept, want)
	}
	if lane, err := resolve(); !errors.Is(err, bus.ErrCursorMoved) || !slices.Equal(lane.cursor.Gaps, head.Gaps) {
		t.Errorf("a drain that read the record before ended with %v and the gaps %+v, want bus.ErrCursorMoved and the ones that it had read, %+v", err, lane.cursor.Gaps, head.Gaps)
	}
}

func TestADrainLeavesTheUnreadRecordToTheListenerThatReadItFirst(t *testing.T) {
	t.Parallel()
	s := serveInsideABlock(t, false)
	s.hold(t, s.role)
	ctx, sweep, lane := testwait.Context(t), newKeptRoleSweep(), keptLane{role: s.role}
	sweepAgain(t, s.cfg, sweep)
	s.reads.Heal()
	if _, walked := walkKeptRoles(ctx, s.cfg, sweep); !walked {
		t.Fatal("the walk of the healed stream did not end")
	}
	head, err := readKeptLaneHead(ctx, s.cfg.client, lane)
	if err != nil {
		t.Fatal(err)
	}
	again, err := json.Marshal(head.cursor)
	if err != nil {
		t.Fatal(err)
	}
	var first sync.Once
	s.reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.SequenceRead && read.Seq == s.cursorAt {
			first.Do(func() {
				if _, err := s.direct.PublishCursorAt(ctx, lane.cursorSubject(), again, head.cursorSeq); err != nil {
					t.Errorf("write the record as another listener: %v", err)
				}
			})
		}
	})

	result, err := walkKeptRole(ctx, s.cfg, lane, keptHolderOf(s.role), liveRoleActEntry, head, time.Now, func(report func()) { report() })

	if err != nil || result.end != roleKeepLaneBusy {
		t.Errorf("the drain ended as %v (%v), want the lane left as busy: another listener wrote its record since", result.end, err)
	}
	s.requireHanded(t, "after another listener wrote the record", s.role, s.behindKeys...)
}

func TestTwoDrainsAtOneUnreadRecordAtTheSameMomentTellOfItOnce(t *testing.T) {
	t.Parallel()
	s := serveInsideABlock(t, false)
	s.hold(t, s.role)
	ctx, lane := bus.WithUnreadableUnreported(testwait.Context(t)), keptLane{role: s.role}
	other := s.cfg
	other.roleKeepDrains = newRoleKeepGuards()
	drains := []listenerDeliveryHandlerConfig{s.cfg, other}
	for _, cfg := range drains {
		finishKeptWalk(t, cfg)
	}
	head, unread := readKeptLaneHead(ctx, s.cfg.client, lane)
	if !head.cursorUnread {
		t.Fatalf("the head that both drains start from is %+v (%v), want its record unread", head, unread)
	}

	for i, cfg := range drains {
		if past, err := goPastUnreadCursor(ctx, cfg, lane, head, unread); err != nil || !slices.Equal(past.cursor.Gaps, []bus.KeptGap{s.unknownGap()}) {
			t.Errorf("drain %d from the one head went past the record to %+v (%v), want the one new record", i+1, past.cursor, err)
		}
		s.requireLines(t, "with two drains from one head", keptCursorGapLine, 1)
		if counted := s.counted(t); counted != 1 {
			t.Errorf("after drain %d the listeners counted %d unreadable subjects, want 1", i+1, counted)
		}
	}
}

func TestADrainWhoseNewRecordComesSecondTellsOfNothing(t *testing.T) {
	t.Parallel()
	s := serveInsideABlock(t, false)
	s.hold(t, s.role)
	ctx, lane := bus.WithUnreadableUnreported(testwait.Context(t)), keptLane{role: s.role}
	finishKeptWalk(t, s.cfg)
	head, unread := readKeptLaneHead(ctx, s.cfg.client, lane)
	if !head.cursorUnread {
		t.Fatalf("the head that the drain starts from is %+v (%v), want its record unread", head, unread)
	}
	former, err := s.direct.ReadKeptRoleCursor(ctx, s.role)
	if err != nil {
		t.Fatal(err)
	}
	gap := s.unknownGap()
	body, err := json.Marshal(bus.KeptRoleCursor{Kept: gap.Through, Gaps: []bus.KeptGap{gap}})
	if err != nil {
		t.Fatal(err)
	}
	stretches := s.cfg.roleKeepDrains.walks.unreadStretches()
	var written atomic.Bool
	s.reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.NextRead && read.Seq == stretches[len(stretches)-1].From && !written.Swap(true) {
			if _, err := s.direct.PublishCursorAt(ctx, lane.cursorSubject(), body, former.Sequence); err != nil {
				t.Errorf("another listener's new record: %v", err)
			}
		}
	})

	if _, err := goPastUnreadCursor(ctx, s.cfg, lane, head, unread); !written.Load() || !errors.Is(err, bus.ErrCursorMoved) {
		t.Errorf("with another listener's record written first (%t) the drain went past with %v, want the cursor moved under its write", written.Load(), err)
	}
	s.requireLines(t, "with another listener's record written first", keptCursorGapLine, 0)
	if counted := s.counted(t); counted != 0 {
		t.Errorf("with another listener's record written first the listener counted %d unreadable subjects, want none", counted)
	}
}
