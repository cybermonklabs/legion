package main

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

// The event store reads the stream that the answers go to. A long run pauses at the first two bounds
// and goes on below the last two. Both counts leave room for the two batches of 100 messages that the
// event store can hold unacknowledged while nothing waits.
const (
	eventStorePausedAt     = 300
	eventStorePausedAtAge  = 30 * time.Second
	eventStoreGoesOnUnder  = 150
	eventStoreGoesOnBefore = 15 * time.Second
)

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
func (l eventStoreLag) allows(running bool, more uint64, now time.Time) bool {
	messages, age := uint64(eventStoreGoesOnUnder), eventStoreGoesOnBefore
	if running {
		messages, age = eventStorePausedAt, eventStorePausedAtAge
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
	mu          sync.Mutex
	readings    eventStoreReadings
	lag         eventStoreLag
	readAt      time.Time
	sentSince   uint64
	running     bool
	said        bool
	unreadSince time.Time
}

// A commit read by hand has somebody who waits for it, and the hourly run reads few.
func (r *ciBackfillRun) pausesForEventStore() bool {
	return !r.noEventStore && r.onlyHead == nil && r.scope != backfillNeededByOpen
}

// awaitRoom returns once the stream that webhooks come in on and the event store have room for more
// messages, and halts inst where they never will. paused says that the run waited. Its caller holds
// r.gate.mu.
func (r *ciBackfillRun) awaitRoom(ctx context.Context, inst *backfillInstallation, more uint64) (paused bool, err error) {
	for inst.stopped() == nil {
		wait, err := r.mustPause(ctx, more)
		if err == nil && wait {
			paused, err = true, r.pace.clock.Sleep(ctx, eventStoreReadEvery)
		}
		switch {
		case err != nil:
			inst.halt(fmt.Errorf("ci-backfill: %s: %w", inst.owner, err))
		case !wait:
			return paused, nil
		}
	}
	return paused, inst.stopped()
}

func (r *ciBackfillRun) mustPause(ctx context.Context, more uint64) (bool, error) {
	g, asked := &r.gate, r.pace.clock.Now()
	if g.running && asked.Sub(g.readAt) < eventStoreReadEvery && g.lag.allows(true, g.sentSince+more, asked) {
		return false, nil
	}
	stream, err := r.lane.stream(ctx)
	if fill := (lanerepair.StreamFill{Bytes: stream.Bytes, Limit: stream.MaxBytes}); err == nil && fill.Reached(backfillStreamCeiling) {
		return false, fmt.Errorf("the stream of the answers holds %d of its %d bytes, and a backfill stops at %d %%", fill.Bytes, fill.Limit, backfillStreamCeiling)
	}
	if !r.pausesForEventStore() {
		return false, err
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
	g.lag, g.readAt, g.sentSince, g.unreadSince = g.readings.add(asked, stream, reader), asked, 0, time.Time{}
	g.running = g.lag.allows(g.running, more, now)
	switch {
	case !g.running && !g.said:
		fmt.Fprintf(r.out, "ci-backfill: paused: %s\n", g.lag.at(now))
	case g.running && g.said:
		fmt.Fprintf(r.out, "ci-backfill: goes on: %s\n", g.lag.at(now))
	}
	g.said = !g.running
	return !g.running, nil
}

func (r *ciBackfillRun) streamRoom(ctx context.Context, inst *backfillInstallation) (paused bool, err error) {
	r.gate.mu.Lock()
	defer r.gate.mu.Unlock()
	return r.awaitRoom(ctx, inst, 0)
}

// room is what the run's publisher asks before each message, a repeat included. It holds the gate until
// the message is published.
func (r *ciBackfillRun) room(inst *backfillInstallation) func(context.Context) (func(), error) {
	if !r.pausesForEventStore() {
		return nil
	}
	return func(ctx context.Context) (func(), error) {
		r.gate.mu.Lock()
		if _, err := r.awaitRoom(ctx, inst, 1); err != nil {
			r.gate.mu.Unlock()
			return nil, err
		}
		r.gate.sentSince++
		return r.gate.mu.Unlock, nil
	}
}
