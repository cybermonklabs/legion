package main

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
)

const (
	startStreamConnectWait = 5 * time.Second
	startStreamReadWait    = 5 * time.Second
	streamFollowEvery      = 10 * time.Second
	streamFollowRead       = 5 * time.Second
)

type streamState uint32

const (
	streamUnknown streamState = iota
	streamPresent
	streamMissing
)

type streamStartReader interface {
	AwaitConnected(context.Context) bool
	StreamExists(context.Context) (bool, error)
}

func checkStreamAtStart(ctx context.Context, publisher streamStartReader, clk clock.Timeouts, log *slog.Logger) (state streamState, notFound error) {
	connectCtx, cancelConnect := clk.WithTimeout(ctx, startStreamConnectWait)
	connected := publisher.AwaitConnected(connectCtx)
	cancelConnect()
	if !connected {
		log.Info("dispatch: NATS did not answer at start; serving, and the stream is read once it answers")
		return streamUnknown, nil
	}

	readCtx, cancelRead := clock.WithShownTimeout(clk, ctx, startStreamReadWait)
	exists, err := publisher.StreamExists(readCtx)
	cancelRead()
	if err != nil {
		log.Warn("dispatch: could not read the NATS stream at start; serving, and the stream is read again while the bus answers", "stream", notificationStreamName, "error", err)
		return streamUnknown, nil
	}
	if !exists {
		// StreamExists answers false only for the server's not-found answer, which nats.go's
		// stream read returns as nats.ErrStreamNotFound.
		return streamMissing, natsgo.ErrStreamNotFound
	}
	return streamPresent, nil
}

type streamPresenceReader interface {
	ConnectionChanged() <-chan struct{}
	Connected() bool
	StreamExists(context.Context) (bool, error)
}

type streamPresence struct {
	current      atomic.Uint32
	operatorMade bool
}

func newStreamPresence(state streamState) *streamPresence {
	p := &streamPresence{}
	p.current.Store(uint32(state))
	return p
}

func (p *streamPresence) state() streamState {
	if p == nil {
		return streamUnknown
	}
	return streamState(p.current.Load())
}

func (p *streamPresence) follow(ctx context.Context, publisher streamPresenceReader, clk clock.Clock, log *slog.Logger) {
	var timer clock.Timer
	for ctx.Err() == nil {
		changed := publisher.ConnectionChanged()
		if !publisher.Connected() {
			select {
			case <-ctx.Done():
			case <-changed:
			}
			continue
		}
		if timer == nil {
			timer = clk.NewTimer(streamFollowEvery)
		} else {
			timer.Reset(streamFollowEvery)
		}
		p.followRead(ctx, changed, publisher, clk, log)
		select {
		case <-ctx.Done():
		case <-changed:
		case <-timer.C():
		}
		timer.Stop()
	}
}

func (p *streamPresence) followRead(ctx context.Context, changed <-chan struct{}, publisher streamPresenceReader, clk clock.Timeouts, log *slog.Logger) {
	select {
	case <-ctx.Done():
		return
	case <-changed:
		return
	default:
	}
	readCtx, cancel := clock.WithShownTimeout(clk, ctx, streamFollowRead)
	exists, err := publisher.StreamExists(readCtx)
	cancel()
	select {
	case <-ctx.Done():
		return
	case <-changed:
		return
	default:
	}

	var next streamState
	switch {
	case err != nil:
		next = streamUnknown
	case exists:
		next = streamPresent
	default:
		next = streamMissing
	}
	previous := p.state()
	if previous == next {
		return
	}
	p.current.Store(uint32(next))
	switch {
	case next == streamMissing:
		// Dispatch's client (bus.Connect) owns no stream, so Dispatch never makes it.
		log.Error("dispatch: the NATS stream is missing; each event still owed a publish waits in the outbox until the stream is made again", "stream", notificationStreamName, "error", bus.MissingStore(bus.Stream, p.operatorMade, false, natsgo.ErrStreamNotFound))
	case next == streamPresent && previous == streamMissing:
		log.Info("dispatch: the NATS stream is back", "stream", notificationStreamName)
	case next == streamUnknown:
		log.Warn("dispatch: could not read the NATS stream; its presence is unknown", "stream", notificationStreamName, "error", err)
	}
}
