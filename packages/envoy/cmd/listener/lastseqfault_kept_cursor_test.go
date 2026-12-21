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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/lastseqfault"
	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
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

// errLastSeqWalkReadNothing is a walk that read no copy past the cursor on its lane, which ends there
// and writes no cursor (readKeptLaneHead, role_keep.go:1519-1537).
var errLastSeqWalkReadNothing = errors.New("the walk read no copy past the cursor on the lane, so it wrote no cursor")

// errLastSeqLaneClaimed is a walk that read a claim another walk holds, which leaves the lane to that
// walk (role_keep.go:1654-1660).
var errLastSeqLaneClaimed = errors.New("the walk read a claim another walk holds, so it left the lane and wrote no cursor")

// errLastSeqLaneNotHeld is a walk that read the role's claim naming another session, which leaves
// the lane (role_keep.go:1714-1727).
var errLastSeqLaneNotHeld = errors.New("the role's claim no longer names the walk's holder, so it left the lane and wrote no cursor")

// Row A3: a kept role lane's drain cursor (bus.Client.PublishCursorAt, internal/bus/nats.go:4397-4398,
// written by roleKeepLaneCursor.write, role_keep.go:314-331), whose compare-and-swap names 0 for a
// role whose lane has never been drained (role_keep.go:302-304). Two listeners run on the rig, each
// a delivery configuration of its own (newListenerDeliveryHarnessOn) on a connection to the rig's
// member for its contender. The role's claim names a live holder, and four copies are on the
// role's lane, each kept as the listener keeps a role message it could not deliver
// (keepRoleMessage).
//
//   - The first writer is the first listener's walk of the lane (readKeptLaneHead, walkKeptRole),
//     with no cursor and a drain bound of two: it claims, forwards and confirms the lane's first
//     two copies (role_keep.go:1752, 1773, 1807) and ends with work left.
//   - The second writer is the second listener's walk: it reads the lane head (readKeptLaneHead)
//     and the role's claim (roleKeepDrainHolds), and makes the walk's first cursor write, the claim
//     of the first copy past the cursor it read, through roleKeepLaneCursor.write at the sequence
//     it read.
//
// Nothing orders two listeners' walks of one lane, so the row runs in both shapes, the walk reading
// before it writes. In the after-landing shape (TestLastSeqFaultTheKeptRoleCursor) the second
// walk's reads begin once the first walk's cursor landed: it reads that cursor and names its
// sequence, and under a fault in place before its reads its read of the lane answers "no message",
// since nats-server's message get answers every failed load so (jsMsgGetRequest,
// server/jetstream_api.go:4062-4067), and it writes nothing, as a walk of an empty lane does. In
// the before-landing shape (TestLastSeqFaultTheKeptRoleCursorBeforeLanding) its reads come before
// the first walk writes: it reads no cursor, so its claim expects 0, and is the first walk's first
// write byte for byte, so the stored copies give that one to both walks.
//
// Once the fault has cleared, the second listener walks the lane until it is drained (readKeptLaneHead
// and walkKeptRole, as a handover's pass runs them, role_keep_lanes.go:555), on a clock past
// bus.KeptRoleClaimWindow, so a claim the second walk left is no longer outstanding and the walk
// takes it over (role_keep.go:1585-1588, 1654, keptCopyClaimOf): the step the second walk takes
// next, or the next walk after it where its claim's answer was a failure. Its forwards, dead
// letters and expiry notices are tallied as they answer. Skipped is read from the stream: a copy on
// the lane before the fault is skipped when the holder's agent subject holds no forward of it and
// no dead letter or expiry notice told of it, the two ways a walk ends a copy it does not forward
// (endKeptCopyWithDeadLetter, endKeptCopyWithExpiryNotice). Effects are the cursor's copies,
// whether the second walk's write moved it back, where the walk after the fault started, and what
// it forwarded again.
//
// Both controls plant a change to the walk that ignores the fault, one for each way the fault
// reaches the walk:
//
//   - Under a fault placed before the second walk's reads, a walk that reads the lane's "no
//     message" as the lane drained to its end: it marks the cursor at the stream's last sequence,
//     past every copy the lane holds, so the sweep stops listing the lane (markDrained). Its write
//     names the cursor it read, which the fault answers "not found" too, so it expects 0.
//   - Where the second walk's write moved the cursor back behind an earlier copy's Kept, a reader
//     that hands the walk after the fault a head with its Kept at the end of the lane: a change
//     that, to keep a walk from forwarding again what the earlier cursor finished, reads the
//     cursor that went back as stale and trusts the earlier one to have finished the whole lane.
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
	var race *cursorRace
	return lastseqfault.Case{
		Row:       "A3",
		Writer:    asks.WriterListener,
		Record:    fmt.Sprintf("a kept role lane's drain cursor (bus.Client.PublishCursorAt, internal/bus/nats.go), %s", shape),
		Owner:     "INFRA-7052",
		Account:   "$G",
		Stream:    bus.Stream,
		Subject:   bus.KeptRoleCursorSubject(lsfKeptRole),
		Shape:     shape,
		Provision: provisionLastSeqStream,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			race = newCursorRace(t, rig)
			race.planted = lastSeqPlanted(trial)
			first := &lastseqfault.Contender{
				Name:  lastSeqFirstListener,
				Write: race.walkFirst,
				Owns: func(data []byte) bool {
					return slices.ContainsFunc(race.firstBodies, func(body []byte) bool { return bytes.Equal(body, data) })
				},
			}
			second := &lastseqfault.Contender{
				Name:  lastSeqSecondListener,
				Write: race.walkSecond,
				Owns: func(data []byte) bool {
					return race.secondBody != nil && bytes.Equal(race.secondBody, data)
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
const keptCursorNoControl = "no read of the second walk answered \"not found\", so markDrained " +
	"had nothing to act on, and its claim named the sequence of the cursor it read (role_keep.go:302-304, 319), the " +
	"first walk's, so the cursor did not go back behind an earlier copy's Kept for the planted reader to act on"

// keptCursorExpect is what A3's trials show where it is not the default, by shape: in the
// after-landing shape the transient fault's planted-no-gate control has nothing to act on.
var keptCursorExpect = map[lastseqfault.Shape]map[lastseqfault.Trial]lastseqfault.Expectation{
	lastseqfault.AfterLanding: {
		{Fault: lastseqfault.Transient, Placement: lastseqfault.AfterReads, Variant: lastseqfault.PlantedNoGate}: {None: keptCursorNoControl},
	},
}

// cursorRace is one run of row A3: the two listeners' configurations, the copies on the lane, the
// first walk's cursor writes, the second walk's, and what the walk after the fault did.
type cursorRace struct {
	first, second listenerDeliveryHandlerConfig
	copies        []lastSeqMessage
	// firstBodies are the cursor bodies the first walk wrote, firstLast the sequence of the last
	// of them and firstKept its Kept; secondBody is the body the second walk sent, nil where it
	// sent none.
	firstBodies      [][]byte
	firstLast        uint64
	firstKept        uint64
	secondBody       []byte
	afterFaultResult *cursorAfter
	// planted is set for a control, whose walks run the planted changes.
	planted bool
	// markedDrained is the Kept the planted walk marked the cursor at (markDrained), 0 where it
	// marked none.
	markedDrained uint64
}

// newCursorRace opens the two listeners on the rig, has the holder claim the role, and keeps
// lsfKeptCopies role messages on its lane as the listener keeps one (keepRoleMessage).
func newCursorRace(t *testing.T, rig *lastseqfault.Rig) *cursorRace {
	t.Helper()
	first := lastSeqListener(t, rig.ContenderURL(1), lastSeqFirstListener)
	second := lastSeqListener(t, rig.ContenderURL(2), lastSeqSecondListener)
	claimRoleWith(t, first, lsfKeptHolder, lsfKeptRole, liveRoleActEntry)
	race := &cursorRace{first: first.config, second: second.config}
	for n := range lsfKeptCopies {
		item := lastSeqRoleMessage(lsfKeptRole, n+1)
		kept, err := keepRoleMessage(race.first, lsfKeptRole, item, bus.Keep{})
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
	result, err := walkKeptRole(ctx, cfg, lane, lsfKeptHolder, liveRoleActEntry, head, time.Now)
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

// walkSecond is the second writer: the second listener's walk up to its first cursor write.
func (r *cursorRace) walkSecond(ctx context.Context) error {
	lane := keptLane{role: lsfKeptRole}
	head, err := readKeptLaneHead(ctx, r.second.client, lane)
	switch {
	case err != nil:
		return err
	case !head.left && r.planted:
		return r.markDrained(ctx, lane)
	case !head.left:
		return errLastSeqWalkReadNothing
	case head.cursor.ClaimOutstanding(head.written, time.Now):
		return errLastSeqLaneClaimed
	}
	held, err := roleKeepDrainHolds(ctx, r.second, lsfKeptRole, lsfKeptHolder)
	switch {
	case err != nil:
		return err
	case !held:
		return errLastSeqLaneNotHeld
	}
	next, err := r.second.client.NextStoredMessage(ctx, lane.subject(), head.cursor.Kept+1)
	if err != nil {
		return err
	}
	return r.writeSecond(ctx, lane, head.cursorSeq, bus.KeptRoleCursor{Kept: head.cursor.Kept, Claiming: next.Sequence})
}

// markDrained is the planted walk that reads the lane's "no message" as the lane drained to its
// end: it reads the cursor, and marks it at the stream's last sequence, which is past every copy
// the lane holds, at the sequence the cursor read answered.
func (r *cursorRace) markDrained(ctx context.Context, lane keptLane) error {
	stored, err := r.second.client.ReadKeptRoleCursorAt(ctx, lane.role, lane.cursorSubject())
	if err != nil {
		return err
	}
	info, err := r.second.client.JS().StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		return err
	}
	r.markedDrained = info.State.LastSeq
	return r.writeSecond(ctx, lane, stored.Sequence, bus.KeptRoleCursor{Kept: info.State.LastSeq})
}

// writeSecond is the second walk's cursor write, through roleKeepLaneCursor.write at seq, the
// sequence of the cursor it read.
func (r *cursorRace) writeSecond(ctx context.Context, lane keptLane, seq uint64, cursor bus.KeptRoleCursor) error {
	body, err := json.Marshal(cursor)
	if err != nil {
		return err
	}
	r.secondBody = body
	hold := &roleKeepLaneCursor{cfg: r.second, role: lsfKeptRole, holder: lsfKeptHolder, subject: lane.cursorSubject(), seq: seq}
	return hold.write(ctx, cursor)
}

// cursorAfter is what the walks after the fault did (afterFault).
type cursorAfter struct {
	effects []string
	// unforwarded are the copies the holder's subject holds no forward of after the walks, and
	// that no dead letter or notice told of.
	unforwarded []string
}

// afterFault runs, once, the second listener's walks of the lane once the fault has cleared, under
// a planted control the planted reader's, and reads what they did (the test's doc comment).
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
	var copies []string
	var earlierKept, newestKept uint64
	for i, message := range onCursor {
		var cursor bus.KeptRoleCursor
		_ = json.Unmarshal(message.Data, &cursor)
		copies = append(copies, fmt.Sprintf("%d: kept %d claiming %d (%s)", message.Sequence, cursor.Kept, cursor.Claiming, r.writerOf(message)))
		if i < len(onCursor)-1 {
			earlierKept = max(earlierKept, cursor.Kept)
		} else {
			newestKept = cursor.Kept
		}
	}
	after.effects = append(after.effects, "the cursor's copies: "+strings.Join(copies, "; "))
	wentBack := len(onCursor) > 1 && newestKept < earlierKept
	if wentBack {
		after.effects = append(after.effects, fmt.Sprintf("the newest cursor went back from kept %d to kept %d", earlierKept, newestKept))
	}
	if r.secondBody == nil {
		after.effects = append(after.effects, "the second walk wrote no cursor")
	}
	if r.markedDrained != 0 {
		after.effects = append(after.effects, fmt.Sprintf("planted: the second walk read the lane's \"no message\" as drained to its end and marked the cursor at kept %d", r.markedDrained))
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
		result, err := walkKeptRole(ctx, cfg, lane, lsfKeptHolder, liveRoleActEntry, head, past)
		if err != nil {
			after.effects = append(after.effects, fmt.Sprintf("the walk after the fault ended with: %v", err))
			break
		}
		if plant || result.end != roleKeepWorkLeft {
			break
		}
	}
	if lastSeqPlanted(trial) && !plant && r.markedDrained == 0 {
		after.effects = append(after.effects, "control outcome: none: "+keptCursorNoControl)
	}

	forwarded := storedEnvelopesFrom(t, ctx, client, contracts.LegacyAgentSubject(lsfKeptHolder), 1)
	var again, fresh, none []uint64
	for _, c := range r.copies {
		made, _ := publishedOf(tally.forwards, c.event)
		switch {
		case made > 0 && c.seq <= r.firstKept:
			again = append(again, c.seq)
		case made > 0:
			fresh = append(fresh, c.seq)
		case c.seq > r.firstKept:
			none = append(none, c.seq)
		}
		if copiesOf(forwarded, c.event) == 0 && !tally.toldOf(c.event) {
			after.unforwarded = append(after.unforwarded, fmt.Sprintf("%d (event %s)", c.seq, c.event))
		}
	}
	if len(again) > 0 {
		after.effects = append(after.effects, fmt.Sprintf("the walks after the fault forwarded again the copies the first walk forwarded: %s", lastSeqSeqs(again)))
	}
	if len(fresh) > 0 {
		after.effects = append(after.effects, fmt.Sprintf("the walks after the fault forwarded the copies the first walk left: %s", lastSeqSeqs(fresh)))
	}
	if len(none) > 0 {
		after.effects = append(after.effects, fmt.Sprintf("the walks after the fault forwarded none of the copies the first walk left: %s", lastSeqSeqs(none)))
	}
	return after
}

// writerOf names whose write the cursor copy message is: every copy up to the first walk's last
// write is the first walk's, and the second walk's body after it is the second walk's.
func (r *cursorRace) writerOf(message bus.StoredMessage) string {
	switch {
	case message.Sequence <= r.firstLast:
		return "the first walk's"
	case r.secondBody != nil && bytes.Equal(message.Data, r.secondBody):
		return "the second walk's"
	}
	return "a walk's after the fault"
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
