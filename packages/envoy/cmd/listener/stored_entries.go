package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
)

const entriesReadEvery = time.Second

const entriesCatchUpWait = time.Second

type storedMessagePlace struct {
	streamID string
	seq      uint64
}

type storedEntries struct {
	sessions *session.SessionRegistry
	stream   *bus.SessionConsumers
	clock    func() clock.Clock
	logger   *logging.Logger
	ctx      context.Context
	runs     *inflight

	mu      sync.Mutex
	through storedMessagePlace
	asked   storedMessagePlace
	began   time.Time
	reading bool
	failing bool
}

func (e *storedEntries) cover(place storedMessagePlace) bool {
	if e == nil {
		return true
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.coverLocked(place)
}

func (e *storedEntries) coverLocked(place storedMessagePlace) bool {
	return place.streamID != "" && place.streamID == e.through.streamID && place.seq != 0 && place.seq <= e.through.seq
}

func (e *storedEntries) ask(place storedMessagePlace) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if place.streamID != e.asked.streamID || place.seq > e.asked.seq {
		e.asked = place
	}
	if !e.reading {
		e.reading = true
		e.readNextLocked()
	}
}

func (e *storedEntries) readNextLocked() {
	wait := e.began.Add(entriesReadEvery).Sub(e.clock().Now())
	if wait <= 0 {
		e.runs.Go(e.read)
		return
	}
	e.clock().AfterFunc(wait, func() {
		if e.ctx.Err() == nil {
			e.runs.Go(e.read)
		}
	})
}

func (e *storedEntries) read() {
	e.mu.Lock()
	asked := e.asked
	e.began = e.clock().Now()
	e.mu.Unlock()
	ctx, cancel := clock.WithShownTimeout(e.clock(), e.ctx, relayRestartCallBudget())
	defer cancel()
	var through storedMessagePlace
	var caughtUp bool
	var err error
	if through.streamID, through.seq, err = e.stream.StreamIDAndLastSequence(ctx); err == nil {
		caughtUp, err = e.sessions.CaughtUp(ctx, entriesCatchUpWait)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.noteLocked(caughtUp, err)
	if caughtUp && (through.streamID != e.through.streamID || through.seq > e.through.seq) {
		e.through = through
	}
	e.reading = caughtUp && e.asked != asked && !e.coverLocked(e.asked)
	if e.reading {
		e.readNextLocked()
	}
}

func (e *storedEntries) noteLocked(caughtUp bool, err error) {
	switch failing := e.failing; {
	case caughtUp:
		e.failing = false
		if failing {
			e.logger.Info("listener reads again how far its copy of the session entries reaches; it ends the messages it withholds")
		}
	case !failing && e.ctx.Err() == nil:
		e.failing = true
		reason := "the copy did not catch up in time"
		if err != nil {
			reason = err.Error()
		}
		e.logger.Warn("listener could not read how far its copy of the session entries reaches; it gives back each message it would withhold, and logs again once a read answers",
			slog.String("error", reason))
	}
}
