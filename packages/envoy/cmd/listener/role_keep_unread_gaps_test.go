package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAHolderWhoComesLateGetsTheMessagesOfAReadableGap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		others, late bool
	}{
		{name: "another role's message comes first in the block, and nobody holds the role at the first sweeps", others: true, late: true},
		{name: "its own message comes first in the block, and nobody holds the role at the first sweeps", late: true},
		{name: "another role's message comes first in the block, and the role is held at the first sweep", others: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b := newBlockedLanes(t, takesAll)
			b.keep(t, blockedNone, "start")
			block := bus.KeptGap{From: streamLastSeq(t, b.direct) + 1}
			if row.others {
				keepEndedOnOtherRoles(t, b.direct, "blocked-front", 1)
			}
			first, second := b.keep(t, blockedFirst, "inside-0"), b.keep(t, blockedFirst, "inside-1")
			block.Through = streamLastSeq(t, b.direct)
			behind := b.keep(t, blockedFirst, "behind")
			b.hold(t, blockedNone)
			b.reads.Block(block)
			sweep := newKeptRoleSweep()
			sweepAgain(t, b.cfg, sweep)
			b.requireGaps(t, "while the block cannot be read", blockedFirst, block)

			b.reads.Heal()
			leadAnew(b.cfg, sweep)
			if row.late {
				sweepAgain(t, b.cfg, sweep)
				sweepAgain(t, b.cfg, sweep)
			}
			b.hold(t, blockedFirst)
			sweepAgain(t, b.cfg, sweep)
			sweepAgain(t, b.cfg, sweep)

			b.requireHanded(t, "once the role is held", blockedFirst, first, second, behind)
			b.requireGaps(t, "once the role is held", blockedFirst)
		})
	}
}

func TestTheHourOfAMessageInAReadableGapEndsWithItsNotice(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		others bool
	}{
		{name: "another role's message comes first in the block", others: true},
		{name: "its own message comes first in the block"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role, sender = "blocked-late-hour", "ses_blocked_late_hour_sender"
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			rig := newHourRigOn(t, reads.URL())
			cfg, sweep := rig.listeners[0].cfg, newKeptRoleSweep()
			rig.listeners[0].harness.client = setupPublishTestClient(t)
			keepEnded(t, rig.client(), role+"-other", 0)
			block := bus.KeptGap{From: streamLastSeq(t, rig.client()) + 1}
			if row.others {
				keepEndedOnOtherRoles(t, rig.client(), role+"-front", 1)
			}
			inside := rig.keep(role, outboxCopy(role, sender, "an event in the block"))
			letter := rig.keep(role, listenerCopy(role, sender, "a message in the block"))
			block.Through = letter.sequence
			behind := rig.keep(role, outboxCopy(role, sender, "an event behind the block"))
			reads.Block(block)
			sweepAgain(t, cfg, sweep)
			reads.Heal()
			sweepAgain(t, cfg, sweep)
			sweepAgain(t, cfg, sweep)

			rig.moveClock(roleKeepWindow + time.Minute)
			sweepAgain(t, cfg, sweep)
			sweepAgain(t, cfg, sweep)

			var told []uint64
			for _, notice := range rig.expiryNotices(role) {
				told = append(told, notice.notice.Sequence)
			}
			if want := []uint64{inside.sequence, behind.sequence}; !slices.Equal(told, want) {
				t.Errorf("past the hour Dispatch was told of the events at %v, want %v", told, want)
			}
			if letters := rig.deadLetters(sender, letter.item.EventID); len(letters) != 1 {
				t.Errorf("past the hour the sender of the message in the block has %d dead letters, want one", len(letters))
			}
			if cursor := rig.cursor(role); len(cursor.Gaps) != 0 {
				t.Errorf("past the hour the cursor is %+v, want it with no gap", cursor)
			}
		})
	}
}

func TestAGapStaysWhereItsBlockOpensWhileAWalkIsPastIt(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keep(t, blockedSecond, "waits")
	block := bus.KeptGap{From: streamLastSeq(t, b.direct) + 1}
	inside := b.keep(t, blockedFirst, "inside")
	block.Through = streamLastSeq(t, b.direct)
	behind := b.keep(t, blockedFirst, "behind")
	b.hold(t, blockedFirst)
	b.reads.Block(block)
	sweep := newKeptRoleSweep()
	sweepAgain(t, b.cfg, sweep)
	walks := &b.cfg.roleKeepDrains.walks
	var opened atomic.Bool
	b.reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.NextRead && read.Subject == bus.KeptFilter() && read.Seq == block.Through+1 && !opened.Swap(true) {
			b.reads.Heal()
			walks.forgetUnread(walks.view(keptLane{role: blockedFirst}, 0).led.leader)
		}
	})

	sweepAgain(t, b.cfg, sweep)

	if !opened.Load() {
		t.Fatal("no walk went past the block, so this test shows nothing")
	}
	b.requireGaps(t, "after the walk that went past the block before it opened", blockedFirst, block)
	sweepAgain(t, b.cfg, sweep)
	sweepAgain(t, b.cfg, sweep)
	b.requireHanded(t, "after later walks", blockedFirst, behind, inside)
	b.requireGaps(t, "after later walks", blockedFirst)
}

func TestARoleWhoseOnlyMessagesLieInTheBlockIsToldOfOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		record bool
		line   string
	}{
		{name: "its messages alone", line: keptGapLine},
		{name: "its record lies there too", record: true, line: keptCursorGapLine},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b := newBlockedLanes(t, takesAll)
			b.keep(t, blockedNone, "start")
			block := bus.KeptGap{From: streamLastSeq(t, b.direct) + 1}
			want := []string{b.keep(t, blockedFirst, "inside-0")}
			first := streamLastSeq(t, b.direct)
			want = append(want, b.keep(t, blockedFirst, "inside-1"))
			if row.record {
				writeCursor(t, b.direct, blockedFirst, bus.KeptRoleCursor{Kept: first}, 0)
				want = want[1:]
			}
			block.Through = streamLastSeq(t, b.direct)
			b.keep(t, blockedNone, "behind")
			b.reads.Block(block)
			sweep := newKeptRoleSweep()

			for range 5 {
				sweepAgain(t, b.cfg, sweep)
			}

			if lines := linesIn(b.lane.harness.logs.String(), row.line, map[string]any{"role": blockedFirst, "level": "ERROR"}); len(lines) != 1 {
				t.Errorf("five sweeps wrote %d ERROR lines %.60q for the role, want one", len(lines), row.line)
			}
			b.requireMissing(t, "after five sweeps", blockedFirst)
			if counted := b.counted(t); counted != 1 {
				t.Errorf("five sweeps counted %d unreadable subjects, want one", counted)
			}
			if gaps := b.cursor(t, blockedFirst).Gaps; len(gaps) != 1 || gaps[0].Through != block.Through {
				t.Errorf("after five sweeps the role's cursor names the gaps %+v, want one through %d", gaps, block.Through)
			}

			b.reads.Heal()
			b.hold(t, blockedFirst)
			sweepAgain(t, b.cfg, sweep)
			sweepAgain(t, b.cfg, sweep)
			b.requireHanded(t, "once the block can be read", blockedFirst, want...)
			b.requireGaps(t, "once the block can be read", blockedFirst)
		})
	}
}

func TestALaterBlockOfAnotherRoleHoldsUpNothingBehindTheRecordsBlock(t *testing.T) {
	t.Parallel()
	s := serveInsideABlock(t, false)
	later := bus.KeptGap{From: streamLastSeq(t, s.direct) + 1}
	s.keep(t, blockedNone, "in the later block")
	later.Through = streamLastSeq(t, s.direct)
	s.keep(t, blockedNone, "behind it")
	s.reads.Block(later)
	s.hold(t, s.role)
	sweep := newKeptRoleSweep()

	for range 3 {
		sweepAgain(t, s.cfg, sweep)
	}

	s.requireHanded(t, "with a later block that holds another role's message", s.role, s.behindKeys...)
	s.requireGaps(t, "with a later block that holds another role's message", s.role, s.unknownGap())
	s.requireLines(t, "with a later block that holds another role's message", keptCursorGapLine, 1)
}

func TestALaneWhoseRecordNoServerNamesIsToldOfOnce(t *testing.T) {
	t.Parallel()
	const role = "blocked-unnamed"
	b := newBlockedLanes(t, takesAll)
	b.keep(t, blockedNone, "start")
	block := bus.KeptGap{From: streamLastSeq(t, b.direct) + 1, Through: keepEnded(t, b.direct, role, 0)}
	b.keep(t, blockedNone, "behind")
	b.reads.Block(block)
	answers, answerer := natsgo.NewInbox(), testnats.Connect(t, testnats.URL(t))
	t.Cleanup(answerer.Close)
	testnats.RespondOn(t, answerer, answers, `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 0"}}`)
	relay := testnats.StartUnansweredRelayOn(t, b.reads.URL(), bus.KeptRoleCursorSubject(role))
	relay.Misdirect(0, 1<<10, answers)
	cfg, met, sweep := b.cfg, metrics.New(), newKeptRoleSweep()
	cfg.client = setupPublishTestClientOn(t, relay.URL(), bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(met), "listener"))

	for range 4 {
		sweepAgain(t, cfg, sweep)
	}

	if counted := (&blockedLanes{met: met}).counted(t); counted != 1 || relay.Sent() != 1 {
		t.Errorf("four sweeps counted %d unreadable subjects and wrote the record %d times, want one of each: this server names no record", counted, relay.Sent())
	}
}

func TestARecordThatGoesBadAfterTheWalksPassedIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		damage func(b *blockedLanes, subject string, at uint64)
		handed bool
		lines  int
	}{
		{name: "its block cannot be opened", handed: true, lines: 1, damage: func(b *blockedLanes, _ string, at uint64) { b.reads.Block(bus.KeptGap{From: at, Through: at}) }},
		{name: "it is damaged alone", damage: func(b *blockedLanes, subject string, at uint64) {
			b.reads.Damage(subject, at)
			b.reads.Fail(bustest.LastRead, subject, -1)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role = "blocked-later"
			b := newBlockedLanes(t, takesAll)
			record := keepEnded(t, b.direct, role, 0)
			keepEndedOnOtherRoles(t, b.direct, role+"-other", 1)
			b.hold(t, role)
			sweep := newKeptRoleSweep()
			sweepAgain(t, b.cfg, sweep)
			sweepAgain(t, b.cfg, sweep)
			if sweep.from <= record {
				t.Fatalf("the sweep's next walk begins at %d, want it behind the record at %d", sweep.from, record)
			}
			behind := b.keep(t, role, "behind")
			b.keep(t, blockedNone, "end")
			row.damage(b, bus.KeptRoleCursorSubject(role), record)

			for range 4 {
				sweepAgain(t, b.cfg, sweep)
			}

			var want []string
			if row.handed {
				want = append(want, behind)
			}
			b.requireHanded(t, "after four more sweeps", role, want...)
			if lines := linesIn(b.lane.harness.logs.String(), keptCursorGapLine, map[string]any{"role": role, "level": "ERROR"}); len(lines) != row.lines {
				t.Errorf("four sweeps wrote %d ERROR lines on a gap, want %d", len(lines), row.lines)
			}
			if counted := b.counted(t); counted != 1 {
				t.Errorf("four sweeps counted %d unreadable subjects, want one", counted)
			}
		})
	}
}

func TestTheUnreadNewestMessageOfALaneIsCountedOnceAfterTheSecondSweep(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		older bool
	}{
		{name: "nothing else waits on the lane"},
		{name: "the message before it goes out at the first sweep", older: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b := newBlockedLanes(t, takesAll)
			b.keep(t, blockedSecond, "waits")
			want := []string{b.keep(t, blockedFirst, "before")}
			b.hold(t, blockedFirst)
			sweep := newKeptRoleSweep()
			if !row.older {
				sweepAgain(t, b.cfg, sweep)
			}
			damaged := b.keep(t, blockedFirst, "damaged")
			at := streamLastSeq(t, b.direct)
			b.keep(t, blockedNone, "behind")
			subject := keptLane{role: blockedFirst}.subject()
			b.reads.Damage(subject, at)
			b.reads.Fail(bustest.LastRead, subject, -1)

			var counts []int
			for range 6 {
				sweepAgain(t, b.cfg, sweep)
				counts = append(counts, b.counted(t))
			}

			if !slices.Equal(counts, []int{0, 1, 1, 1, 1, 1}) {
				t.Errorf("after each of six sweeps the count of unreadable subjects was %v, want one from the second sweep on", counts)
			}
			b.requireMissing(t, "after six sweeps", blockedFirst, 1)
			b.requireHanded(t, "after six sweeps", blockedFirst, want...)
			b.reads.Heal()
			if row.older {
				awaitKeptHandoversIdle(t, &b.cfg, blockedFirst)
				b.requireHanded(t, "once the lane can be read", blockedFirst, append(want, damaged)...)
			}
		})
	}
}

func TestAnEndUnderWayIsFinishedOnceItsBlockCanBeRead(t *testing.T) {
	t.Parallel()
	const role, sender = "blocked-ending", "ses_blocked_ending_sender"
	for _, row := range []struct {
		name    string
		reason  rolenotice.Reason
		passed  time.Duration
		record  bool
		letters int
	}{
		{name: "a dead letter for its hour", reason: rolenotice.Expired, passed: roleKeepWindow + time.Minute, letters: 1},
		{name: "a dead letter for a refusal, and no holder", reason: rolenotice.DeliveryMode, passed: 2 * bus.KeptRoleClaimWindow, letters: 1},
		{name: "the record lies in the block too and names an earlier gap", reason: rolenotice.Expired, passed: roleKeepWindow + time.Minute, record: true, letters: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			rig := newHourRigOn(t, reads.URL())
			cfg, sweep := rig.listeners[0].cfg, newKeptRoleSweep()
			rig.listeners[0].harness.client = setupPublishTestClient(t)
			under := bus.KeptRoleCursor{DeadLetter: string(row.reason), Notice: newNoticeIdentity()}
			var earlier laneCopy
			if row.record {
				earlier = rig.keep(role, listenerCopy(role, sender, "a message in the earlier gap"))
				under.Kept, under.Gaps = earlier.sequence, []bus.KeptGap{{From: earlier.sequence, Through: earlier.sequence}}
			} else {
				keepEnded(t, rig.client(), role+"-other", 0)
			}
			ending := rig.keep(role, listenerCopy(role, sender, "a message whose end is under way"))
			under.Claiming = ending.sequence
			block := bus.KeptGap{From: ending.sequence, Through: ending.sequence}
			at := writeCursor(t, rig.client(), role, under, 0)
			if row.record {
				block.Through = at
			}
			rig.keep(role, outboxCopy(role, sender, "an event behind the block"))
			rig.moveClock(row.passed)
			reads.Block(block)
			sweepAgain(t, cfg, sweep)
			sweepAgain(t, cfg, sweep)
			if cursor := rig.cursor(role); len(cursor.Gaps) == 0 || cursor.Kept < ending.sequence {
				t.Fatalf("while the block cannot be read the cursor is %+v, want it past the block with a gap", cursor)
			}

			reads.Heal()
			sweepAgain(t, cfg, sweep)
			sweepAgain(t, cfg, sweep)

			letters := rig.deadLetters(sender, ending.item.EventID)
			if len(letters) != 1 || letters[0].EventID != under.Notice.EventID {
				t.Errorf("once the block can be read the sender has the dead letters %+v, want the one that was under way, %s", letters, under.Notice.EventID)
			}
			if all := len(rig.envoyLetters()); all != row.letters {
				t.Errorf("once the block can be read the senders have %d dead letters, want %d", all, row.letters)
			}
			if cursor := rig.cursor(role); len(cursor.Gaps) != 0 || cursor.Claiming != 0 {
				t.Errorf("once the block can be read the cursor is %+v, want it with no gap and no claim", cursor)
			}
		})
	}
}

func TestGapsThatHoldNothingMoreDoNotCountAgainstTheLimit(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	keepEndedOnOtherRoles(t, b.direct, "blocked-filler", keptGapsMax)
	last := streamLastSeq(t, b.direct)
	cursor := bus.KeptRoleCursor{Kept: last}
	for seq := last - keptGapsMax + 1; seq <= last; seq++ {
		cursor.Gaps = append(cursor.Gaps, bus.KeptGap{From: seq, Through: seq})
	}
	writeCursor(t, b.direct, blockedFirst, cursor, 0)
	block := bus.KeptGap{From: streamLastSeq(t, b.direct) + 1}
	b.keep(t, blockedFirst, "inside")
	block.Through = streamLastSeq(t, b.direct)
	behind := b.keep(t, blockedFirst, "behind")
	b.reads.Block(block)
	b.hold(t, blockedFirst)

	sweepAgain(t, b.cfg, newKeptRoleSweep())

	b.requireHanded(t, "past four gaps with nothing in them and one more block", blockedFirst, behind)
	b.requireGaps(t, "past four gaps with nothing in them and one more block", blockedFirst, block)
	b.requireGapLines(t, "past four gaps with nothing in them and one more block", blockedFirst, block)
}

func TestARecordWhoseNumberTheServerNamedIsReadAlone(t *testing.T) {
	t.Parallel()
	const role = "blocked-named"
	b := newBlockedLanes(t, takesAll)
	done := keepUnended(t, b.direct, role)
	owed := b.keep(t, role, "owed")
	older := writeCursor(t, b.direct, role, bus.KeptRoleCursor{}, 0)
	keepEndedOnOtherRoles(t, b.direct, role+"-other", 1)
	record := writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: done}, older)
	behind := b.keep(t, role, "behind")
	b.keep(t, blockedNone, "end")
	b.reads.Block(bus.KeptGap{From: record, Through: record})
	b.hold(t, role)
	sweep := newKeptRoleSweep()
	sweepAgain(t, b.cfg, sweep)
	b.requireGaps(t, "while the record cannot be read", role, bus.KeptGap{Through: record, Cursor: record})
	var counts atomic.Int32
	counting := func(filter string) {
		if filter == bus.KeptFilter() {
			counts.Add(1)
		}
	}
	b.onInfo.Store(&counting)
	b.drain(t, role)
	b.onInfo.Store(nil)
	if asked := counts.Load(); asked != 0 {
		t.Errorf("a drain had the stream count every kept message %d times, want none: the record's number is known", asked)
	}

	b.reads.Heal()
	b.reads.Damage(bus.KeptRoleCursorSubject(role), older)
	sweepAgain(t, b.cfg, sweep)
	sweepAgain(t, b.cfg, sweep)

	b.requireHanded(t, "with an older record of the lane damaged", role, behind, owed)
	b.requireGaps(t, "with an older record of the lane damaged", role)
}

func TestAGapWhoseWriteGotNoAnswerIsToldOfOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		other bool
		lose  func(hold *testnats.ReplyHold, cancel context.CancelFunc)
	}{
		{name: "the write landed, and the read after it got no answer either", lose: func(_ *testnats.ReplyHold, cancel context.CancelFunc) { cancel() }},
		{name: "another listener's write had landed first", other: true, lose: func(hold *testnats.ReplyHold, _ context.CancelFunc) { hold.Drop() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b := newBlockedLanes(t, takesAll)
			b.keepAroundABlock(t)
			b.reads.Block(b.block)
			b.hold(t, blockedFirst)
			before := b.block.From - 1
			writeCursor(t, b.direct, blockedFirst, bus.KeptRoleCursor{Kept: before}, 0)
			hold := testnats.StartReplyHold(t, b.reads.URL())
			met := metrics.New()
			cfg := b.cfg
			cfg.client = setupPublishTestClientOn(t, hold.URL(), bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(met), "listener"))
			cfg.roleKeepDrains = newRoleKeepGuards()
			lane, now := keptLane{role: blockedFirst}, func() time.Time { return time.Now() }
			drains := []listenerDeliveryHandlerConfig{b.cfg, cfg}
			for _, cfg := range drains {
				finishKeptWalk(t, cfg)
				countUnreadKept(testwait.Context(t), cfg)
			}
			head, err := readKeptLaneHead(testwait.Context(t), b.direct, lane)
			if err != nil {
				t.Fatal(err)
			}
			drain := func(ctx context.Context, cfg listenerDeliveryHandlerConfig) error {
				_, err := walkKeptRole(ctx, cfg, lane, keptHolderOf(lane.role), liveRoleActEntry, head, now, reportsInline)
				return err
			}
			if row.other {
				if err := drain(testwait.Context(t), b.cfg); err != nil {
					t.Fatalf("the other listener's drain ended with %v", err)
				}
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			held, ended := hold.Hold(lane.cursorSubject()), make(chan error, 1)
			go func() { ended <- drain(ctx, cfg) }()
			testwait.Receive(t, "the hold to withhold the answer to the gap's write", held.Withheld())
			row.lose(hold, cancel)
			if err := testwait.Receive(t, "the drain whose write got no answer to end", ended); err == nil && !row.other {
				t.Error("the drain whose write got no answer ended with no error")
			}
			hold.Release()

			if err := drainKeptRole(testwait.Context(t), cfg, lane.role, now); err != nil {
				t.Fatalf("the next drain ended with %v", err)
			}

			b.requireGapLines(t, "after the next drain", lane.role, b.block)
			if counted := b.counted(t) + (&blockedLanes{met: met}).counted(t); counted != 1 {
				t.Errorf("after the next drain the listeners counted %d unreadable subjects, want one", counted)
			}
			b.requireHanded(t, "after the next drain", lane.role, b.behind[lane.role]...)
		})
	}
}

func TestAnEventWaitsForTheMessagesOfAReadableGap(t *testing.T) {
	t.Parallel()
	rig := newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{})
	rig.claimed(t, passHolder, passRole, "INFRA")
	rig.goesSilent()
	inside, done := passEvent(passRole), passEvent(passRole)
	for _, item := range []contracts.Envelope{inside, done} {
		rig.send(t, passOf(t, passDispatch(), item)).require(t, "an event for a silent holder", http.StatusAccepted)
	}
	cfg := *rig.deps.delivery
	awaitKeptHandoversIdle(t, &cfg, passRole)
	kept := rig.stored(t, bus.KeptRoleSubject(passRole))
	rig.writeKeptCursor(t, func(uint64) bus.KeptRoleCursor {
		return bus.KeptRoleCursor{Kept: kept[1].Sequence, Gaps: []bus.KeptGap{{From: kept[0].Sequence, Through: kept[0].Sequence}}}
	})
	finishKeptWalk(t, cfg)
	rig.isLiveAgain()
	rig.holdSendClock()
	sent := passPost(passRole)

	rig.send(t, passOf(t, passDispatch(), sent)).require(t, "a post to a role with a message in a gap that can be read", http.StatusOK)

	requireInOrder(t, "the holder", rig.forwards(t, passHolder), inside, sent)
	awaitKeptHandoversIdle(t, &cfg, passRole)
}

func TestAMessageThatIsDoneWakesNoRole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		want int
		done bool
	}{
		{name: "the later message is done", done: true},
		{name: "the later message is owed", want: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role = "blocked-done-wake"
			b := newBlockedLanes(t, takesAll)
			item := outboxCopy(role, "ses_blocked_done_wake_sender", "an event, which wakes no role")
			ack, err := b.direct.PublishStoredAckKeptFor(testwait.Context(t), bus.KeptRoleSubject(role), item, bus.KeptMsgID(bus.MsgIDKey(item).String(), role), bus.Keep{})
			if err != nil {
				t.Fatalf("keep the event: %v", err)
			}
			later := keepUnended(t, b.direct, role)
			cursor := bus.KeptRoleCursor{Kept: later, Gaps: []bus.KeptGap{{From: ack.Sequence, Through: ack.Sequence}}}
			if !row.done {
				cursor.Gaps[0].Through = later
			}
			writeCursor(t, b.direct, role, cursor, 0)

			sweepAgain(t, b.cfg, newKeptRoleSweep())

			if wakes := sweptRoleWakes(t, b.direct, role); len(wakes) != row.want {
				t.Errorf("with an event waiting in a gap, and %s, the sweep woke the role %d times, want %d", fmt.Sprintf("a message at %d behind it", later), len(wakes), row.want)
			}
			listed := b.cfg.roleKeepDrains.walks.view(keptLane{role: role}, 0).parts[0].copies
			wait := keptLaneWait{lane: keptLane{role: role}, from: ack.Sequence, cursor: cursor, walked: listed}
			if wakes, err := walkedCopyWakesItsRole(testwait.Context(t), b.cfg, wait, time.Now(), nil); err != nil || wakes != (row.want == 1) {
				t.Errorf("of the messages %+v that the walk listed one wakes the role: %t (%v), want %t", listed, wakes, err, row.want == 1)
			}
		})
	}
}

func TestARoleWhoseMessageIsTheLastKeptOneIsToldOfOnce(t *testing.T) {
	t.Parallel()
	const role, other = "blocked-last", "blocked-last-other"
	b := newBlockedLanes(t, takesAll)
	keepUnended(t, b.direct, other)
	key := b.keep(t, role, "inside")
	inside := streamLastSeq(t, b.direct)
	if _, err := b.direct.JS().Publish("notifications.team.filler", []byte("x")); err != nil {
		t.Fatal(err)
	}
	b.reads.Block(bus.KeptGap{From: inside, Through: inside})
	sweep := newKeptRoleSweep()

	for i := range 5 {
		sweepAgain(t, b.cfg, sweep)
		if counted := b.counted(t); counted != 1 {
			t.Errorf("after %d sweeps the count of unreadable subjects is %d, want one for the one gap", i+1, counted)
		}
	}

	if told := linesIn(b.lane.harness.logs.String(), keptGapLine, map[string]any{"role": role, "level": "ERROR"}); len(told) != 1 {
		t.Errorf("five sweeps wrote %d ERROR lines on the gap, want one", len(told))
	}
	b.reads.Heal()
	b.hold(t, role)
	sweepAgain(t, b.cfg, sweep)
	b.requireHanded(t, "once the block can be read", role, key)
	b.requireGaps(t, "once the block can be read", role)
}

func TestARecordDamagedAloneBesideANotedBlockHoldsUpNoSweep(t *testing.T) {
	t.Parallel()
	const role, other = "blocked-record-single", "blocked-record-single-other"
	b := newBlockedLanes(t, takesAll)
	first := keepUnended(t, b.direct, role)
	record := writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: first}, 0)
	keepUnended(t, b.direct, other)
	block := keepUnended(t, b.direct, other)
	keepUnended(t, b.direct, other)
	owed := b.keep(t, role, "owed")
	b.hold(t, role)
	subject := keptLane{role: role}.cursorSubject()
	b.reads.Block(bus.KeptGap{From: block, Through: block})
	b.reads.Damage(subject, record)
	b.reads.Fail(bustest.LastRead, subject, -1)
	sweep := newKeptRoleSweep()

	for range 4 {
		sweepAgain(t, b.cfg, sweep)
	}

	b.requireHanded(t, "with an unread record", role)
	b.requireGapLines(t, "with an unread record", role)
	b.requireGapLines(t, "before the other role's first message is taken", other)
	if counted := b.counted(t); counted != 1 {
		t.Errorf("four sweeps counted %d unreadable subjects, want the unread record once", counted)
	}
	b.reads.Heal()
	sweepAgain(t, b.cfg, sweep)
	b.lane.await(t, 1)
	awaitKeptHandoversIdle(t, &b.cfg, role)
	b.requireHanded(t, "once the record can be read", role, owed)
}

func TestAListenerThatHasWalkedNothingAsksForTheWalkOfAGap(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	b.hold(t, blockedFirst, blockedSecond, blockedNone)
	b.reads.Block(b.block)
	sweepAgain(t, b.cfg, newKeptRoleSweep())
	b.requireGaps(t, "before the block can be read", blockedFirst, b.block)
	b.reads.Heal()
	standby := b.cfg
	standby.roleKeepDrains = newRoleKeepGuards()
	startWalksThatOnlyClaimsWake(t, standby)
	lane := keptLane{role: blockedFirst}

	testwait.Eventually(t, "a listener that had walked nothing to say what lies in the gap", func() bool {
		head, err := readKeptLaneHead(testwait.Context(t), standby.client, lane)
		if err != nil {
			t.Fatal(err)
		}
		look, found := keptLook{cfg: standby, lane: lane, cursor: head.cursor, last: head.last}, 0
		for after := uint64(0); ; found++ {
			stored, err := look.next(testwait.Context(t), after)
			if err != nil {
				return !look.unread && found == 1
			}
			after = stored.Sequence
		}
	})
}

func TestABlockThatGoesBadAfterAWalkIsCountedOnceForEachGap(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	sweep := newKeptRoleSweep()
	sweepAgain(t, b.cfg, sweep)
	b.reads.Block(b.block)
	b.hold(t, blockedFirst)

	if err := drainKeptRole(testwait.Context(t), b.cfg, blockedFirst, b.cfg.now); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the drain that comes to a listed message of the block ended with %v, want bus.ErrUnreadableSubject", err)
	}
	for range 3 {
		sweepAgain(t, b.cfg, sweep)
	}

	gaps := 0
	for _, line := range []string{keptGapLine, keptCursorGapLine} {
		gaps += len(linesIn(b.lane.harness.logs.String(), line, map[string]any{"level": "ERROR"}))
	}
	if counted := b.counted(t); gaps < 2 || counted != gaps {
		t.Errorf("the listener wrote %d lines on gaps and counted %d unreadable subjects, want a count for each line", gaps, counted)
	}
}

func TestADamagedMessageBeforeAnotherRolesBlockIsTold(t *testing.T) {
	t.Parallel()
	const role, other = "blocked-beside", "blocked-beside-other"
	b := newBlockedLanes(t, takesAll)
	damaged := keepUnended(t, b.direct, role)
	after := b.keep(t, role, "after")
	before := b.keep(t, other, "before")
	keepUnended(t, b.direct, other)
	inside := streamLastSeq(t, b.direct)
	keepUnended(t, b.direct, "blocked-beside-behind")
	b.reads.Damage(bus.KeptRoleSubject(role), damaged)
	b.reads.Block(bus.KeptGap{From: inside, Through: inside})
	restarted := b.cfg
	restarted.roleKeepDrains = newRoleKeepGuards()

	var sweep *keptRoleSweep
	for i, cfg := range []listenerDeliveryHandlerConfig{b.cfg, restarted} {
		sweep = newKeptRoleSweep()
		sweepAgain(t, cfg, sweep)
		sweepAgain(t, cfg, sweep)
		b.requireMissing(t, fmt.Sprintf("after two sweeps of listener %d", i), role, slices.Repeat([]int{1}, i+1)...)
	}

	b.hold(t, role, other)
	for range 2 {
		sweepAgain(t, restarted, sweep)
	}
	b.requireHanded(t, "once the role is held", role, after)
	b.requireHanded(t, "once the role is held", other, before)
	b.requireMissing(t, "once the role is held", role, 1, 1)
	b.requireGapLines(t, "once the role is held", role)
	b.requireGapLines(t, "once the role is held", other, bus.KeptGap{From: inside, Through: inside})
	if counted := b.counted(t); counted != 3 {
		t.Errorf("two listeners counted %d unreadable subjects, want the other role's gap once and the missing message once each", counted)
	}
}

func TestAMessagePassedOverAfterItWentBadIsToldAndOneHandedOverBeforeIsNot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		handed bool
		want   []int
	}{
		{name: "a drain passes it over under the next leader", want: []int{1}},
		{name: "this listener hands it over before the next sweep, and then it goes bad", handed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role = "missing-passed-over"
			b := newBlockedLanes(t, takesAll)
			want := []string{b.keep(t, role, "before")}
			key := b.keep(t, role, "damaged")
			damaged := streamLastSeq(t, b.direct)
			if row.handed {
				want = append(want, key)
			}
			want = append(want, b.keep(t, role, "behind"))
			keepUnended(t, b.direct, "missing-passed-over-other")
			sweep := newKeptRoleSweep()
			sweepAgain(t, b.cfg, sweep)
			b.hold(t, role)
			if row.handed {
				b.drain(t, role)
			}
			leadAnew(b.cfg, sweep)
			b.reads.Damage(bus.KeptRoleSubject(role), damaged)

			if err := drainKeptRole(testwait.Context(t), b.cfg, role, b.cfg.now); err != nil && !errors.Is(err, bus.ErrUnreadableSubject) {
				t.Fatalf("the drain that comes to the listed message ended with %v", err)
			}
			b.drain(t, role)
			b.requireHanded(t, "past the damaged message", role, want...)
			for range 3 {
				sweepAgain(t, b.cfg, sweep)
			}

			b.requireMissing(t, "after three sweeps", role, row.want...)
		})
	}
}

func TestAPartWithNoKeptMessageBehindItIsNotedOnceWhileOtherMessagesCome(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	keepUnended(t, b.direct, "blocked-closed")
	filler := func(subject string) {
		t.Helper()
		if _, err := b.direct.JS().Publish(subject, []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	filler(bus.KeptTopicPrefix + "of.no.lane")
	inside := streamLastSeq(t, b.direct)
	b.reads.Block(bus.KeptGap{From: inside, Through: inside})
	sweep := newKeptRoleSweep()

	for range 3 {
		filler("notifications.team.filler")
		sweepAgain(t, b.cfg, sweep)
	}

	if warned := linesIn(b.lane.harness.logs.String(), keptPartLine, map[string]any{"level": "WARN"}); len(warned) != 1 || b.counted(t) != 0 {
		t.Errorf("three sweeps wrote %d warnings on the part and counted %d unreadable subjects, want one warning and no count: no role has a message there", len(warned), b.counted(t))
	}
}

func TestAGapOfARoleWithNothingElseIsToldByTheNextSweepThatCanReadTheRecord(t *testing.T) {
	t.Parallel()
	const role = "blocked-note"
	b := newBlockedLanes(t, takesAll)
	keepUnended(t, b.direct, role)
	inside := streamLastSeq(t, b.direct)
	keepUnended(t, b.direct, "blocked-note-other")
	b.reads.Block(bus.KeptGap{From: inside, Through: inside})
	lane, told := keptLane{role: role}, 0
	writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: inside, EndID: "this-listener", Gaps: []bus.KeptGap{{From: inside, Through: inside}}}, 0)
	b.cfg.roleKeepDrains.notes.Store(lane.cursorSubject(), &keptGapNote{role: role, subject: lane.cursorSubject(), endID: "this-listener", after: inside, report: func() { told++ }})
	sweep := newKeptRoleSweep()

	b.reads.Fail(bustest.LastRead, lane.cursorSubject(), -1)
	if err := b.cfg.roleKeepDrains.settleNote(bus.WithUnreadableUnreported(testwait.Context(t)), b.cfg, lane); err != nil || told != 0 {
		t.Fatalf("with the record unread the gap was told of %d times (%v), want none and no error", told, err)
	}
	b.reads.Fail(bustest.LastRead, lane.cursorSubject(), 0)
	for range 3 {
		sweepAgain(t, b.cfg, sweep)
	}

	if told != 1 {
		t.Errorf("three sweeps that can read the record told of the gap %d times, want once", told)
	}
}

func TestTheFirstCountUnderANextLeaderWaitsForNoFormerOne(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	b.reads.Block(b.block)
	b.countFails.Store(1)
	finishKeptWalk(t, b.cfg)
	if countUnreadKept(testwait.Context(t), b.cfg) {
		t.Fatal("the first count got an answer, so this test shows nothing")
	}
	leadAnew(b.cfg, newKeptRoleSweep())
	finishKeptWalk(t, b.cfg)

	if !countUnreadKept(testwait.Context(t), b.cfg) {
		t.Error("the first count under the next leader waits out the pause of one that failed under the former")
	}
}

func TestALaterForwardWithNoAnswerLeavesNoMessageOfAReadableGapWithoutAWord(t *testing.T) {
	t.Parallel()
	const role, sender = "blocked-later-forward", "ses_blocked_later_forward_sender"
	rig := newHourRigOn(t, testnats.URL(t))
	cfg, sweep := rig.listeners[0].cfg, newKeptRoleSweep()
	keepEnded(t, rig.client(), role+"-other", 0)
	event := rig.keep(role, outboxCopy(role, sender, "an event in the gap"))
	letter := rig.keep(role, listenerCopy(role, sender, "a message in the gap"))
	later := rig.keep(role, listenerCopy(role, sender, "a later message whose forward got no answer"))
	writeCursor(t, rig.client(), role, bus.KeptRoleCursor{
		Kept: letter.sequence, ForwardUnconfirmed: later.sequence, Gaps: []bus.KeptGap{{From: event.sequence, Through: letter.sequence}},
	}, 0)
	sweepAgain(t, cfg, sweep)
	if cursor := rig.cursor(role); len(cursor.Gaps) != 1 || cursor.ForwardUnconfirmed != later.sequence {
		t.Fatalf("with no holder and time left a sweep left the cursor %+v, want the gap and the forward at %d in it", cursor, later.sequence)
	}

	rig.moveClock(roleKeepWindow + time.Minute)
	for range 3 {
		sweepAgain(t, cfg, sweep)
	}

	if notices := rig.expiryNotices(role); len(notices) != 1 || notices[0].notice.Sequence != event.sequence {
		t.Errorf("past the hour Dispatch was told of %+v, want the event in the gap, at %d, once", notices, event.sequence)
	}
	for _, ended := range []laneCopy{letter, later} {
		if letters := rig.deadLetters(sender, ended.item.EventID); len(letters) != 1 {
			t.Errorf("past the hour the sender of the message at %d has %d dead letters, want one", ended.sequence, len(letters))
		}
	}
	if cursor := rig.cursor(role); len(cursor.Gaps) != 0 || cursor.Kept != later.sequence || cursor.ForwardUnconfirmed != 0 {
		t.Errorf("past the hour the cursor is %+v, want it kept at %d with no gap and no forward", cursor, later.sequence)
	}
}

func TestAWaitingMessageThatGoesBadBesideAnotherRolesBlockIsTold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                    string
		another, second, handed bool
		want                    []int
	}{
		{name: "another server leads", another: true, want: []int{1}},
		{name: "one server leads throughout", want: []int{1}},
		{name: "a second block goes bad before the line is out", another: true, second: true, want: []int{1}},
		{name: "it was handed over", another: true, handed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role, other = "missing-beside", "missing-beside-other"
			b := newBlockedLanes(t, takesAll)
			front := keepUnended(t, b.direct, other)
			ended := keepUnended(t, b.direct, role)
			damaged := keepUnended(t, b.direct, role)
			if row.handed {
				ended = damaged
			}
			writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: ended}, 0)
			newest := b.keep(t, role, "newest")
			second := keepUnended(t, b.direct, "missing-beside-second")
			keepUnended(t, b.direct, other)
			sweep := newKeptRoleSweep()
			sweepAgain(t, b.cfg, sweep)

			if row.another {
				leadAnew(b.cfg, sweep)
			}
			b.reads.Block(bus.KeptGap{From: front, Through: front})
			b.reads.Damage(bus.KeptRoleSubject(role), damaged)
			sweepAgain(t, b.cfg, sweep)
			b.requireMissing(t, "after one sweep with the damage", role)
			counted := 1 + len(row.want)
			if row.second {
				b.reads.Block(bus.KeptGap{From: second, Through: second})
				counted++
			}
			sweepAgain(t, b.cfg, sweep)
			b.requireMissing(t, "after two sweeps with the damage", role, row.want...)

			b.hold(t, role)
			sweepAgain(t, b.cfg, sweep)
			sweepAgain(t, b.cfg, sweep)
			b.requireHanded(t, "once the role is held", role, newest)
			b.requireMissing(t, "once the role is held", role, row.want...)
			b.requireGapLines(t, "once the role is held", role)
			if got := b.counted(t); got != counted {
				t.Errorf("once the role is held the listener has counted %d unreadable subjects, want %d: one for each block and each missing message", got, counted)
			}
		})
	}
}

func TestAMessageOfABlockIsToldByItsGapWhateverBecomesOfOneOutside(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		damaged, leaves bool
		want            []int
	}{
		{name: "the one outside can be read"},
		{name: "the one outside goes bad", damaged: true, want: []int{1}},
		{name: "the one outside leaves the stream", leaves: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role = "missing-inside"
			b := newBlockedLanes(t, takesAll)
			ended := keepUnended(t, b.direct, role)
			writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: ended}, 0)
			handed := []string{b.keep(t, role, "inside")}
			inside := streamLastSeq(t, b.direct)
			outside := b.keep(t, role, "outside")
			outsideAt := streamLastSeq(t, b.direct)
			newest := b.keep(t, role, "newest")
			keepUnended(t, b.direct, "missing-inside-other")
			sweep := newKeptRoleSweep()
			sweepAgain(t, b.cfg, sweep)

			block := bus.KeptGap{From: inside, Through: inside}
			b.reads.Block(block)
			switch {
			case row.damaged:
				b.reads.Damage(bus.KeptRoleSubject(role), outsideAt)
			case row.leaves:
				b.remove(t, outsideAt)
			}
			for range 3 {
				sweepAgain(t, b.cfg, sweep)
			}
			b.requireGapLines(t, "with a message in the block", role, block)
			b.requireMissing(t, "with a message in the block", role, row.want...)
			if got := b.counted(t); got != 1+len(row.want) {
				t.Errorf("with a message in the block the listener has counted %d unreadable subjects, want %d", got, 1+len(row.want))
			}

			b.reads.Heal()
			b.hold(t, role)
			sweepAgain(t, b.cfg, sweep)
			if !row.leaves {
				handed = append(handed, outside)
			}
			b.requireHanded(t, "once the block can be read", role, append(handed, newest)...)
			b.requireGaps(t, "once the block can be read", role)
		})
	}
}

func TestAMessageThatOnlyTheNextLeaderReadsIsToldWhereTheRoleIsPastIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		expires, last bool
		want          int
	}{
		{name: "a later message was handed over meanwhile", want: 1},
		{name: "it only expired between the count and the read", expires: true},
		{name: "it is the last one of its role, and this listener hands it over", last: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role, other = "missing-found", "missing-found-other"
			b := newBlockedLanes(t, takesAll)
			b.cfg.roleKeepDrains.walks.startTerm()
			keepUnended(t, b.direct, other)
			first := b.keep(t, role, "first")
			at := streamLastSeq(t, b.direct)
			var want []string
			if !row.last {
				want = append(want, b.keep(t, role, "later"))
			}
			keepUnended(t, b.direct, other)
			b.hold(t, role)
			if row.expires {
				var left atomic.Bool
				b.reads.Before(func(read bustest.StoredRead) {
					if read.Kind == bustest.LastRead && read.Subject == bus.KeptFilter() && !left.Swap(true) {
						b.remove(t, at)
					}
				})
			} else {
				b.reads.Damage(bus.KeptRoleSubject(role), at)
			}
			sweep := newKeptRoleSweep()
			sweepAgain(t, b.cfg, sweep)
			b.requireMissing(t, "after one sweep", role)
			b.requireHanded(t, "after one sweep", role, want...)

			leadAnew(b.cfg, sweep)
			b.reads.Heal()
			if row.last {
				b.drain(t, role)
				want = append(want, first)
			}
			for range 3 {
				sweepAgain(t, b.cfg, sweep)
			}

			b.requireHanded(t, "under the next leader", role, want...)
			b.requireMissing(t, "under the next leader", role)
			told := linesIn(b.lane.harness.logs.String(), keptFoundLine, map[string]any{"role": role, "level": "ERROR"})
			if len(told) != row.want || row.want != 0 && told[0]["sequence"] != float64(at) {
				t.Errorf("under the next leader the sweeps told of %+v, want %d lines on the message at %d", told, row.want, at)
			}
			if counted := b.counted(t); counted != row.want {
				t.Errorf("under the next leader the listener has counted %d unreadable subjects, want %d", counted, row.want)
			}
		})
	}
}

func TestAClaimAsksOnceForWhatNoWalkHasReadBehindItsUnreadRecord(t *testing.T) {
	t.Parallel()
	s := serveInsideABlock(t, false)
	s.hold(t, s.role)
	finishKeptWalk(t, s.cfg)
	keepEndedOnOtherRoles(t, s.direct, "blocked-far", keptSearchMessages/2+1)
	startWalksThatOnlyClaimsWake(t, s.cfg)

	s.drain(t, s.role)

	s.requireLines(t, "with more messages behind the last walk than a drain reads", keptCursorGapLine, 1)
}

func TestAStandbyThatWalkedUnderAFormerLeaderSaysWhatLiesInAGap(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	b.hold(t, blockedFirst, blockedSecond, blockedNone)
	b.reads.Block(b.block)
	sweepAgain(t, b.cfg, newKeptRoleSweep())
	standby := b.cfg
	standby.roleKeepDrains = newRoleKeepGuards()
	finishKeptWalk(t, standby)
	if noted := standby.roleKeepDrains.walks.unreadStretches(); len(noted) != 1 {
		t.Fatalf("the standby's walk noted %+v, want the one block", noted)
	}
	leadAnew(standby, newKeptRoleSweep())
	b.reads.Heal()
	startWalksThatOnlyClaimsWake(t, standby)
	lane := keptLane{role: blockedFirst}

	testwait.Eventually(t, "the standby to say what lies in the gap under the next leader", func() bool {
		head, err := readKeptLaneHead(testwait.Context(t), standby.client, lane)
		if err != nil {
			t.Fatal(err)
		}
		look, found := keptLook{cfg: standby, lane: lane, cursor: head.cursor, last: head.last}, 0
		for after := uint64(0); ; found++ {
			stored, err := look.next(testwait.Context(t), after)
			if err != nil {
				return !look.unread && found == 1
			}
			after = stored.Sequence
		}
	})
}

func TestAListenerRemembersWhatItHandedOverOnlyWhileItSweeps(t *testing.T) {
	t.Parallel()
	const role = "handed-memory"
	b := newBlockedLanes(t, takesAll)
	walks := &b.cfg.roleKeepDrains.walks
	keepUnended(t, b.direct, "handed-memory-other")
	b.keep(t, role, "without-the-sweep")
	b.hold(t, role)
	b.drain(t, role)
	if len(walks.known.former) != 0 || len(walks.known.owed) != 0 {
		t.Errorf("without the sweep the listener remembers %+v and %+v of what it handed over, want nothing", walks.known.former, walks.known.owed)
	}

	walks.startTerm()
	b.keep(t, role, "with-the-sweep")
	handed := streamLastSeq(t, b.direct)
	b.drain(t, role)
	b.reads.Damage(bus.KeptRoleSubject(role), handed)
	keepUnended(t, b.direct, "handed-memory-other")
	sweep := newKeptRoleSweep()
	for range 3 {
		sweepAgain(t, b.cfg, sweep)
	}
	b.requireMissing(t, "with a message that only its hand-over read", role)
}

func TestAFarClaimSearchesNothingBeforeTheSweepsWalk(t *testing.T) {
	t.Parallel()
	const role = "far-healthy"
	b := newBlockedLanes(t, takesAll)
	keepEnded(t, b.direct, role, 0)
	keepEndedOnOtherRoles(t, b.direct, "far-healthy-before", 10)
	sweep := newKeptRoleSweep()
	sweepAgain(t, b.cfg, sweep)
	keepEndedOnOtherRoles(t, b.direct, "far-healthy-swept", 1)
	sweepAgain(t, b.cfg, sweep)
	parts := b.cfg.roleKeepDrains.walks.view(keptLane{role: role}, 0).parts
	if len(parts) != 1 || parts[0].began < 20 {
		t.Fatalf("the sweep left the walks %+v, want one that began behind the twenty messages before it", parts)
	}
	keepEndedOnOtherRoles(t, b.direct, "far-healthy-behind", 5)
	far := b.keep(t, role, "far")
	b.hold(t, role)
	cfg := b.cfg
	cfg.keptSearchMax = 1
	var before, behind atomic.Int64
	b.reads.Before(func(read bustest.StoredRead) {
		switch {
		case read.Kind != bustest.NextRead || read.Subject != bus.KeptFilter():
		case read.Seq < parts[0].began:
			before.Add(1)
		default:
			behind.Add(1)
		}
	})
	startWalksThatOnlyClaimsWake(t, cfg)

	if err := drainKeptRole(testwait.Context(t), cfg, role, cfg.now); err != nil {
		t.Fatalf("the far claim's drain ended with %v", err)
	}

	b.requireHanded(t, "far behind the sweep's walk", role, far)
	if before.Load() != 0 || behind.Load() == 0 {
		t.Errorf("the far claim took %d searches before the start of the sweep's walk and %d behind it, want none before it", before.Load(), behind.Load())
	}
}

func TestOneWarningTellsThatTheStreamGivesNoCount(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	keepUnended(t, b.direct, "uncounted")
	sweep := newKeptRoleSweep()
	warned := func() int {
		return len(linesIn(b.lane.harness.logs.String(), "listener kept role sweep got no count of the stream's kept messages", map[string]any{"level": "WARN"}))
	}
	for i, refused := range []bool{true, true, false, true} {
		if refused {
			b.countFails.Store(1)
		}
		sweepAgain(t, b.cfg, sweep)
		if want := []int{1, 1, 1, 2}[i]; warned() != want {
			t.Errorf("after sweep %d, its count refused: %t, the listener has written %d warnings, want %d", i+1, refused, warned(), want)
		}
	}
}
