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
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	lsfKeptRole   = "lsf-kept-role"
	lsfKeptHolder = "ses_lsf_holder"
)

const (
	lsfKeptCopies = 4
	lsfWalked     = 2
	lsfWalks      = lsfKeptCopies + 2
)

var errLastSeqWalkReadNothing = errors.New("the walk read no copy past the cursor on the lane, so it wrote no cursor")

var errLastSeqLaneBusy = errors.New("another walk has the lane: the walk read that walk's claim, or its own claim lost the compare-and-swap, so it finished no copy")

var errLastSeqLaneNotHeld = errors.New("the role's claim no longer names the walk's holder, so it left the lane and finished no copy")

func TestLastSeqFaultTheKeptRoleCursor(t *testing.T) {
	lastseqfault.Run(t, keptCursorCase(lastseqfault.AfterLanding))
}

func TestLastSeqFaultTheKeptRoleCursorBeforeLanding(t *testing.T) {
	lastseqfault.Run(t, keptCursorCase(lastseqfault.BeforeLanding))
}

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
		NoRead:             noRead,
		Account:            "$G",
		Stream:             bus.Stream,
		Subject:            bus.KeptRoleCursorSubject(lsfKeptRole),
		Shape:              shape,
		Provision:          provisionLastSeqStream,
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

const keptCursorNoControl = "no read of the second walk answered \"not found\", so markDrained " +
	"had nothing to act on, and its claim named the sequence of the cursor it read (roleKeepLaneCursor.seq, " +
	"which roleKeepLaneCursor.write's PublishCursorAt names), the " +
	"first walk's, so the cursor did not go back behind an earlier copy's Kept for the planted reader to act on"

var keptCursorExpect = map[lastseqfault.Shape]map[lastseqfault.Trial]lastseqfault.Expectation{
	lastseqfault.AfterLanding: {
		{Fault: lastseqfault.Transient, Variant: lastseqfault.PlantedNoGate}: {None: keptCursorNoControl},
	},
}

type cursorRace struct {
	t                *testing.T
	ctx              context.Context
	first, second    listenerDeliveryHandlerConfig
	copies           []lastSeqMessage
	firstBodies      [][]byte
	firstLast        uint64
	firstKept        uint64
	secondWalk       listenerDeliveryHandlerConfig
	secondTally      *lastSeqTally
	secondStored     []bus.StoredMessage
	secondRead       bool
	afterFaultResult *cursorAfter
	planted          bool
	markedDrained    uint64
}

func newCursorRace(t *testing.T, rig *lastseqfault.Rig) *cursorRace {
	t.Helper()
	first := lastSeqListener(t, rig.ContenderURL(1), lastSeqFirstListener)
	second := lastSeqListener(t, rig.ContenderURL(2), lastSeqSecondListener)
	claimRoleWith(t, first, lsfKeptHolder, lsfKeptRole, liveRoleActEntry)
	race := &cursorRace{t: t, ctx: testwait.Context(t), first: first.config, second: second.config, secondTally: &lastSeqTally{}}
	race.secondWalk = race.secondTally.tallied(t, race.second)
	race.secondWalk.keptDrainMax = lsfWalked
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
	}
	result, err := walkKeptRole(ctx, r.secondWalk, lane, lsfKeptHolder, liveRoleActEntry, head, time.Now, reportsInline)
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
	hold := &roleKeepLaneCursor{cfg: r.second, role: lsfKeptRole, holder: lsfKeptHolder, subject: lane.cursorSubject(), seq: stored.Sequence}
	return hold.write(ctx, bus.KeptRoleCursor{Kept: info.State.LastSeq})
}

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

type cursorAfter struct {
	effects     []string
	unforwarded []string
}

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
		copies      []string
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
		after.effects = append(after.effects, fmt.Sprintf("planted: the second walk read the lane's \"no message\" as drained to its end and marked the cursor at kept %d", r.markedDrained))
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

func (a *cursorAfter) skipped() (bool, string) {
	if len(a.unforwarded) == 0 {
		return false, ""
	}
	return true, fmt.Sprintf("kept copies on role %s's lane with no forward on %s after the walks, and no dead letter or notice: %s",
		lsfKeptRole, contracts.LegacyAgentSubject(lsfKeptHolder), strings.Join(a.unforwarded, "; "))
}
