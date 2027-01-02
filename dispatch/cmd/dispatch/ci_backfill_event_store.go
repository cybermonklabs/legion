package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/lanerepair"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
)

// The event store reads the stream that the answers go to. A long run pauses at the first two bounds
// and goes on below the last two. --pause-at and --resume-below replace the two counts. These defaults
// leave room for the two batches of 100 messages that the event store can hold unacknowledged while
// nothing waits.
const (
	eventStorePausedAt     = 300
	eventStorePausedAtAge  = 30 * time.Second
	eventStoreGoesOnUnder  = 150
	eventStoreGoesOnBefore = 15 * time.Second
)

// A paused run counts the message that it wants to publish next, and until its end the one that each
// stopped installation gave up. Ten leaves room for the first and for eight of the others, more than the
// App has installations: with less, these alone could keep the run paused for good.
const eventStoreGoesOnUnderAtLeast = 10

type eventStoreLimits struct{ pausedAt, goesOnUnder uint64 }

func (l eventStoreLimits) refusal() error {
	if l.goesOnUnder < eventStoreGoesOnUnderAtLeast || l.goesOnUnder >= l.pausedAt {
		return fmt.Errorf("--resume-below is %d and --pause-at is %d, but --resume-below must be %d or more, because a paused run also counts its own next message and those that stopped installations gave up, and --pause-at must be greater than it",
			l.goesOnUnder, l.pausedAt, eventStoreGoesOnUnderAtLeast)
	}
	return nil
}

const (
	eventStoreReadEvery    = time.Second
	eventStoreUnreadAtMost = 10 * time.Minute
)

// eventStoreLag is how many messages the event store has not acknowledged, and a time that the oldest
// of them is younger than. The time is zero where no reading bounds it.
type eventStoreLag struct {
	messages uint64
	since    time.Time
}

// Between the two pairs of bounds a run keeps the state it has.
func (l eventStoreLag) allows(limits eventStoreLimits, running bool, more uint64, now time.Time) bool {
	messages, age := limits.goesOnUnder, eventStoreGoesOnBefore
	if running {
		messages, age = limits.pausedAt, eventStorePausedAtAge
	}
	return !l.since.IsZero() && l.messages+more < messages && now.Sub(l.since) < age
}

func (l eventStoreLag) at(now time.Time) string {
	oldest := "of unknown age"
	if !l.since.IsZero() {
		oldest = fmt.Sprintf("at most %s old", (now.Sub(l.since) + time.Second - 1).Truncate(time.Second))
	}
	return fmt.Sprintf("the event store has not acknowledged %d messages, the oldest %s", l.messages, oldest)
}

type streamReading struct {
	asked   time.Time
	lastSeq uint64
}

// eventStoreReadings bounds the age of the oldest message that the event store has not acknowledged,
// without reading a message. Such a message came after every reading of the stream whose last message
// the event store has acknowledged, and after every reading that found none open.
type eventStoreReadings struct {
	epoch, reader  int64
	lastSeq, floor uint64
	kept           []streamReading
}

func (r *eventStoreReadings) add(asked time.Time, stream bus.NotificationStreamState, reader bus.CIConsumerState) eventStoreLag {
	if stream.Epoch != r.epoch || reader.Created != r.reader || stream.LastSeq < r.lastSeq || reader.AckFloorStreamSeq < r.floor {
		r.kept = nil
	}
	r.epoch, r.reader, r.lastSeq, r.floor = stream.Epoch, reader.Created, stream.LastSeq, reader.AckFloorStreamSeq
	lag := eventStoreLag{messages: reader.NumPending + uint64(reader.NumAckPending)}
	if lag.messages == 0 {
		r.kept = []streamReading{{asked: asked}}
	} else {
		r.kept = append(r.kept, streamReading{asked, stream.LastSeq})
	}
	for i, reading := range slices.Backward(r.kept) {
		if reading.lastSeq <= reader.AckFloorStreamSeq {
			r.kept, lag.since = r.kept[i:], reading.asked
			break
		}
	}
	return lag
}

// eventStoreGate is one for all installations of a run. Each message is published under mu, and who
// finds the event store behind keeps mu until it has caught up: so no two installations use the same
// room, and nothing is on its way while the run is paused.
type eventStoreGate struct {
	limits      eventStoreLimits
	mu          sync.Mutex
	readings    eventStoreReadings
	lag         eventStoreLag
	readAt      time.Time
	sentSince   uint64
	running     bool
	said        bool
	unreadSince time.Time
	// unacknowledged counts the messages that were given up without the stream's acknowledgement. The
	// stream can still store each of them.
	unacknowledged uint64
}

// A commit read by hand has somebody who waits for it, and the hourly run reads few.
func (r *ciBackfillRun) pausesForEventStore() bool {
	return !r.noEventStore && r.onlyHead == nil && r.scope != backfillNeededByOpen
}

// awaitRoom returns once the stream that webhooks come in on and the event store have room for more
// messages, and halts inst where they never will. Its caller holds r.gate.mu.
func (r *ciBackfillRun) awaitRoom(ctx context.Context, inst *backfillInstallation, more uint64) error {
	for inst.stopped() == nil {
		wait, err := r.mustPause(ctx, more)
		if err == nil && wait {
			err = r.pace.clock.Sleep(ctx, eventStoreReadEvery)
		}
		switch {
		case err != nil:
			inst.halt(fmt.Errorf("ci-backfill: %s: %w", inst.owner, err))
		case !wait:
			return nil
		}
	}
	return inst.stopped()
}

func belowCeiling(stream bus.NotificationStreamState) error {
	if fill := (lanerepair.StreamFill{Bytes: stream.Bytes, Limit: stream.MaxBytes}); fill.Reached(backfillStreamCeiling) {
		return fmt.Errorf("the stream of the answers holds %d of its %d bytes, and a backfill stops at %d %%", fill.Bytes, fill.Limit, backfillStreamCeiling)
	}
	return nil
}

func (r *ciBackfillRun) mustPause(ctx context.Context, more uint64) (bool, error) {
	g, asked := &r.gate, r.pace.clock.Now()
	if g.running && asked.Sub(g.readAt) < eventStoreReadEvery && g.lag.allows(g.limits, true, g.sentSince+more, asked) {
		return false, nil
	}
	stream, err := r.lane.stream(ctx)
	if full := belowCeiling(stream); err == nil && full != nil {
		return false, full
	}
	if err == nil && !stream.FromLeader {
		err = errors.New("the server that answered for the stream does not lead it")
	}
	var reader bus.CIConsumerState
	if err == nil {
		reader, err = r.lane.eventStore(ctx)
	}
	if err == nil && !reader.Exists {
		err = fmt.Errorf("its consumer %s does not exist, and only --no-event-store says that there is no event store", bus.ClickHouseDurable)
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	now := r.pace.clock.Now()
	if took := now.Sub(asked); err == nil && took >= eventStoreReadEvery {
		err = fmt.Errorf("the reading took %s, and one of %s or more is too old to go by", took.Truncate(time.Millisecond), eventStoreReadEvery)
	}
	if err != nil {
		if g.unreadSince.IsZero() {
			g.unreadSince = asked
			fmt.Fprintf(r.out, "ci-backfill: paused: how far the event store is behind cannot be read: %v\n", err)
		}
		if unread := now.Sub(g.unreadSince); unread >= eventStoreUnreadAtMost {
			return false, fmt.Errorf("how far the event store is behind could not be read for %s: %w", unread.Truncate(time.Second), err)
		}
		g.readings, g.running, g.said = eventStoreReadings{}, false, true
		return true, nil
	}
	wasUnread := !g.unreadSince.IsZero()
	g.lag, g.readAt, g.sentSince, g.unreadSince = g.readings.add(asked, stream, reader), asked, 0, time.Time{}
	g.lag.messages += g.unacknowledged
	g.running = g.lag.allows(g.limits, g.running, more, now)
	switch {
	case !g.running && (!g.said || wasUnread):
		fmt.Fprintf(r.out, "ci-backfill: paused: %s\n", g.lag.at(now))
	case g.running && g.said:
		fmt.Fprintf(r.out, "ci-backfill: goes on: %s\n", g.lag.at(now))
	}
	g.said = !g.running
	return !g.running, nil
}

// streamRoom is awaitRoom for a request. waited says that it took a second or longer, also where another
// installation held the gate, so the caller asks again for what it waited for before. A form that does not
// pause never waited: a hub that answers slowly would keep it from its request, without a line or a limit.
func (r *ciBackfillRun) streamRoom(ctx context.Context, inst *backfillInstallation) (waited bool, err error) {
	if !r.pausesForEventStore() {
		stream, err := r.lane.stream(ctx)
		if err == nil {
			err = belowCeiling(stream)
		}
		if err != nil {
			inst.halt(fmt.Errorf("ci-backfill: %s: %w", inst.owner, err))
		}
		return false, inst.stopped()
	}
	began := r.pace.clock.Now()
	r.gate.mu.Lock()
	defer r.gate.mu.Unlock()
	err = r.awaitRoom(ctx, inst, 0)
	return r.pace.clock.Now().Sub(began) >= eventStoreReadEvery, err
}

// backfillRoom is lanerepair.Publisher's Room.
type backfillRoom = func(context.Context) (ended func(error), err error)

// eventStoreTurn publishes one installation's answers in order. It holds the gate from a message's first
// attempt until the stream has acknowledged that message, so at most one message of the run can be stored
// without the run knowing it.
type eventStoreTurn struct {
	run        *ciBackfillRun
	inst       *backfillInstallation
	held, open bool
}

func (t *eventStoreTurn) room(ctx context.Context) (func(error), error) {
	g := &t.run.gate
	if !t.held {
		g.mu.Lock()
		t.held = true
	}
	if err := t.run.awaitRoom(ctx, t.inst, 1); err != nil {
		return nil, err
	}
	g.sentSince++
	return t.attempted, nil
}

func (t *eventStoreTurn) attempted(err error) {
	g := &t.run.gate
	if t.open = err != nil; t.open {
		// The next attempt needs a reading of its own.
		g.readAt = time.Time{}
		return
	}
	t.held = false
	g.mu.Unlock()
}

func (t *eventStoreTurn) end(err error) {
	if !t.held {
		return
	}
	g := &t.run.gate
	if t.open {
		g.unacknowledged++
		t.inst.halt(fmt.Errorf("ci-backfill: %s: an answer that the stream did not acknowledge counts as waiting until the run ends: %w", t.inst.owner, err))
	}
	t.held = false
	g.mu.Unlock()
}

func (r *ciBackfillRun) publish(ctx context.Context, inst *backfillInstallation, subject string, read lanerepair.Read) (uint64, []string, error) {
	turn := &eventStoreTurn{run: r, inst: inst}
	room := turn.room
	if !r.pausesForEventStore() {
		room = nil
	}
	last, ids, err := r.lane.publish(ctx, room, subject, read, lanerepair.Fields{Reason: contracts.RepairColdStart})
	turn.end(err)
	return last, ids, err
}
