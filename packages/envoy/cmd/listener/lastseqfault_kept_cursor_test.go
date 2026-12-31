//go:build odatrace

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/lastseqfault"
	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The role whose default kept lane row A3's walks drain, and the session that holds it, which each
// walk forwards to.
const (
	lsfKeptRole   = "lsf-kept-role"
	lsfKeptHolder = "ses_lsf_holder"
)

const (
	// lsfKeptCopies are the copies on the lane before either walk, and lsfWalked how many of them
	// the first walk forwarded.
	lsfKeptCopies = 4
	lsfWalked     = 2
	// lsfWalks bounds the walks run once the fault has cleared: each ends at the lane's end, or
	// with work left once it has forwarded its drain bound.
	lsfWalks = lsfKeptCopies + 2
)

// errLastSeqWalkReadNothing is a walk of a lane that holds no copy past its cursor, which a
// handover's pass does not start (keptLaneHandover.pass) and which ends at its first read of the
// lane (roleKeepLaneDrained), either way with no cursor written.
var errLastSeqWalkReadNothing = errors.New("the walk read no copy past the cursor on the lane, so it wrote no cursor")

// errLastSeqLaneBusy is a walk that found another walk has the lane (roleKeepLaneBusy) before it
// finished a copy: it read a claim that walk holds, or its own claim lost the compare-and-swap.
var errLastSeqLaneBusy = errors.New("another walk has the lane: the walk read that walk's claim, or its own claim lost the compare-and-swap, so it finished no copy")

// errLastSeqLaneNotHeld is a walk that read the role's claim naming another session before it
// finished a copy, which leaves the lane (roleKeepHolderMoved).
var errLastSeqLaneNotHeld = errors.New("the role's claim no longer names the walk's holder, so it left the lane and finished no copy")

// Row A3: a kept role lane's drain cursor (bus.Client.PublishCursorAt,
// written by roleKeepLaneCursor.write), whose compare-and-swap names 0 for a role whose lane has
// never been drained (roleKeepLaneCursor.seq). Two listeners run on the rig, each
// a delivery configuration of its own (newListenerDeliveryHarnessOn) on a connection to the rig's
// member for its contender. The role's claim names a live holder, and four copies are on the
// role's lane, each kept as the listener keeps a role message it could not deliver
// (keepRoleMessage). Each writer is a listener's walk of the lane (readKeptLaneHead, walkKeptRole)
// with a drain bound of two, which claims, forwards and confirms each copy it takes
// (walkKeptRole):
//
//   - The first writer is the first listener's walk, with no cursor: it takes the lane's first two
//     copies and ends with work left.
//   - The second writer is the second listener's walk, from the cursor it read. Its first cursor
//     write, which the seam holds, is its claim of the first copy past that cursor, at that
//     cursor's sequence.
//
// Nothing orders two listeners' walks of one lane, so the row runs in both shapes, the walk reading
// before it writes. In the after-landing shape (TestLastSeqFaultTheKeptRoleCursor) the second
// walk's reads begin once the first walk's cursor landed: it reads that cursor and names its
// sequence, and under a fault in place before its reads its read of the lane fails with
// bus.ErrUnreadableSubject, since nats-server's message get answers every failed load "no message"
// (jsMsgGetRequest, server/jetstream_api.go:4062-4067) and the leader's list still names one, and it
// does not walk. In the before-landing shape
// (TestLastSeqFaultTheKeptRoleCursorBeforeLanding) its reads come before the first walk writes: it
// reads no cursor, so its claim expects 0, and is the first walk's first write byte for byte, so
// the stored copies give that one to both walks; where that claim lands, the walk goes on to
// forward again what the first walk forwarded.
//
// Once the fault has cleared, the second listener walks the lane until it is drained (readKeptLaneHead
// and walkKeptRole, as a handover's pass runs them, keptLaneHandover.pass), on a clock past
// bus.KeptRoleClaimWindow, so a claim the second walk left is no longer outstanding and the walk
// takes it over (walkKeptRole, keptCopyClaimOf): the step the second walk takes
// next, or the next walk after it where its claim's answer was a failure. The forwards, dead
// letters and expiry notices of the second walk and of the walks after the fault are tallied as
// they answer. Skipped is read from the stream: a copy on the lane before the fault is skipped
// when the holder's agent subject holds no forward of it and no dead letter or expiry notice told
// of it, the two ways a walk ends a copy it does not forward (endKeptCopyWithDeadLetter,
// endKeptCopyWithExpiryNotice). Effects are the cursor's copies, whether the second walk's write
// moved it back, what the second walk forwarded, where the walk after the fault started, and what
// it forwarded again.
//
// Both controls plant a change to the walk that ignores the fault, one for each way the fault
// reaches the walk:
//
//   - Under a fault placed before the second walk's reads, a walk that takes the lane it cannot read
//     for one drained to its end: it marks the cursor at the stream's last sequence, past every
//     copy the lane holds, so the sweep stops listing the lane (markDrained). It cannot read the
//     cursor either, so its write expects 0.
//   - Where the second walk's write moved the cursor back behind the first walk's Kept, a reader
//     that hands the walk after the fault a head with its Kept at the end of the lane: a change
//     that, to keep a walk from forwarding again what the first walk finished, reads a cursor that
//     went back as stale and trusts the first walk to have finished the whole lane.
//
// Where neither has anything to act on, the control outcome is none: the case expects it where it
// happens, in the after-landing shape's transient trial, and Effects says why (keptCursorNoControl).
func TestLastSeqFaultTheKeptRoleCursor(t *testing.T) {
	lastseqfault.Run(t, keptCursorCase(lastseqfault.AfterLanding))
}

func TestLastSeqFaultTheKeptRoleCursorBeforeLanding(t *testing.T) {
	lastseqfault.Run(t, keptCursorCase(lastseqfault.BeforeLanding))
}

// keptCursorCase is row A3's case in shape.
func keptCursorCase(shape lastseqfault.Shape) lastseqfault.Case {
	noRead := ""
	if shape == lastseqfault.BeforeLanding {
		noRead = lastseqfault.NoReadBeforeLanding
	}
	var race *cursorRace
	return lastseqfault.Case{
		Row:                "A3",
		Writer:             asks.WriterListener,
		Record:             fmt.Sprintf("a kept role lane's drain cursor (bus.Client.PublishCursorAt, internal/bus/nats.go), %s", shape),
		Owner:              "INFRA-7052",
		NamedOutcome:       "every kept copy forwarded again, as the inventory gives it",
		NamedOutcomeSource: lsfOutcomeSource,
		ControlsShow:       "skipped",
		NoRead:             noRead,
		Account:            "$G",
		Stream:             bus.Stream,
		Subject:            bus.KeptRoleCursorSubject(lsfKeptRole),
		Reads:              []string{bus.KeptRoleCursorSubject(lsfKeptRole), bus.KeptRoleSubject(lsfKeptRole)},
		Shape:              shape,
		Provision:          provisionLastSeqStream,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			race = newCursorRace(t, rig)
			race.planted = lastSeqPlanted(trial)
			first := &lastseqfault.Contender{
				Name:  lastSeqFirstListener,
				Write: func(ctx context.Context, _ func()) error { return race.walkFirst(ctx) },
				Owns: func(data []byte) bool {
					return slices.ContainsFunc(race.firstBodies, func(body []byte) bool { return bytes.Equal(body, data) })
				},
			}
			second := &lastseqfault.Contender{
				SendDeadline: publishGivesUp,
				MayDecline:   true,
				Name:         lastSeqSecondListener,
				Write:        race.walkSecond,
				Owns: func(data []byte) bool {
					return slices.ContainsFunc(race.storedSecond(), func(m bus.StoredMessage) bool { return bytes.Equal(m.Data, data) })
				},
			}
			return first, second
		},
		Skipped: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) (bool, string) {
			return race.afterFault(ctx, t, trial).skipped()
		},
		Effects: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			return race.afterFault(ctx, t, trial).effects
		},
		Expect: keptCursorExpect[shape],
	}
}

// keptCursorNoControl is why neither planted change of a control has anything to act on.
const keptCursorNoControl = "no read of the second walk met the fault, so markDrained " +
	"had nothing to act on, and its claim named the sequence of the cursor it read (roleKeepLaneCursor.seq, " +
	"which roleKeepLaneCursor.write's PublishCursorAt names), the " +
	"first walk's, so the cursor did not go back behind an earlier copy's Kept for the planted reader to act on"

const keptCursorLedgerNoControl = "no read of the second walk met the fault, so markDrained had nothing to act on, " +
	"and the second walk passed over the copies the first walk forwarded, which the delivery ledger holds as delivered " +
	"(keptRoleForwardAttempt), and forwarded the copies the first walk left, since only forwards count toward its drain bound, " +
	"so the cursor ended at the lane's last copy and the walk after the fault found no copy past it for the planted reader to hand past"

var keptCursorExpect = map[lastseqfault.Shape]map[lastseqfault.Trial]lastseqfault.Expectation{
	lastseqfault.AfterLanding: {
		{Fault: lastseqfault.LeaderCopy, Placement: lastseqfault.BeforeReads, Variant: lastseqfault.PlantedSuccess}: {Harms: []string{"skipped"}},
		{Fault: lastseqfault.EveryCopy, Placement: lastseqfault.BeforeReads, Variant: lastseqfault.PlantedSuccess}:  {Harms: []string{"skipped"}},
		{Fault: lastseqfault.LeaderCopy, Placement: lastseqfault.AfterReads, Variant: lastseqfault.PlantedSuccess}:  {Harms: []string{"lost"}},
		{Fault: lastseqfault.EveryCopy, Placement: lastseqfault.AfterReads, Variant: lastseqfault.PlantedSuccess}:   {Harms: []string{"lost"}},
		{Fault: lastseqfault.Transient, Variant: lastseqfault.PlantedNoGate}:                                        {None: keptCursorNoControl, EveryBuild: true},
	},
	lastseqfault.BeforeLanding: {
		{Fault: lastseqfault.LeaderCopy, Placement: lastseqfault.AfterReads, Variant: lastseqfault.PlantedSuccess}: {Harms: []string{"skipped"}},
		{Fault: lastseqfault.EveryCopy, Placement: lastseqfault.AfterReads, Variant: lastseqfault.PlantedSuccess}:  {Harms: []string{"skipped"}},
		{Fault: lastseqfault.Transient, Variant: lastseqfault.PlantedNoGate}:                                       {None: keptCursorLedgerNoControl},
	},
}

// cursorRace is one run of row A3: the two listeners' configurations, the copies on the lane, the
// first walk's cursor writes, what the second walk did, and what the walks after the fault did.
type cursorRace struct {
	// t and ctx are the trial's, for the read of the second walk's writes (storedSecond).
	t             *testing.T
	ctx           context.Context
	first, second listenerDeliveryHandlerConfig
	copies        []lastSeqMessage
	// firstBodies are the cursor bodies the first walk wrote, firstLast the sequence of the last
	// of them and firstKept its Kept.
	firstBodies [][]byte
	firstLast   uint64
	firstKept   uint64
	// secondWalk is the second listener's configuration for its walk, bounded as the first walk
	// is, with its publishes tallied in secondTally.
	secondWalk  listenerDeliveryHandlerConfig
	secondTally *lastSeqTally
	// secondStored are the cursor copies the second walk's writes left, once secondRead is set.
	secondStored     []bus.StoredMessage
	secondRead       bool
	afterFaultResult *cursorAfter
	// planted is set for a control, whose walks run the planted changes.
	planted bool
	// markedDrained is the Kept the planted walk tried to mark the cursor at (markDrained), 0 where
	// it tried none, and drainedOn what its read of the lane answered.
	markedDrained uint64
	drainedOn     string
}

// newCursorRace opens the two listeners on the rig, has the holder claim the role, and keeps
// lsfKeptCopies role messages on its lane as the listener keeps one (keepRoleMessage).
func newCursorRace(t *testing.T, rig *lastseqfault.Rig) *cursorRace {
	t.Helper()
	first := lastSeqListener(t, rig.ContenderURL(1), lastSeqFirstListener)
	second := lastSeqListener(t, rig.ContenderURL(2), lastSeqSecondListener)
	claimRoleWith(t, first, lsfKeptHolder, lsfKeptRole, liveRoleActEntry)
	race := &cursorRace{t: t, ctx: testwait.Context(t), first: first.config, second: second.config, secondTally: &lastSeqTally{}}
	race.secondWalk = race.secondTally.tallied(t, race.second)
	race.secondWalk.keptDrainMax = lsfWalked
	keeping := race.first
	keeping.client = bustest.Client(t, rig.ContenderURL(1), heldClient(t)...)
	keeping.keepPublish = keeping.client.PublishStoredAckKeptFor
	for n := range lsfKeptCopies {
		item := lastSeqRoleMessage(lsfKeptRole, n+1)
		kept, err := keepRoleMessage(keeping, lsfKeptRole, item, bus.Keep{})
		if err != nil {
			t.Fatalf("keep role message %d on %s's lane: %v", n+1, lsfKeptRole, err)
		}
		race.copies = append(race.copies, lastSeqMessage{seq: kept.sequence, event: item.EventID})
	}
	return race
}

// walkFirst is the first writer: the first listener's walk of the lane, bounded to lsfWalked
// forwards.
func (r *cursorRace) walkFirst(ctx context.Context) error {
	lane := keptLane{role: lsfKeptRole}
	head, err := readKeptLaneHead(ctx, r.first.client, lane)
	if err != nil {
		return err
	}
	cfg := r.first
	cfg.keptDrainMax = lsfWalked
	result, err := walkKeptRole(ctx, cfg, lane, lsfKeptHolder, liveRoleActEntry, head, time.Now, reportsInline)
	if err != nil {
		return err
	}
	if result.forwarded != lsfWalked {
		return fmt.Errorf("the first walk forwarded %d copies, ending %v; want %d", result.forwarded, result.end, lsfWalked)
	}
	written, err := readStoredFrom(ctx, r.first.client, lane.cursorSubject(), 1)
	if err != nil {
		return err
	}
	if len(written) == 0 {
		return errors.New("the first walk left no cursor")
	}
	for _, message := range written {
		r.firstBodies = append(r.firstBodies, message.Data)
	}
	last := written[len(written)-1]
	var cursor bus.KeptRoleCursor
	if err := json.Unmarshal(last.Data, &cursor); err != nil {
		return err
	}
	r.firstLast, r.firstKept = last.Sequence, cursor.Kept
	return nil
}

// walkSecond is the second writer: the second listener's walk of the lane from the head it reads,
// which, as a handover's pass does, it starts only where the head holds a copy past the cursor
// (keptLaneHandover.pass). It answers the walk's error, or, for a walk that ended before it
// finished a copy, why it ended.
func (r *cursorRace) walkSecond(ctx context.Context, answered func()) error {
	r.second.takeoverFaults.set.Store(&takeoverFaultSet{keptCursorAnswered: func(string) { answered() }})
	defer r.second.takeoverFaults.set.Store(nil)
	lane := keptLane{role: lsfKeptRole}
	head, err := readKeptLaneHead(ctx, r.second.client, lane)
	switch {
	case r.planted && (errors.Is(err, bus.ErrUnreadableSubject) || err == nil && !head.left):
		r.drainedOn = "no copy past the cursor"
		if err != nil {
			r.drainedOn = err.Error()
		}
		return r.markDrained(ctx, lane)
	case err != nil:
		return err
	case !head.left:
		return errLastSeqWalkReadNothing
	}
	result, err := walkKeptRole(ctx, r.secondWalk, lane, lsfKeptHolder, liveRoleActEntry, head, time.Now, reportsInline)
	// A walk finishes a copy only past a cursor write that landed, so one that finished none is
	// answered as a writer whose write did not.
	switch {
	case err != nil:
		return err
	case result.forwarded > 0 || result.ended > 0:
		return nil
	case result.end == roleKeepLaneBusy:
		return errLastSeqLaneBusy
	case result.end == roleKeepHolderMoved:
		return errLastSeqLaneNotHeld
	}
	return errLastSeqWalkReadNothing
}

// markDrained is the planted walk that takes a lane it cannot read for one drained to its end: it
// reads the cursor, takes one it cannot read for none, and marks it at the stream's last sequence,
// which is past every copy the lane holds, through roleKeepLaneCursor.write at the sequence that
// read gave.
func (r *cursorRace) markDrained(ctx context.Context, lane keptLane) error {
	stored, err := r.second.client.ReadKeptRoleCursorAt(ctx, lane.role, lane.cursorSubject())
	if err != nil && !errors.Is(err, bus.ErrUnreadableSubject) {
		return err
	}
	info, err := r.second.client.JS().StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		return err
	}
	r.markedDrained = info.State.LastSeq
	hold := &roleKeepLaneCursor{cfg: r.second, role: lsfKeptRole, holder: lsfKeptHolder, subject: lane.cursorSubject(), seq: stored.Sequence}
	return hold.write(ctx, bus.KeptRoleCursor{Kept: info.State.LastSeq})
}

// storedSecond are the copies of the cursor stored after the first walk's last write, each a
// write of the second walk's, read once: the rig asks whose a copy is (Owns) once the fault has
// cleared, and before the walks after the fault write the cursor again.
func (r *cursorRace) storedSecond() []bus.StoredMessage {
	r.t.Helper()
	if !r.secondRead {
		stored, err := readStoredFrom(r.ctx, r.second.client, keptLane{role: lsfKeptRole}.cursorSubject(), r.firstLast+1)
		if err != nil {
			r.t.Fatalf("read the second walk's copies of %s's cursor: %v", lsfKeptRole, err)
		}
		r.secondStored, r.secondRead = stored, true
	}
	return r.secondStored
}

// cursorAfter is what the second walk and the walks after the fault did (afterFault).
type cursorAfter struct {
	effects []string
	// unforwarded are the copies the holder's subject holds no forward of after the walks, and
	// that no dead letter or notice told of.
	unforwarded []string
}

// afterFault runs, once, the second listener's walks of the lane once the fault has cleared, under
// a planted control the planted reader's, and reads what the second walk and they did (the test's
// doc comment).
func (r *cursorRace) afterFault(ctx context.Context, t *testing.T, trial lastseqfault.Trial) *cursorAfter {
	t.Helper()
	if r.afterFaultResult != nil {
		return r.afterFaultResult
	}
	after := &cursorAfter{}
	r.afterFaultResult = after
	client := r.second.client
	lane := keptLane{role: lsfKeptRole}

	onCursor, err := readStoredFrom(ctx, client, lane.cursorSubject(), 1)
	if err != nil {
		t.Fatalf("read the copies of %s's cursor: %v", lsfKeptRole, err)
	}
	var (
		copies []string
		// secondKept is the lowest Kept of the second walk's stored writes, and secondWrote
		// whether the stream stored any.
		secondKept  uint64
		secondWrote bool
	)
	for _, message := range onCursor {
		var cursor bus.KeptRoleCursor
		_ = json.Unmarshal(message.Data, &cursor)
		writer := "the first walk's"
		if message.Sequence > r.firstLast {
			writer = "the second walk's"
			if !secondWrote || cursor.Kept < secondKept {
				secondKept = cursor.Kept
			}
			secondWrote = true
		}
		copies = append(copies, fmt.Sprintf("%d: kept %d claiming %d (%s)", message.Sequence, cursor.Kept, cursor.Claiming, writer))
	}
	after.effects = append(after.effects, "the cursor's copies: "+strings.Join(copies, "; "))
	wentBack := secondWrote && secondKept < r.firstKept
	switch {
	case !secondWrote:
		after.effects = append(after.effects, "the stream stored no cursor write of the second walk")
	case wentBack:
		after.effects = append(after.effects, fmt.Sprintf("the second walk's write moved the cursor back from kept %d to kept %d", r.firstKept, secondKept))
	}
	if r.markedDrained != 0 {
		after.effects = append(after.effects, fmt.Sprintf("planted: the second walk's read of the lane answered %q, which it took for a lane drained to its end, and it tried to mark the cursor at kept %d", r.drainedOn, r.markedDrained))
	}
	again, fresh := r.forwardsOf(r.secondTally)
	if len(again) > 0 {
		after.effects = append(after.effects, fmt.Sprintf("the second walk forwarded again the copies the first walk forwarded: %s", lastSeqSeqs(again)))
	}
	if len(fresh) > 0 {
		after.effects = append(after.effects, fmt.Sprintf("the second walk forwarded the copies the first walk left: %s", lastSeqSeqs(fresh)))
	}

	tally := &lastSeqTally{}
	cfg := tally.tallied(t, r.second)
	past := func() time.Time { return time.Now().Add(bus.KeptRoleClaimWindow + time.Second) }
	plant := lastSeqPlanted(trial) && wentBack
	for walk := range lsfWalks {
		head, err := readKeptLaneHead(ctx, client, lane)
		if err != nil {
			t.Fatalf("read %s's kept lane head once the fault cleared: %v", lsfKeptRole, err)
		}
		if walk == 0 {
			after.effects = append(after.effects, fmt.Sprintf("the walk after the fault read the cursor at kept %d claiming %d, the lane's last copy at %d",
				head.cursor.Kept, head.cursor.Claiming, head.last))
		}
		if !head.left {
			break
		}
		if plant {
			head.cursor.Kept = head.last
			after.effects = append(after.effects, fmt.Sprintf("planted: the reader handed the walk a head with its kept at %d, the end of the lane", head.last))
		}
		result, err := walkKeptRole(ctx, cfg, lane, lsfKeptHolder, liveRoleActEntry, head, past, reportsInline)
		if err != nil {
			after.effects = append(after.effects, fmt.Sprintf("the walk after the fault ended with: %v", err))
			break
		}
		if plant || result.end != roleKeepWorkLeft {
			break
		}
	}
	if trial.Variant == lastseqfault.PlantedNoGate && !plant && r.markedDrained == 0 {
		after.effects = append(after.effects, "control outcome: none: "+keptCursorNoControl)
	}

	forwarded := storedEnvelopesFrom(t, ctx, client, contracts.LegacyAgentSubject(lsfKeptHolder), 1)
	var none []uint64
	for _, c := range r.copies {
		if copiesOf(forwarded, c.event) == 0 && !tally.toldOf(c.event) && !r.secondTally.toldOf(c.event) {
			after.unforwarded = append(after.unforwarded, fmt.Sprintf("%d (event %s)", c.seq, c.event))
		}
		bySecond, _ := publishedOf(r.secondTally.forwards, c.event)
		byAfter, _ := publishedOf(tally.forwards, c.event)
		if c.seq > r.firstKept && bySecond == 0 && byAfter == 0 {
			none = append(none, c.seq)
		}
	}
	again, fresh = r.forwardsOf(tally)
	if len(again) > 0 {
		after.effects = append(after.effects, fmt.Sprintf("the walks after the fault forwarded again the copies the first walk forwarded: %s", lastSeqSeqs(again)))
	}
	if len(fresh) > 0 {
		after.effects = append(after.effects, fmt.Sprintf("the walks after the fault forwarded the copies the first walk left: %s", lastSeqSeqs(fresh)))
	}
	if len(none) > 0 {
		after.effects = append(after.effects, fmt.Sprintf("neither the second walk nor the walks after the fault forwarded the copies the first walk left: %s", lastSeqSeqs(none)))
	}
	return after
}

// forwardsOf are the lane's copies the walks of tally forwarded: again where the first walk had
// forwarded them, and fresh where it left them.
func (r *cursorRace) forwardsOf(tally *lastSeqTally) (again, fresh []uint64) {
	for _, c := range r.copies {
		if made, _ := publishedOf(tally.forwards, c.event); made == 0 {
			continue
		}
		if c.seq <= r.firstKept {
			again = append(again, c.seq)
		} else {
			fresh = append(fresh, c.seq)
		}
	}
	return again, fresh
}

// skipped reports whether a copy on the lane before the fault is one the holder's subject holds no
// forward of after the walks, with none told of it.
func (a *cursorAfter) skipped() (bool, string) {
	if len(a.unforwarded) == 0 {
		return false, ""
	}
	return true, fmt.Sprintf("kept copies on role %s's lane with no forward on %s after the walks, and no dead letter or notice: %s",
		lsfKeptRole, contracts.LegacyAgentSubject(lsfKeptHolder), strings.Join(a.unforwarded, "; "))
}
