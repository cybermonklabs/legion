package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	blockedFirst, blockedSecond, blockedNone = "blocked-first", "blocked-second", "blocked-none"
	blockedServed                            = "blocked-served"
	behindEach                               = 2
	blockedOthers                            = 2
)

type blockedLanes struct {
	reads      *bustest.UnreadableReads
	direct     *bus.Client
	met        *metrics.Registry
	lane       *keptLaneUnderClaim
	cfg        listenerDeliveryHandlerConfig
	block      bus.KeptGap
	before     map[string]string
	inside     map[string]string
	behind     map[string][]string
	onInfo     atomic.Pointer[func(filter string)]
	countFails atomic.Int32
}

func newBlockedLanes(t *testing.T, forward func(attempt int, holder string, item contracts.Envelope) error) *blockedLanes {
	t.Helper()
	b := &blockedLanes{met: metrics.New(), before: map[string]string{}, inside: map[string]string{}, behind: map[string][]string{}}
	infos := testnats.StartPublishRewriteRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO."+bus.Stream, func(request []byte) ([]byte, error) {
		var asked struct {
			Filter string `json:"subjects_filter"`
			Offset int    `json:"offset"`
		}
		if json.Unmarshal(request, &asked) != nil || asked.Offset != 0 {
			return request, nil
		}
		if hook := b.onInfo.Load(); hook != nil {
			(*hook)(asked.Filter)
		}
		if asked.Filter == bus.KeptFilter() && b.countFails.Add(-1) >= 0 {
			return []byte("{"), nil
		}
		return request, nil
	})
	b.reads = bustest.StartUnreadableReads(t, infos.URL())
	client := setupPublishTestClientOn(t, b.reads.URL(),
		bus.WithLogger(slog.New(slog.NewJSONHandler(&cmdtest.LockedBuffer{}, nil))),
		bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(b.met), "listener"))
	harness, _ := heldSessionHarness(t, client)
	b.direct = setupPublishTestClient(t)
	b.lane = newKeptLaneUnderClaim(t, harness, forward)
	b.cfg = *b.lane.deps.delivery
	return b
}

func takesAll(int, string, contracts.Envelope) error { return nil }

func (b *blockedLanes) keep(t *testing.T, role, words string) string {
	t.Helper()
	return b.lane.keep(t, role, role+"-"+words, 1)[0]
}

func (b *blockedLanes) keepAroundABlock(t *testing.T) {
	t.Helper()
	for _, role := range []string{blockedFirst, blockedSecond, blockedNone} {
		b.before[role] = b.keep(t, role, "before")
	}
	b.block.From = streamLastSeq(t, b.direct) + 1
	b.inside[blockedFirst] = b.keep(t, blockedFirst, "inside")
	keepEndedOnOtherRoles(t, b.direct, "blocked-other", blockedOthers)
	b.inside[blockedSecond] = b.keep(t, blockedSecond, "inside")
	b.block.Through = streamLastSeq(t, b.direct)
	for i := range behindEach {
		for _, role := range []string{blockedFirst, blockedSecond, blockedNone} {
			b.behind[role] = append(b.behind[role], b.keep(t, role, fmt.Sprintf("behind-%d", i)))
		}
	}
}

func (b *blockedLanes) requireOneCountForEachGap(t *testing.T, when string) {
	t.Helper()
	gaps := 0
	for _, line := range []string{keptGapLine, keptCursorGapLine} {
		gaps += len(linesIn(b.lane.harness.logs.String(), line, map[string]any{"level": "ERROR"}))
	}
	if counted := b.counted(t); gaps != 2+blockedOthers || counted != gaps {
		t.Errorf("%s the listeners wrote %d lines on gaps and counted %d unreadable subjects, want one of each for the %d roles with a message in the block", when, gaps, counted, 2+blockedOthers)
	}
}

func (b *blockedLanes) hold(t *testing.T, roles ...string) {
	t.Helper()
	for _, role := range roles {
		claimRoleWith(t, b.lane.harness, keptHolderOf(role), role, liveRoleActEntry)
	}
}

func (b *blockedLanes) handed(role string) []string {
	b.lane.mu.Lock()
	defer b.lane.mu.Unlock()
	var keys []string
	for _, handed := range b.lane.handed {
		if handed.holder == keptHolderOf(role) {
			keys = append(keys, handed.key)
		}
	}
	return keys
}

func (b *blockedLanes) requireHanded(t *testing.T, when, role string, want ...string) {
	t.Helper()
	if got := b.handed(role); !slices.Equal(got, want) {
		t.Errorf("%s the holder of %s has %v, want %v", when, role, got, want)
	}
}

func (b *blockedLanes) cursor(t *testing.T, role string) bus.KeptRoleCursor {
	t.Helper()
	stored, err := b.direct.ReadKeptRoleCursor(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read role %s's cursor: %v", role, err)
	}
	return stored.Cursor
}

func (b *blockedLanes) requireGaps(t *testing.T, when, role string, want ...bus.KeptGap) {
	t.Helper()
	if cursor := b.cursor(t, role); !slices.Equal(cursor.Gaps, want) {
		t.Errorf("%s role %s's cursor is %+v, want the gaps %+v", when, role, cursor, want)
	}
}

func (b *blockedLanes) requireGapLines(t *testing.T, when, role string, want ...bus.KeptGap) {
	t.Helper()
	var got []bus.KeptGap
	for _, line := range linesIn(b.lane.harness.logs.String(), keptGapLine, map[string]any{"role": role, "level": "ERROR"}) {
		from, _ := line["from_sequence"].(float64)
		through, _ := line["through_sequence"].(float64)
		got = append(got, bus.KeptGap{From: uint64(from), Through: uint64(through)})
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s the listener reported the gaps %+v for role %s, want one ERROR line for each of %+v", when, got, role, want)
	}
}

func (b *blockedLanes) counted(t *testing.T) int {
	t.Helper()
	reply := httptest.NewRecorder()
	b.met.Handler().ServeHTTP(reply, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	counted, _ := bodySeriesValue(reply.Body.String(), `envoy_unreadable_subject_total{stream="ENVOY_NOTIFICATIONS",writer="listener_role"}`)
	return int(counted)
}

func leadAnew(cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) {
	former := func(leader *bus.StreamLeader) {
		if leader.Name != "" {
			leader.Name = "former"
		}
	}
	alterKeptWalks(cfg, func(walk *keptCopyWalk) { former(&walk.leader) })
	walks := &cfg.roleKeepDrains.walks
	walks.mu.Lock()
	defer walks.mu.Unlock()
	former(&walks.unread.leader)
	former(&walks.reads.leader)
	former(&sweep.leader)
}

func TestABlockThatNATSCannotReadHoldsUpNoMessageBehindIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hand func(t *testing.T, b *blockedLanes)
	}{
		{name: "the sweep hands over", hand: func(t *testing.T, b *blockedLanes) {
			b.hold(t, blockedFirst, blockedSecond, blockedNone)
			sweepAgain(t, b.cfg, newKeptRoleSweep())
			b.requireOneCountForEachGap(t, "after one pass")
		}},
		{name: "claims, with no sweep", hand: func(t *testing.T, b *blockedLanes) {
			startWalksThatOnlyClaimsWake(t, b.cfg)
			for _, role := range []string{blockedFirst, blockedSecond, blockedNone} {
				b.lane.register(t, keptHolderOf(role))
				b.lane.claim(t, keptHolderOf(role), role)
			}
			b.lane.await(t, 3*(1+behindEach))
			for _, role := range []string{blockedFirst, blockedSecond, blockedNone} {
				awaitKeptHandoversIdle(t, &b.cfg, role)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b := newBlockedLanes(t, takesAll)
			b.keepAroundABlock(t)
			b.reads.Block(b.block)

			row.hand(t, b)

			for _, role := range []string{blockedFirst, blockedSecond, blockedNone} {
				b.requireHanded(t, "past the block", role, append([]string{b.before[role]}, b.behind[role]...)...)
			}
			for _, role := range []string{blockedFirst, blockedSecond} {
				b.requireGaps(t, "past the block", role, b.block)
				b.requireGapLines(t, "past the block", role, b.block)
			}
			b.requireGaps(t, "with nothing in the block", blockedNone)
			b.requireGapLines(t, "with nothing in the block", blockedNone)
			requireNoGapLineNames(t, b.lane.harness.logs.String(), strings.TrimPrefix(b.inside[blockedFirst], roleForwardDedupePrefix))
		})
	}
}

func TestTheMessagesOfAGapGoOutOnceTheyCanBeRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		restart bool
		opens   func(b *blockedLanes, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep)
	}{
		{name: "another server leads", opens: func(_ *blockedLanes, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) { leadAnew(cfg, sweep) }},
		{name: "the only server reads the block again", opens: func(*blockedLanes, listenerDeliveryHandlerConfig, *keptRoleSweep) {}},
		{name: "the listener restarts and then another server leads", restart: true, opens: func(_ *blockedLanes, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) { leadAnew(cfg, sweep) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b := newBlockedLanes(t, takesAll)
			b.keepAroundABlock(t)
			b.reads.Block(b.block)
			b.hold(t, blockedFirst, blockedSecond, blockedNone)
			cfg, sweep := b.cfg, newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			if row.restart {
				cfg.roleKeepDrains, sweep = newRoleKeepGuards(), newKeptRoleSweep()
				sweepAgain(t, cfg, sweep)
			}
			late := b.keep(t, blockedFirst, "late")
			sweepAgain(t, cfg, sweep)
			sweepAgain(t, cfg, sweep)
			want := func(role string, more ...string) []string {
				return append(append([]string{b.before[role]}, b.behind[role]...), more...)
			}
			b.requireHanded(t, "while the block cannot be read", blockedFirst, want(blockedFirst, late)...)
			b.requireGaps(t, "after a later message", blockedFirst, b.block)
			kept := b.cursor(t, blockedFirst).Kept

			b.reads.Heal()
			row.opens(b, cfg, sweep)
			sweepAgain(t, cfg, sweep)
			sweepAgain(t, cfg, sweep)

			b.requireHanded(t, "once the block can be read", blockedFirst, want(blockedFirst, late, b.inside[blockedFirst])...)
			b.requireHanded(t, "once the block can be read", blockedSecond, want(blockedSecond, b.inside[blockedSecond])...)
			b.requireHanded(t, "once the block can be read", blockedNone, want(blockedNone)...)
			for _, role := range []string{blockedFirst, blockedSecond} {
				b.requireGaps(t, "once its message has gone out", role)
				b.requireGapLines(t, "through all of it", role, b.block)
			}
			if after := b.cursor(t, blockedFirst).Kept; after != kept {
				t.Errorf("the message of the gap moved the lane's cursor from %d to %d, want it left where it was", kept, after)
			}
		})
	}
}

func TestADrainThatFindsTheBlockReadableWritesNoGap(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	b.reads.Block(b.block)
	sweepAgain(t, b.cfg, newKeptRoleSweep())
	b.reads.Heal()
	b.hold(t, blockedFirst)

	if err := drainKeptRole(testwait.Context(t), b.cfg, blockedFirst, time.Now); err != nil {
		t.Fatalf("drain role %s's lane: %v", blockedFirst, err)
	}

	b.requireHanded(t, "from a block that opened after the walk", blockedFirst, append([]string{b.before[blockedFirst], b.inside[blockedFirst]}, b.behind[blockedFirst]...)...)
	b.requireGaps(t, "from a block that opened after the walk", blockedFirst)
	b.requireGapLines(t, "from a block that opened after the walk", blockedFirst)
}

func TestMessagesThatAWalkReadBeforeTheirBlockWentBadAreNotedAsAGap(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	sweep := newKeptRoleSweep()
	sweepAgain(t, b.cfg, sweep)
	b.reads.Block(b.block)
	b.hold(t, blockedFirst, blockedSecond, blockedNone)

	sweepAgain(t, b.cfg, sweep)

	for _, role := range []string{blockedFirst, blockedSecond, blockedNone} {
		b.requireHanded(t, "past a block that went bad after a walk", role, append([]string{b.before[role]}, b.behind[role]...)...)
	}
	b.requireGaps(t, "past a block that went bad after a walk", blockedFirst, b.block)
	b.requireGaps(t, "past a block that went bad after a walk", blockedSecond, b.block)
	b.requireGaps(t, "past a block that went bad after a walk", blockedNone)
}

func TestAClaimGetsPastAListedCopyWhoseBlockWentBad(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	sweepAgain(t, b.cfg, newKeptRoleSweep())
	b.reads.Block(b.block)
	startWalksThatOnlyClaimsWake(t, b.cfg)

	b.lane.register(t, keptHolderOf(blockedFirst))
	b.lane.claim(t, keptHolderOf(blockedFirst), blockedFirst)

	b.lane.await(t, 1+behindEach)
	awaitKeptHandoversIdle(t, &b.cfg, blockedFirst)
	b.requireHanded(t, "past the listed copy", blockedFirst, append([]string{b.before[blockedFirst]}, b.behind[blockedFirst]...)...)
	b.requireGaps(t, "past the listed copy", blockedFirst, b.block)
	b.requireGapLines(t, "past the listed copy", blockedFirst, b.block)
}

func TestTheCountTakesInTheMessagesThatCameAfterItsReading(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	b.reads.Block(b.block)
	b.hold(t, blockedNone)
	var once sync.Once
	var late string
	hook := func(filter string) {
		if filter == bus.KeptFilter() && len(b.cfg.roleKeepDrains.walks.unreadStretches()) != 0 {
			once.Do(func() {
				item := listenerTestEnvelope(contracts.RoleTopicPrefix+blockedNone, "blocked-none-late")
				if _, err := b.direct.PublishStoredAckKeptFor(context.Background(), bus.KeptRoleSubject(blockedNone), item, bus.KeptMsgID(bus.MsgIDKey(item).String(), blockedNone), bus.Keep{}); err != nil {
					t.Errorf("keep a message while the stream counts: %v", err)
				}
				late = roleForwardDedupePrefix + item.DedupeKey
			})
		}
	}
	b.onInfo.Store(&hook)

	sweep := newKeptRoleSweep()
	sweepAgain(t, b.cfg, sweep)
	b.onInfo.Store(nil)
	sweepAgain(t, b.cfg, sweep)

	if late == "" {
		t.Fatal("no message was kept while the stream counted, so this test shows nothing")
	}
	b.requireHanded(t, "with a message kept during the count", blockedNone, append(append([]string{b.before[blockedNone]}, b.behind[blockedNone]...), late)...)
	b.requireGaps(t, "with a message kept during the count", blockedNone)
	b.requireGapLines(t, "with a message kept during the count", blockedNone)
}

func (w *keptWalks) unreadStretches() []bus.KeptGap {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.unread.stretches
}

func TestALaterWriteOfTheCursorKeepsTheGaps(t *testing.T) {
	t.Parallel()
	const role, sender = "blocked-later-write", "ses_blocked_later_write_sender"
	for _, row := range []struct {
		name    string
		forward func(attempt int, holder string, item contracts.Envelope) error
		now     time.Duration
		moves   bool
		held    bool
	}{
		{name: "a forward", forward: takesAll, moves: true, held: true},
		{name: "a release after a forward that failed", forward: func(int, string, contracts.Envelope) error { return errors.New("the forward fails") }, held: true},
		{name: "a dead letter", forward: takesAll, now: roleKeepWindow + time.Minute, moves: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b := newBlockedLanes(t, row.forward)
			waiting := keepUnended(t, b.direct, role)
			kept := keepUnended(t, b.direct, role)
			gap := bus.KeptGap{From: waiting, Through: waiting}
			written := writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: kept, Gaps: []bus.KeptGap{gap}}, 0)
			next := keepCopyFrom(t, b.direct, role, sender)
			if row.held {
				b.hold(t, role)
			}
			head, err := readKeptLaneHead(testwait.Context(t), b.cfg.client, keptLane{role: role})
			if err != nil {
				t.Fatal(err)
			}
			holder := ""
			if row.held {
				holder = keptHolderOf(role)
			}

			walkKeptRole(testwait.Context(t), b.cfg, keptLane{role: role}, holder, liveRoleActEntry, head, func() time.Time { return time.Now().Add(row.now) }, func(report func()) { report() })

			stored, err := b.direct.ReadKeptRoleCursor(testwait.Context(t), role)
			want := kept
			if row.moves {
				want = next
			}
			if err != nil || stored.Sequence == written || stored.Cursor.Kept != want || !slices.Equal(stored.Cursor.Gaps, []bus.KeptGap{gap}) {
				t.Errorf("%s left the cursor %+v at %d (%v), want a new one, kept %d, that still names the gap %+v", row.name, stored.Cursor, stored.Sequence, err, want, gap)
			}
		})
	}
}

func keepCopyFrom(t *testing.T, client *bus.Client, role, sender string) uint64 {
	t.Helper()
	item := listenerCopy(role, sender, "a copy that names its sender")
	ack, err := client.PublishStoredAckKeptFor(testwait.Context(t), bus.KeptRoleSubject(role), item, bus.KeptMsgID(bus.MsgIDKey(item).String(), role), bus.Keep{})
	if err != nil {
		t.Fatalf("keep a copy of %s on role %s's lane: %v", sender, role, err)
	}
	return ack.Sequence
}

func TestACursorWriteOfAGapWhoseAnswerIsLostIsSettledByTheGap(t *testing.T) {
	t.Parallel()
	const role = "blocked-lost-answer"
	gap := bus.KeptGap{From: 4, Through: 9}
	for _, row := range []struct {
		name   string
		within uint64
		cursor bus.KeptRoleCursor
		stored bus.KeptRoleCursor
		landed bool
	}{
		{name: "a message in the gap that landed", within: 9, cursor: bus.KeptRoleCursor{Kept: 6}, stored: bus.KeptRoleCursor{Kept: 20, Gaps: []bus.KeptGap{{From: 7, Through: 9}}}, landed: true},
		{name: "a message in the gap that did not", within: 9, cursor: bus.KeptRoleCursor{Kept: 6}, stored: bus.KeptRoleCursor{Kept: 20, Gaps: []bus.KeptGap{gap}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := setupPublishTestClient(t)
			harness, _ := heldSessionHarness(t, client)
			writeCursor(t, client, role, row.stored, 0)
			lane := &roleKeepLaneCursor{cfg: harness.config, role: role, subject: bus.KeptRoleCursorSubject(role), seq: 1 << 40,
				cursor: bus.KeptRoleCursor{Kept: 20, Gaps: []bus.KeptGap{gap}}, within: row.within}
			unsettled := &unsettledConfirm{role: role, subject: lane.subject, kept: row.cursor.Kept, stands: lane.stands(row.cursor)}

			landed, err := unsettled.stored(testwait.Context(t), harness.config)

			if err != nil || landed != row.landed {
				t.Errorf("the write of %+v reads as landed %t (%v) over the stored %+v, want %t", lane.record(row.cursor), landed, err, row.stored, row.landed)
			}
		})
	}
}

func TestARepeatOfAMessageInAGapIsAnsweredAsKept(t *testing.T) {
	t.Parallel()
	const role = "blocked-repeat"
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "blocked-repeat-inside")
	kept, err := keepRoleMessage(harness.config, role, item, bus.Keep{})
	if err != nil {
		t.Fatalf("keep the message: %v", err)
	}
	later := keepUnended(t, harness.client, role)
	written := writeCursor(t, harness.client, role, bus.KeptRoleCursor{Kept: later, Gaps: []bus.KeptGap{{From: kept.sequence, Through: kept.sequence}}}, 0)

	repeat, err := keepRoleMessage(harness.config, role, item, bus.Keep{})

	if err != nil || !repeat.repeat || repeat.sequence != kept.sequence {
		t.Errorf("a repeat of the message at %d, which lies in a gap, was answered with the copy at %d, a repeat: %t (%v); want the one that is kept", kept.sequence, repeat.sequence, repeat.repeat, err)
	}
	writeCursor(t, harness.client, role, bus.KeptRoleCursor{Kept: later}, written)
	if again, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil || again.sequence == kept.sequence {
		t.Errorf("a repeat of the message at %d, handed over since, was answered with the copy at %d (%v), want a new one", kept.sequence, again.sequence, err)
	}
}

func TestAMessageWhoseHourEndsInAGapIsToldToDispatchOnceItCanBeRead(t *testing.T) {
	t.Parallel()
	const role, sender = "blocked-expired", "ses_blocked_expired_sender"
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	rig := newHourRigOn(t, reads.URL())
	cfg, sweep := rig.listeners[0].cfg, newKeptRoleSweep()
	rig.listeners[0].harness.client = setupPublishTestClient(t)
	keepEnded(t, rig.client(), role+"-other", 0)
	inside := rig.keep(role, outboxCopy(role, sender, "an event in the block"))
	letter := rig.keep(role, listenerCopy(role, sender, "a message in the block"))
	behind := rig.keep(role, outboxCopy(role, sender, "an event behind the block"))
	block := bus.KeptGap{From: inside.sequence, Through: letter.sequence}
	reads.Block(block)
	sweepAgain(t, cfg, sweep)
	if cursor := rig.cursor(role); cursor.Kept != block.Through || cursor.Claiming != 0 || !slices.Equal(cursor.Gaps, []bus.KeptGap{block}) {
		t.Fatalf("with no holder the pass left the cursor %+v, want it past the block with the gap %+v", cursor, block)
	}
	rig.moveClock(roleKeepWindow + time.Minute)
	sweepAgain(t, cfg, sweep)
	rig.waitPassed(role, behind.sequence)
	if notices := rig.expiryNotices(role); len(notices) != 1 || notices[0].notice.Sequence != behind.sequence {
		t.Fatalf("while the block cannot be read Dispatch was told of %+v, want the event behind it alone", notices)
	}

	reads.Heal()
	sweepAgain(t, cfg, sweep)
	sweepAgain(t, cfg, sweep)

	notices := rig.expiryNotices(role)
	if len(notices) != 2 || notices[1].notice.Sequence != inside.sequence {
		t.Errorf("once the block can be read Dispatch was told of %+v, want the event in it, at %d, once", notices, inside.sequence)
	}
	if letters := rig.deadLetters(sender, letter.item.EventID); len(letters) != 1 {
		t.Errorf("once the block can be read the sender of the message in it has %d dead letters, want one", len(letters))
	}
	if cursor := rig.cursor(role); len(cursor.Gaps) != 0 || cursor.Kept != behind.sequence {
		t.Errorf("after both ended the cursor is %+v, want it kept at %d with no gap", cursor, behind.sequence)
	}
}

func TestAForwardWithNoAnswerWhoseBlockThenGoesBadMayHaveArrived(t *testing.T) {
	t.Parallel()
	const role, holder = "blocked-unanswered", "ses_blocked_unanswered_holder"
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	hours := newHourRigOn(t, reads.URL())
	l := hours.listeners[0]
	met := metrics.New()
	rig := &passRig{pass: newRolePass(l.route, newRolePassGauge(met), newListenerRequests(met), logging.New("test"))}
	if err := rig.pass.subscribe(); err != nil {
		t.Fatalf("subscribe to the hand-overs: %v", err)
	}
	rig.service = testnats.Connect(t, hours.uri, natsgo.CustomInboxPrefix(natsgrant.RoleServiceInbox))
	t.Cleanup(rig.service.Close)
	direct := setupPublishTestClient(t)
	item, behind := passEvent(role), passEvent(role)
	for _, sent := range []contracts.Envelope{item, behind} {
		rig.send(t, passOf(t, passDispatch(), sent)).require(t, "an event for a role with no holder", http.StatusAccepted)
		hours.settle(role)
	}
	kept, err := direct.NextStoredMessage(testwait.Context(t), bus.KeptRoleSubject(role), 1)
	if err != nil {
		t.Fatalf("read the kept event: %v", err)
	}
	block := bus.KeptGap{From: kept.Sequence, Through: kept.Sequence}
	cfg, sweep := l.cfg, newKeptRoleSweep()
	var lost atomic.Bool
	forward := cfg.forwardRole
	cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		wait, err := forward(ctx, subject, item, msgID, timeout, keep)
		if err != nil || lost.Swap(true) {
			return wait, err
		}
		return func() (bus.StoredAck, error) {
			if _, err := wait(); err != nil {
				return bus.StoredAck{}, err
			}
			reads.Block(block)
			return bus.StoredAck{}, errPassAckLost
		}, nil
	}
	claimRoleWith(t, l.harness, holder, role, liveRoleActEntry)
	sweepAgain(t, cfg, sweep)
	sweepAgain(t, cfg, sweep)
	l.harness.client = direct
	if cursor := hours.cursor(role); cursor.Kept <= kept.Sequence || len(cursor.Gaps) != 1 || cursor.Gaps[0].Through != block.Through || cursor.Gaps[0].Unconfirmed != kept.Sequence {
		t.Fatalf("once the block went bad the cursor is %+v, want it past the event behind it, with a gap that ends at %d and names the forward there", cursor, kept.Sequence)
	}
	if _, err := l.harness.registry.Remove(testwait.Context(t), holder, []string{contracts.RoleTopicPrefix + role}, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
		t.Fatalf("release the role: %v", err)
	}

	reads.Heal()
	answer := rig.send(t, passOf(t, passDispatch(), item)).require(t, "the event again", http.StatusServiceUnavailable)
	if answer.refusal.Code != listenerwire.CodeMaybeStored {
		t.Errorf("the event again was answered %s, want the code %s: its holder can have it", answer.body, listenerwire.CodeMaybeStored)
	}
	hours.settle(role)

	hours.moveClock(roleKeepWindow + time.Minute)
	sweepAgain(t, cfg, sweep)
	sweepAgain(t, cfg, sweep)
	notices := hours.expiryNotices(role)
	if len(notices) != 1 || notices[0].notice.Sequence != kept.Sequence || !notices[0].notice.ForwardUnconfirmed {
		t.Errorf("after its hour Dispatch was told of %+v, want the event at %d alone, as one that its holder can have", notices, kept.Sequence)
	}
}

func TestAForwardInAGapWithNoAnswerIsStillNamedOnceItsBlockIsBadAgain(t *testing.T) {
	t.Parallel()
	var b *blockedLanes
	var fails atomic.Bool
	b = newBlockedLanes(t, func(_ int, _ string, item contracts.Envelope) error {
		if fails.Swap(false) {
			b.reads.Block(b.block)
			return errPassAckLost
		}
		return nil
	})
	b.keepAroundABlock(t)
	b.reads.Block(b.block)
	b.hold(t, blockedFirst)
	sweep := newKeptRoleSweep()
	sweepAgain(t, b.cfg, sweep)
	b.requireGaps(t, "past the block", blockedFirst, b.block)

	b.reads.Heal()
	fails.Store(true)
	sweepAgain(t, b.cfg, sweep)
	open := b.block
	open.Unconfirmed = open.From
	b.requireGaps(t, "after a forward in the gap that got no answer", blockedFirst, open)
	late := b.keep(t, blockedFirst, "late")
	sweepAgain(t, b.cfg, sweep)

	b.requireHanded(t, "with the block bad again", blockedFirst, slices.Concat([]string{b.before[blockedFirst]}, b.behind[blockedFirst], []string{late})...)
	b.requireGaps(t, "with the block bad again", blockedFirst, open)
	if !keptCopyClaimOf(b.cursor(t, blockedFirst), open.From).forwardUnconfirmed() {
		t.Errorf("a later hand-over made the cursor %+v, want it to say that the forward at %d got no answer", b.cursor(t, blockedFirst), open.From)
	}
}

func TestAForwardInAGapLeavesNoEarlierMessageInIt(t *testing.T) {
	t.Parallel()
	const role = "blocked-one-forward"
	b := newBlockedLanes(t, func(int, string, contracts.Envelope) error { return errPassAckLost })
	left, next, last := keepUnended(t, b.direct, role), keepUnended(t, b.direct, role), keepUnended(t, b.direct, role)
	writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: last, Gaps: []bus.KeptGap{{From: left, Through: next, Unconfirmed: left}}}, 0)
	b.remove(t, left)
	finishKeptWalk(t, b.cfg)
	b.hold(t, role)
	head, err := readKeptLaneHead(testwait.Context(t), b.cfg.client, keptLane{role: role})
	if err != nil {
		t.Fatal(err)
	}

	walkKeptRole(testwait.Context(t), b.cfg, keptLane{role: role}, keptHolderOf(role), liveRoleActEntry, head, time.Now, func(report func()) { report() })

	b.requireGaps(t, "after the forward of the only message left in the gap got no answer", role, bus.KeptGap{From: next, Through: next, Unconfirmed: next})
}

func TestEveryForwardWithNoAnswerStaysInTheCursor(t *testing.T) {
	t.Parallel()
	gap := func(from, through, unconfirmed uint64) bus.KeptGap {
		return bus.KeptGap{From: from, Through: through, Unconfirmed: unconfirmed}
	}
	for _, row := range []struct {
		name           string
		head, at, want bus.KeptRoleCursor
		within         uint64
	}{
		{name: "its block is noted as a gap", head: bus.KeptRoleCursor{Kept: 4, ForwardUnconfirmed: 5},
			at: bus.KeptRoleCursor{Kept: 8, Gaps: []bus.KeptGap{gap(5, 8, 0)}}, want: bus.KeptRoleCursor{Kept: 8, Gaps: []bus.KeptGap{gap(5, 8, 5)}}},
		{name: "the claim of a drain that died, and its block is noted as a gap", head: bus.KeptRoleCursor{Kept: 4, Claiming: 5},
			at: bus.KeptRoleCursor{Kept: 8, Gaps: []bus.KeptGap{gap(5, 8, 0)}}, want: bus.KeptRoleCursor{Kept: 8, Gaps: []bus.KeptGap{gap(5, 8, 5)}}},
		{name: "one in each of two gaps, and a later message is claimed", head: bus.KeptRoleCursor{Kept: 20, Claiming: 12, Gaps: []bus.KeptGap{gap(5, 8, 5), gap(12, 15, 0)}},
			at: bus.KeptRoleCursor{Kept: 20, Claiming: 21}, want: bus.KeptRoleCursor{Kept: 20, Claiming: 21, Gaps: []bus.KeptGap{gap(5, 8, 5), gap(12, 15, 12)}}},
		{name: "one past the cursor, and a message of a gap is released with no answer", head: bus.KeptRoleCursor{Kept: 20, ForwardUnconfirmed: 21, Gaps: []bus.KeptGap{gap(5, 8, 0)}}, within: 8,
			at: bus.KeptRoleCursor{Kept: 5, ForwardUnconfirmed: 6}, want: bus.KeptRoleCursor{Kept: 20, ForwardUnconfirmed: 21, Gaps: []bus.KeptGap{gap(6, 8, 6)}}},
		{name: "one past the cursor, and a message of a gap is claimed", head: bus.KeptRoleCursor{Kept: 20, ForwardUnconfirmed: 21, Gaps: []bus.KeptGap{gap(5, 8, 0)}}, within: 8,
			at: bus.KeptRoleCursor{Kept: 5, Claiming: 6}, want: bus.KeptRoleCursor{Kept: 20, Claiming: 6, ForwardUnconfirmed: 21, Gaps: []bus.KeptGap{gap(6, 8, 0)}}},
		{name: "it is handed over after all", head: bus.KeptRoleCursor{Kept: 20, Gaps: []bus.KeptGap{gap(5, 8, 5)}}, within: 8,
			at: bus.KeptRoleCursor{Kept: 5}, want: bus.KeptRoleCursor{Kept: 20, Gaps: []bus.KeptGap{gap(6, 8, 0)}}},
	} {
		lane := &roleKeepLaneCursor{cursor: row.head, open: openClaims(row.head), within: row.within}
		if got := lane.record(row.at); !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s: over %+v the write %+v is recorded as %+v, want %+v", row.name, row.head, row.at, got, row.want)
		}
		for _, claim := range openClaims(row.head) {
			if got := lane.record(row.at); claim.forwarded() && got.Standing(claim.sequence) != bus.KeptDone && !keptCopyClaimOf(got, claim.sequence).forwardUnconfirmed() {
				t.Errorf("%s: the record %+v no longer says that the forward at %d got no answer", row.name, got, claim.sequence)
			}
		}
	}
}

func TestAGapEndsWhereNoMessageOfItIsLeft(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		empty  func(t *testing.T, b *blockedLanes, gap bus.KeptGap)
		unread bool
		stays  bool
	}{
		{name: "the stream no longer holds its numbers", empty: func(t *testing.T, b *blockedLanes, gap bus.KeptGap) {
			if err := b.direct.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: gap.Through + 1}); err != nil {
				t.Fatalf("purge the stream up to %d: %v", gap.Through, err)
			}
		}},
		{name: "a walk of all of it finds none", empty: func(t *testing.T, b *blockedLanes, _ bus.KeptGap) { finishKeptWalk(t, b.cfg) }},
		{name: "a walk that began behind its start finds none", stays: true, empty: func(t *testing.T, b *blockedLanes, gap bus.KeptGap) {
			end, leader, err := b.cfg.client.NewestKeptPosition(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			walk := b.cfg.roleKeepDrains.walks.begin(gap.From+1, end, leader)
			if err := walkKeptCopies(testwait.Context(t), b.cfg, walk, gap.From+1); err != nil {
				t.Fatal(err)
			}
			b.cfg.roleKeepDrains.walks.finish(walk)
		}},
		{name: "a walk finds none and cannot read all of it", stays: true, empty: func(t *testing.T, b *blockedLanes, gap bus.KeptGap) {
			b.reads.Block(bus.KeptGap{From: gap.Through, Through: gap.Through})
			finishKeptWalk(t, b.cfg)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role = "blocked-ended"
			b := newBlockedLanes(t, takesAll)
			first := keepUnended(t, b.direct, role)
			from := keepUnended(t, b.direct, role+"-other")
			keepUnended(t, b.direct, role+"-other")
			gap := bus.KeptGap{From: from, Through: keepUnended(t, b.direct, role+"-other")}
			writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: gap.Through, Gaps: []bus.KeptGap{gap}}, 0)
			next := b.keep(t, role, "next")
			row.empty(t, b, gap)
			b.hold(t, role)

			if err := drainKeptRole(testwait.Context(t), b.cfg, role, time.Now); err != nil {
				t.Fatalf("drain the lane behind the ended message at %d: %v", first, err)
			}

			b.requireHanded(t, "past the gap", role, next)
			if row.stays {
				b.requireGaps(t, "past the gap", role, gap)
			} else {
				b.requireGaps(t, "past the gap", role)
			}
		})
	}
}

func TestALaneWhoseNewestMessageLiesInTheBlockGetsItsOlderOnes(t *testing.T) {
	t.Parallel()
	const role, other = "blocked-newest", "blocked-newest-other"
	b := newBlockedLanes(t, takesAll)
	before := b.keep(t, role, "before")
	inside := b.keep(t, role, "inside")
	seq := streamLastSeq(t, b.direct)
	block := bus.KeptGap{From: seq, Through: seq}
	b.keep(t, other, "behind")
	b.reads.Block(block)
	b.hold(t, role)
	sweep := newKeptRoleSweep()
	sweepAgain(t, b.cfg, sweep)

	b.requireHanded(t, "with its newest message in the block", role, before)
	b.requireGaps(t, "with its newest message in the block", role, block)
	b.requireGapLines(t, "with its newest message in the block", role, block)
	if counted := b.counted(t); counted != 1 {
		t.Errorf("a pass over a lane whose newest message lies in the block counted %d unreadable subjects, want one for its gap", counted)
	}
	if err := drainKeptRole(testwait.Context(t), b.cfg, role, time.Now); err != nil {
		t.Errorf("a drain of a lane whose newest message lies in a noted gap ended with %v, want it drained", err)
	}
	counted := b.counted(t)
	sweepAgain(t, b.cfg, sweep)
	if again := b.counted(t); again != counted {
		t.Errorf("a later pass, with nothing listed on the lane, counted %d unreadable subjects more, want none", again-counted)
	}

	b.reads.Heal()
	sweepAgain(t, b.cfg, sweep)
	b.requireHanded(t, "once the block can be read", role, before, inside)
	b.requireGaps(t, "once the block can be read", role)
}

func TestARoleWhoseReadableMessageLiesBehindTheBlockIsWoken(t *testing.T) {
	t.Parallel()
	const role = "blocked-woken"
	for _, row := range []struct {
		name string
		wake func(t *testing.T, b *blockedLanes, inside uint64) bool
	}{
		{name: "by the sweep", wake: func(t *testing.T, b *blockedLanes, _ uint64) bool {
			sweepAgain(t, b.cfg, newKeptRoleSweep())
			return len(sweptRoleWakes(t, b.direct, role)) == 1
		}},
		{name: "before the stream has counted", wake: func(t *testing.T, b *blockedLanes, inside uint64) bool {
			finishKeptWalk(t, b.cfg)
			wakes, err := keptLaneWakesItsRole(testwait.Context(t), b.cfg, keptLaneWait{lane: keptLane{role: role}, from: inside}, time.Now(), roleKeepScanMax)
			if err != nil {
				t.Fatalf("scan the lane for a wake: %v", err)
			}
			return wakes
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b := newBlockedLanes(t, takesAll)
			keepEndedOnOtherRoles(t, b.direct, role+"-other", 1)
			b.keep(t, role, "inside")
			inside := streamLastSeq(t, b.direct)
			b.keep(t, role, "behind")
			b.reads.Block(bus.KeptGap{From: inside, Through: inside})

			if !row.wake(t, b, inside) {
				t.Errorf("role %s, with a message that can be read behind the block, was not woken", role)
			}
		})
	}
}

func TestASendGoesOutPastABlockWithNoWaitForTheCount(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		counts bool
	}{
		{name: "the next message that can be read is its own, and nobody has counted"},
		{name: "an older message that can be read stands before it", counts: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			rig := newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{url: reads.URL()})
			rig.harness.client = setupPublishTestClient(t)
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.goesSilent()
			first, inside, behind := passEvent(passRole), passEvent(passRole), passEvent(passRole)
			for _, item := range []contracts.Envelope{first, inside, behind} {
				rig.send(t, passOf(t, passDispatch(), item)).require(t, "an event for a silent holder", http.StatusAccepted)
			}
			cfg := *rig.deps.delivery
			awaitKeptHandoversIdle(t, &cfg, passRole)
			kept := rig.stored(t, bus.KeptRoleSubject(passRole))
			rig.writeKeptCursor(t, func(copyAt uint64) bus.KeptRoleCursor { return bus.KeptRoleCursor{Kept: copyAt} })
			reads.Block(bus.KeptGap{From: kept[1].Sequence, Through: kept[1].Sequence})
			finishKeptWalk(t, cfg)
			view := cfg.roleKeepDrains.walks.view(keptLane{role: passRole}, kept[0].Sequence)
			if view.unread.counted || len(view.unread.stretches) != 1 {
				t.Fatalf("the walk noted %+v, want one stretch that is not counted yet", view.unread)
			}
			sent, want := behind, []contracts.Envelope{behind}
			if row.counts {
				startWalksThatOnlyClaimsWake(t, cfg)
				cfg.roleKeepDrains.walks.wake()
				sent = passPost(passRole)
				want = append(want, sent)
			}
			rig.isLiveAgain()
			rig.holdSendClock()

			rig.send(t, passOf(t, passDispatch(), sent)).require(t, "a send to a role whose lane meets the block", http.StatusOK)

			requireInOrder(t, "the holder", rig.forwards(t, passHolder), want...)
			awaitKeptHandoversIdle(t, &cfg, passRole)
		})
	}
}

func TestALaneStopsAtABlockOnceItsCursorNamesFourGaps(t *testing.T) {
	t.Parallel()
	const role, other = "blocked-many", "blocked-many-other"
	b := newBlockedLanes(t, takesAll)
	b.hold(t, role)
	var want []string
	var fifth string
	var gaps []bus.KeptGap
	for i := range keptGapsMax + 1 {
		fifth = b.keep(t, role, fmt.Sprintf("inside-%d", i))
		seq := streamLastSeq(t, b.direct)
		gaps = append(gaps, bus.KeptGap{From: seq, Through: seq})
		want = append(want, b.keep(t, role, fmt.Sprintf("behind-%d", i)))
		b.reads.Block(gaps[i])
	}
	b.keep(t, other, "end")

	sweepKeptRoleLanes(testwait.Context(t), b.cfg, newKeptRoleSweep())
	b.lane.await(t, keptGapsMax)
	testwait.Eventually(t, "the drain to come to the fifth block", func() bool { return b.counted(t) > keptGapsMax })

	b.requireHanded(t, "past four blocks", role, want[:keptGapsMax]...)
	b.requireGaps(t, "past four blocks", role, gaps[:keptGapsMax]...)
	b.requireGapLines(t, "past four blocks", role, gaps[:keptGapsMax]...)
	b.reads.Heal()
	b.lane.await(t, 2)
	awaitKeptHandoversIdle(t, &b.cfg, role)
	b.requireHanded(t, "once the fifth block can be read", role, slices.Concat(want[:keptGapsMax], []string{fifth, want[keptGapsMax]})...)
}

func requireNoGapLineNames(t *testing.T, logs string, words ...string) {
	t.Helper()
	for line := range strings.Lines(logs) {
		if !strings.Contains(line, keptGapLine) {
			continue
		}
		for _, word := range words {
			if strings.Contains(line, word) {
				t.Errorf("the line of a gap names %q, want no word, key or sender of a message: %s", word, line)
			}
		}
	}
}

type servedInTheBlock struct {
	*blockedLanes
	role, other  string
	done, owed   string
	behindKeys   []string
	cursorAt     uint64
	doneAt       uint64
	insideKey    string
	doneEnvelope contracts.Envelope
}

func serveInsideABlock(t *testing.T, claiming bool) servedInTheBlock {
	t.Helper()
	s := servedInTheBlock{blockedLanes: newBlockedLanes(t, takesAll), role: blockedServed, other: blockedServed + "-other"}
	s.doneEnvelope = listenerTestEnvelope(contracts.RoleTopicPrefix+s.role, s.role+"-done")
	kept, err := keepRoleMessage(s.lane.harness.config, s.role, s.doneEnvelope, bus.Keep{})
	if err != nil {
		t.Fatalf("keep the message that is handed over: %v", err)
	}
	s.done, s.doneAt = roleForwardDedupePrefix+s.doneEnvelope.DedupeKey, kept.sequence
	s.owed = s.keep(t, s.role, "owed")
	cursor := bus.KeptRoleCursor{Kept: s.doneAt}
	if claiming {
		cursor.Claiming = streamLastSeq(t, s.direct)
	}
	s.cursorAt = writeCursor(t, s.direct, s.role, cursor, 0)
	s.insideKey = s.keep(t, s.role, "inside")
	s.block = bus.KeptGap{From: s.cursorAt, Through: streamLastSeq(t, s.direct)}
	for i := range behindEach {
		s.behindKeys = append(s.behindKeys, s.keep(t, s.role, fmt.Sprintf("behind-%d", i)))
	}
	keepUnended(t, s.direct, s.other)
	s.reads.Block(s.block)
	return s
}

func (s servedInTheBlock) unknownGap() bus.KeptGap {
	return bus.KeptGap{Through: s.block.Through, Cursor: s.cursorAt}
}

func (s servedInTheBlock) requireLines(t *testing.T, when, line string, want int) {
	t.Helper()
	if lines := linesIn(s.lane.harness.logs.String(), line, map[string]any{"role": s.role, "level": "ERROR"}); len(lines) != want {
		t.Errorf("%s the listener wrote %d lines %q, want %d", when, len(lines), line, want)
	}
}

func TestARoleWhoseCursorLiesInTheBlockGetsWhatLiesBehindIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		restart, leader bool
		claims          bool
	}{
		{name: "the only server reads the block again"},
		{name: "another server leads", leader: true},
		{name: "the listener restarts and then another server leads", restart: true, leader: true},
		{name: "claims hand over, and the record in the block names a claim", claims: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := serveInsideABlock(t, row.claims)
			cfg, sweep := s.cfg, newKeptRoleSweep()
			if row.claims {
				startWalksThatOnlyClaimsWake(t, cfg)
				s.lane.register(t, keptHolderOf(s.role))
				s.lane.claim(t, keptHolderOf(s.role), s.role)
				s.lane.await(t, behindEach)
				awaitKeptHandoversIdle(t, &cfg, s.role)
			} else {
				s.hold(t, s.role)
				sweepAgain(t, cfg, sweep)
			}
			s.requireHanded(t, "with the lane's cursor in the block", s.role, s.behindKeys...)
			s.requireGaps(t, "with the lane's cursor in the block", s.role, s.unknownGap())
			s.requireLines(t, "with the lane's cursor in the block", keptCursorGapLine, 1)
			if row.restart {
				cfg.roleKeepDrains, sweep = newRoleKeepGuards(), newKeptRoleSweep()
				sweepAgain(t, cfg, sweep)
			}
			if _, err := keepRoleMessage(cfg, s.role, s.doneEnvelope, bus.Keep{}); !errors.Is(err, bus.ErrUnreadableSubject) {
				t.Errorf("a repeat of a message that the unread cursor can have passed was answered %v, want bus.ErrUnreadableSubject", err)
			}
			late := s.keep(t, s.role, "late")
			if row.claims {
				if err := drainKeptRole(testwait.Context(t), cfg, s.role, time.Now); err != nil {
					t.Fatalf("drain the lane for its late message: %v", err)
				}
			} else {
				sweepAgain(t, cfg, sweep)
			}
			s.requireGaps(t, "after a later message", s.role, s.unknownGap())

			s.reads.Heal()
			if row.leader {
				leadAnew(cfg, sweep)
			}
			sweepAgain(t, cfg, sweep)
			sweepAgain(t, cfg, sweep)

			s.requireHanded(t, "once the cursor can be read", s.role, slices.Concat(s.behindKeys, []string{late, s.owed, s.insideKey})...)
			s.requireGaps(t, "once the cursor can be read", s.role)
			s.requireLines(t, "through all of it", keptCursorGapLine, 1)
			s.requireLines(t, "through all of it", keptCursorGoneLine, 0)
			if repeat, err := keepRoleMessage(cfg, s.role, s.doneEnvelope, bus.Keep{}); err != nil || repeat.sequence == s.doneAt {
				t.Errorf("a repeat of the message handed over before the block was answered with the copy at %d (%v), want a new one", repeat.sequence, err)
			}
		})
	}
}

func TestAnUnreadCursorThatLeavesTheStreamGivesNothingOutOnAGuess(t *testing.T) {
	t.Parallel()
	s := serveInsideABlock(t, false)
	s.hold(t, s.role)
	sweep := newKeptRoleSweep()
	sweepAgain(t, s.cfg, sweep)
	if err := s.direct.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: s.cursorAt + 1}); err != nil {
		t.Fatalf("purge the stream up to the cursor at %d: %v", s.cursorAt, err)
	}
	s.keep(t, s.role, "late")
	sweepAgain(t, s.cfg, sweep)
	s.requireGaps(t, "once the cursor has left", s.role, bus.KeptGap{From: s.cursorAt + 1, Through: s.block.Through})
	s.requireLines(t, "once the cursor has left", keptCursorGoneLine, 1)

	s.reads.Heal()
	sweepAgain(t, s.cfg, sweep)

	handed := s.handed(s.role)
	if len(handed) != behindEach+2 || handed[behindEach+1] != s.insideKey || slices.Contains(handed, s.done) || slices.Contains(handed, s.owed) {
		t.Errorf("once the block can be read the holder has %v, want what lay behind it and then %s, and neither of the two from before the cursor", handed, s.insideKey)
	}
	s.requireGaps(t, "once the block can be read", s.role)
	s.requireLines(t, "through all of it", keptCursorGoneLine, 1)
}

func TestAServerThatNamesNoCursorLeavesItsLaneAsItIs(t *testing.T) {
	t.Parallel()
	s := serveInsideABlock(t, false)
	answers := natsgo.NewInbox()
	answerer := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(answerer.Close)
	testnats.RespondOn(t, answerer, answers, `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 0"}}`)
	relay := testnats.StartUnansweredRelayOn(t, s.reads.URL(), bus.KeptRoleCursorSubject(s.role))
	relay.Misdirect(0, 1<<10, answers)
	cfg := s.cfg
	cfg.client = setupPublishTestClientOn(t, relay.URL())
	finishKeptWalk(t, cfg)
	s.hold(t, s.role)

	err := drainKeptRole(testwait.Context(t), cfg, s.role, time.Now)

	if !errors.Is(err, bus.ErrUnreadableSubject) || relay.Sent() == 0 {
		t.Errorf("a drain of the lane ended with %v after %d writes, want bus.ErrUnreadableSubject and a write that was refused", err, relay.Sent())
	}
	s.requireHanded(t, "with a server that names no cursor", s.role)
	s.requireLines(t, "with a server that names no cursor", keptCursorGapLine, 0)
	walked := cfg.roleKeepDrains.walks.view(keptLane{role: s.role}, 0).parts[0].copies
	var hold keptSweepHold
	if laneHasCopiesLeft(testwait.Context(t), cfg, keptLane{role: s.role}, walked, &hold) {
		t.Error("the sweep starts a drain for the lane again, want it left until another server leads: this one names no cursor")
	}
	if hold.kept.Sequence != s.doneAt || hold.reason != keptSweepHoldUnread {
		t.Errorf("the sweep holds its walk at %d for %q, want it at the lane's first copy, %d, for %q", hold.kept.Sequence, hold.reason, s.doneAt, keptSweepHoldUnread)
	}
}

func TestAMessageThatAnUnreadCursorCanHavePassedDoesNotEndByItsAge(t *testing.T) {
	t.Parallel()
	const role, sender = "blocked-aged", "ses_blocked_aged_sender"
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	rig := newHourRigOn(t, reads.URL())
	cfg, sweep := rig.listeners[0].cfg, newKeptRoleSweep()
	rig.listeners[0].harness.client = setupPublishTestClient(t)
	event := rig.keep(role, outboxCopy(role, sender, "an event that was handed over"))
	message := rig.keep(role, listenerCopy(role, sender, "a message that was handed over"))
	owed := rig.keep(role, outboxCopy(role, sender, "an event whose forward got no answer"))
	at := writeCursor(t, rig.client(), role, bus.KeptRoleCursor{Kept: message.sequence, Claiming: owed.sequence}, 0)
	behind := rig.keep(role, outboxCopy(role, sender, "an event behind the block"))
	reads.Block(bus.KeptGap{From: at, Through: at})
	rig.moveClock(roleKeepWindow + time.Minute)
	sweepAgain(t, cfg, sweep)
	sweepAgain(t, cfg, sweep)
	rig.waitPassed(role, behind.sequence)
	if notices := rig.expiryNotices(role); len(notices) != 1 || notices[0].notice.Sequence != behind.sequence {
		t.Fatalf("while the lane's cursor cannot be read Dispatch was told of %+v, want the event behind the block alone", notices)
	}

	reads.Heal()
	sweepAgain(t, cfg, sweep)
	sweepAgain(t, cfg, sweep)

	notices := rig.expiryNotices(role)
	if len(notices) != 2 || notices[1].notice.Sequence != owed.sequence || !notices[1].notice.ForwardUnconfirmed {
		t.Errorf("once the cursor can be read Dispatch was told of %+v, want the event at %d, as one whose forward can have arrived, and never the one at %d", notices, owed.sequence, event.sequence)
	}
	if letters := rig.deadLetters(sender, message.item.EventID); len(letters) != 0 {
		t.Errorf("the sender of a message that was handed over before the block has %d dead letters, want none", len(letters))
	}
	if cursor := rig.cursor(role); len(cursor.Gaps) != 0 || cursor.Kept != behind.sequence {
		t.Errorf("after it all the cursor is %+v, want it kept at %d with no gap", cursor, behind.sequence)
	}
}

func TestMessagesBehindABlockFileThatARealServerCannotOpenGoOut(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	client := setupPublishTestClientOn(t, url)
	harness, _ := heldSessionHarness(t, client)
	lane := newKeptLaneUnderClaim(t, harness, takesAll)
	cfg, sweep := *lane.deps.delivery, newKeptRoleSweep()
	blocks := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", bus.Stream, "msgs")
	rollTo := func(block string) {
		t.Helper()
		for range 40 {
			if _, err := os.Stat(filepath.Join(blocks, block)); err == nil {
				return
			}
			if _, err := client.JS().Publish("notifications.team.filler", make([]byte, 900_000)); err != nil {
				t.Fatalf("store a filler: %v", err)
			}
		}
		t.Fatalf("the stream has not rolled to %s", block)
	}
	restart := func(change func()) {
		t.Helper()
		server.Stop(t)
		change()
		server.Start(t)
		testwait.Until(t, "the listener to connect again", func() (bool, bool) {
			conn := client.ConnectedConn()
			return conn != nil, conn != nil && conn.IsConnected()
		})
	}
	roles := []string{blockedFirst, blockedSecond}
	want, inside := map[string][]string{}, map[string]string{}
	for _, role := range roles {
		claimRoleWith(t, harness, keptHolderOf(role), role, liveRoleActEntry)
		want[role] = lane.keep(t, role, role+"-before", 1)
	}
	rollTo("2.blk")
	inside[blockedFirst] = lane.keep(t, blockedFirst, blockedFirst+"-inside", 1)[0]
	done := keepUnended(t, client, blockedServed)
	claimRoleWith(t, harness, keptHolderOf(blockedServed), blockedServed, liveRoleActEntry)
	inside[blockedServed] = lane.keep(t, blockedServed, blockedServed+"-owed", 1)[0]
	writeCursor(t, client, blockedServed, bus.KeptRoleCursor{Kept: done}, 0)
	rollTo("3.blk")
	roles = append(roles, blockedServed)
	for _, role := range roles {
		want[role] = append(want[role], lane.keep(t, role, role+"-behind", behindEach)...)
	}
	keepUnended(t, client, "blocked-real-end")
	path := filepath.Join(blocks, "2.blk")
	restart(func() {
		if err := os.Rename(path, path+".away"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o750); err != nil {
			t.Fatal(err)
		}
	})
	b := &blockedLanes{lane: lane, direct: client}

	sweepAgain(t, cfg, sweep)

	for _, role := range roles {
		b.requireHanded(t, "behind a block file that is gone", role, want[role]...)
	}
	b.requireGaps(t, "behind a block file that is gone", blockedSecond)
	if gaps := b.cursor(t, blockedFirst).Gaps; len(gaps) != 1 || gaps[0].Cursor != 0 {
		t.Fatalf("role %s's cursor names the gaps %+v, want one", blockedFirst, gaps)
	}
	if gaps := b.cursor(t, blockedServed).Gaps; len(gaps) != 1 || gaps[0].Cursor == 0 {
		t.Fatalf("the cursor of role %s, whose former one lies in the block, names the gaps %+v, want one that names where that one lies", blockedServed, gaps)
	}

	restart(func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".away", path); err != nil {
			t.Fatal(err)
		}
	})
	sweepAgain(t, cfg, sweep)

	for _, role := range []string{blockedFirst, blockedServed} {
		b.requireHanded(t, "once the block file is back", role, append(want[role], inside[role])...)
		b.requireGaps(t, "once the block file is back", role)
	}
	b.requireHanded(t, "once the block file is back", blockedSecond, want[blockedSecond]...)
}

func (b *blockedLanes) requireMissing(t *testing.T, when, role string, want ...int) {
	t.Helper()
	var got []int
	for _, line := range linesIn(b.lane.harness.logs.String(), keptMissingLine, map[string]any{"role": role, "level": "ERROR"}) {
		missing, _ := line["missing"].(float64)
		got = append(got, int(missing))
	}
	if !slices.Equal(got, want) {
		walks := &b.lane.deps.delivery.roleKeepDrains.walks
		t.Errorf("%s the sweep told of the missing messages %v of role %s, want %v: it remembers %+v and the lacks %+v", when, got, role, want, walks.reads, walks.missing)
	}
}

func (b *blockedLanes) remove(t *testing.T, seq uint64) {
	t.Helper()
	if err := b.direct.JS().DeleteMsg(bus.Stream, seq); err != nil {
		t.Fatalf("remove the message at %d: %v", seq, err)
	}
}

func TestADamagedKeptMessageIsToldOnceTheSecondPassMissesItToo(t *testing.T) {
	t.Parallel()
	const role, other = "missing-one", "missing-none"
	b := newBlockedLanes(t, takesAll)
	first := b.keep(t, role, "first")
	b.keep(t, role, "damaged")
	damaged := streamLastSeq(t, b.direct)
	last := b.keep(t, role, "last")
	keepEnded(t, b.direct, other, 0)
	b.reads.Damage(bus.KeptRoleSubject(role), damaged)
	b.hold(t, role)
	sweep := newKeptRoleSweep()

	sweepAgain(t, b.cfg, sweep)
	b.requireHanded(t, "past a damaged message", role, first, last)
	b.requireMissing(t, "after one pass", role)
	if counted := b.counted(t); counted != 0 {
		t.Errorf("one pass counted %d unreadable subjects, want none", counted)
	}
	for range 3 {
		sweepAgain(t, b.cfg, sweep)
	}

	b.requireMissing(t, "after four passes", role, 1)
	b.requireMissing(t, "after four passes", other)
	if counted := b.counted(t); counted != 1 {
		t.Errorf("four passes counted %d unreadable subjects, want the one missing message", counted)
	}
	b.requireGaps(t, "past a damaged message", role)
}

func TestAMessageThatLeavesBetweenTheCountAndItsReadIsNotToldAsMissing(t *testing.T) {
	t.Parallel()
	const role = "missing-expired"
	b := newBlockedLanes(t, takesAll)
	keepUnended(t, b.direct, role)
	leaves := keepUnended(t, b.direct, role)
	keepUnended(t, b.direct, role)
	var once sync.Once
	b.reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.LastRead && read.Subject == bus.KeptFilter() {
			once.Do(func() { b.remove(t, leaves) })
		}
	})
	sweep := newKeptRoleSweep()
	for range 3 {
		sweepAgain(t, b.cfg, sweep)
	}

	b.requireMissing(t, "after a message that left between the count and its read", role)
}

func TestADamagedMessageIsToldThoughAnotherLeavesInTheSameMinutes(t *testing.T) {
	t.Parallel()
	const role, other = "missing-hidden", "missing-around"
	b := newBlockedLanes(t, takesAll)
	keepUnended(t, b.direct, other)
	leaves := keepUnended(t, b.direct, role)
	keepUnended(t, b.direct, other)
	damaged := keepUnended(t, b.direct, role)
	keepUnended(t, b.direct, role)
	b.reads.Damage(bus.KeptRoleSubject(role), damaged)
	sweep := newKeptRoleSweep()
	sweepAgain(t, b.cfg, sweep)
	b.remove(t, leaves)
	for range 2 {
		sweepAgain(t, b.cfg, sweep)
	}
	b.requireMissing(t, "two passes after one message left and one was damaged", role, 1)

	next := keepUnended(t, b.direct, role)
	b.reads.Damage(bus.KeptRoleSubject(role), damaged, next)
	keepUnended(t, b.direct, role)
	sweepAgain(t, b.cfg, sweep)
	b.requireMissing(t, "one pass after a second one was damaged", role, 1)
	sweepAgain(t, b.cfg, sweep)
	b.requireMissing(t, "two passes after a second one was damaged", role, 1, 1)
}

func TestAMessageDamagedAfterItWasReadIsToldUnlessItWasHandedOver(t *testing.T) {
	t.Parallel()
	const waiting, served = "missing-waiting", "missing-served"
	nothing := func(*testing.T, *blockedLanes, *keptRoleSweep, uint64) {}
	anotherLeads := func(_ *testing.T, b *blockedLanes, sweep *keptRoleSweep, _ uint64) { leadAnew(b.cfg, sweep) }
	countFirst := func(t *testing.T, b *blockedLanes, sweep *keptRoleSweep, damaged uint64) {
		b.reads.Block(bus.KeptGap{From: damaged, Through: damaged})
		finishKeptWalk(t, b.cfg)
		leadAnew(b.cfg, sweep)
		if !countUnreadKept(testwait.Context(t), b.cfg) {
			t.Fatal("the count did not see that another server leads")
		}
		b.reads.Heal()
	}
	for _, row := range []struct {
		name      string
		role      string
		meanwhile func(t *testing.T, b *blockedLanes, sweep *keptRoleSweep, damaged uint64)
		leaves    bool
		want      []int
	}{
		{name: "nobody has it yet", role: waiting, meanwhile: nothing, want: []int{1}},
		{name: "a holder has it", role: served, meanwhile: nothing},
		{name: "nobody has it yet, and another server leads", role: waiting, meanwhile: anotherLeads, want: []int{1}},
		{name: "a holder has it, and another server leads", role: served, meanwhile: anotherLeads},
		{name: "a holder has it, and two servers lead one after the other", role: served, meanwhile: func(t *testing.T, b *blockedLanes, sweep *keptRoleSweep, damaged uint64) {
			anotherLeads(t, b, sweep, damaged)
			sweepAgain(t, b.cfg, sweep)
			anotherLeads(t, b, sweep, damaged)
		}},
		{name: "a holder has it, and the server could not read its block for a while", role: served, meanwhile: func(t *testing.T, b *blockedLanes, sweep *keptRoleSweep, damaged uint64) {
			b.reads.Block(bus.KeptGap{From: damaged, Through: damaged})
			leadAnew(b.cfg, sweep)
			sweepAgain(t, b.cfg, sweep)
			b.reads.Heal()
		}},
		{name: "nobody has it yet, and a count is the first to see that another server leads", role: waiting, meanwhile: countFirst, want: []int{1}},
		{name: "a holder has it, and a count is the first to see that another server leads", role: served, meanwhile: countFirst},
		{name: "a holder has one of this number, and the stream is another one since", role: served, meanwhile: func(_ *testing.T, b *blockedLanes, sweep *keptRoleSweep, _ uint64) {
			leadAnew(b.cfg, sweep)
			walks := &b.cfg.roleKeepDrains.walks
			walks.mu.Lock()
			defer walks.mu.Unlock()
			walks.reads.stream = "former"
		}, want: []int{1}},
		{name: "it left the stream when another server took the lead", role: waiting, meanwhile: anotherLeads, leaves: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b := newBlockedLanes(t, takesAll)
			keepUnended(t, b.direct, waiting)
			damaged := map[string]uint64{waiting: keepUnended(t, b.direct, waiting), served: keepUnended(t, b.direct, served)}
			writeCursor(t, b.direct, served, bus.KeptRoleCursor{Kept: damaged[served]}, 0)
			keepUnended(t, b.direct, waiting)
			sweep := newKeptRoleSweep()
			sweepAgain(t, b.cfg, sweep)

			row.meanwhile(t, b, sweep, damaged[row.role])
			if row.leaves {
				if err := b.direct.JS().DeleteMsg(bus.Stream, damaged[row.role]); err != nil {
					t.Fatalf("let the message leave the stream: %v", err)
				}
			} else {
				b.reads.Damage(bus.KeptRoleSubject(row.role), damaged[row.role])
			}
			sweepAgain(t, b.cfg, sweep)
			b.requireMissing(t, "one pass after the damage", row.role)
			for range 2 {
				sweepAgain(t, b.cfg, sweep)
			}

			b.requireMissing(t, "three passes after the damage", row.role, row.want...)
			if counted := b.counted(t); counted != len(row.want) {
				t.Errorf("three passes after the damage the count of unreadable subjects is %d, want %d", counted, len(row.want))
			}
		})
	}
}

func TestADamagedMessageAtTheStreamsStartHidesNoLaterOne(t *testing.T) {
	t.Parallel()
	const first, role = "missing-start", "missing-later"
	b := newBlockedLanes(t, takesAll)
	keepUnended(t, b.direct, first)
	started := streamLastSeq(t, b.direct)
	if err := b.direct.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: started}); err != nil {
		t.Fatalf("let the stream begin at %d: %v", started, err)
	}
	b.reads.Damage(bus.KeptFilter(), started)
	leaves := keepUnended(t, b.direct, role)
	cursorAt := writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: leaves}, 0)
	keepEnded(t, b.direct, "missing-settled", 0)
	keepUnended(t, b.direct, first)
	sweep := newKeptRoleSweep()
	sweepAgain(t, b.cfg, sweep)
	if sweep.mark.Sequence <= cursorAt {
		t.Fatalf("the sweep's start rests on the message at %d, want one behind those that leave, at %d and before", sweep.mark.Sequence, cursorAt)
	}

	b.remove(t, leaves)
	b.remove(t, cursorAt)
	later := keepUnended(t, b.direct, role)
	b.reads.Damage(bus.KeptFilter(), started, later)
	keepUnended(t, b.direct, first)
	for range 3 {
		sweepAgain(t, b.cfg, sweep)
	}

	b.requireMissing(t, "with a damaged message at the stream's start", role, 1)
}

func TestMessagesHandedOverBeforeTheListenerStartedAreNotToldAsMissing(t *testing.T) {
	t.Parallel()
	const role = "missing-handed-over"
	b := newBlockedLanes(t, takesAll)
	keepUnended(t, b.direct, role)
	ended := keepEnded(t, b.direct, role, 0)
	keepUnended(t, b.direct, role)
	sweep := newKeptRoleSweep()
	for range 3 {
		sweepAgain(t, b.cfg, sweep)
	}
	if sweep.from <= ended-1 {
		t.Fatalf("the third pass left the sweep's start at %d, want it past the message at %d that was handed over", sweep.from, ended-1)
	}

	b.requireMissing(t, "with two messages handed over before the start", role)
}

func TestALaneWithMessagesInANotedBlockIsToldOfTheGapAlone(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	b.reads.Block(b.block)
	b.hold(t, blockedFirst, blockedSecond, blockedNone)
	sweep := newKeptRoleSweep()
	for range 3 {
		sweepAgain(t, b.cfg, sweep)
	}
	for _, role := range []string{blockedFirst, blockedSecond, blockedNone} {
		b.requireMissing(t, "with a noted block", role)
	}

	damaged := keepUnended(t, b.direct, blockedFirst)
	b.reads.Damage(bus.KeptRoleSubject(blockedFirst), damaged)
	keepUnended(t, b.direct, blockedFirst)
	for range 2 {
		sweepAgain(t, b.cfg, sweep)
	}
	b.requireMissing(t, "with a damaged message behind the noted block", blockedFirst, 1)
	b.requireGapLines(t, "with a damaged message behind the noted block", blockedFirst, b.block)
}

func TestAKeptMessageWithAChangedByteOnARealServerIsToldAsMissing(t *testing.T) {
	t.Parallel()
	const role, words = "missing-real", "the damaged one 7f3a91"
	server, url := testnats.Start(t)
	client := setupPublishTestClientOn(t, url)
	harness, _ := heldSessionHarness(t, client)
	lane := newKeptLaneUnderClaim(t, harness, takesAll)
	b := &blockedLanes{lane: lane, direct: client}
	before := lane.keep(t, role, role+"-before", 1)[0]
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-damaged")
	item.PayloadSummary = words
	if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
		t.Fatalf("keep the message to damage: %v", err)
	}
	behind := lane.keep(t, role, role+"-behind", 1)[0]
	claimRoleWith(t, harness, keptHolderOf(role), role, liveRoleActEntry)
	server.FlipStored(t, bus.Stream, []byte(words))
	testwait.Until(t, "the listener to connect again", func() (bool, bool) {
		conn := client.ConnectedConn()
		return conn != nil, conn != nil && conn.IsConnected()
	})
	sweep := newKeptRoleSweep()

	for range 2 {
		sweepAgain(t, *lane.deps.delivery, sweep)
	}

	b.requireHanded(t, "past a message with a changed byte", role, before, behind)
	b.requireMissing(t, "past a message with a changed byte", role, 1)
}

func TestTwoListenersNoteAGapWithOneLineAndOneCount(t *testing.T) {
	t.Parallel()
	b := newBlockedLanes(t, takesAll)
	b.keepAroundABlock(t)
	b.reads.Block(b.block)
	b.hold(t, blockedFirst, blockedSecond, blockedNone)
	other := b.cfg
	other.roleKeepDrains = newRoleKeepGuards()
	sweeps := []*keptRoleSweep{newKeptRoleSweep(), newKeptRoleSweep()}
	for range 2 {
		for i, cfg := range []listenerDeliveryHandlerConfig{b.cfg, other} {
			sweepAgain(t, cfg, sweeps[i])
		}
	}

	for _, role := range []string{blockedFirst, blockedSecond} {
		b.requireHanded(t, "with two listeners", role, append([]string{b.before[role]}, b.behind[role]...)...)
		b.requireGapLines(t, "with two listeners", role, b.block)
	}
	b.requireOneCountForEachGap(t, "after two passes of each of two listeners")
}
