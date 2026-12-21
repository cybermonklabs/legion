package main

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read of the stream (bus.Client.StreamExists) whose reply the drop of its connection lost, made
// by each of Dispatch's two readers of the stream: the start check (checkStreamAtStart) answers the
// loss while the connection is still down, leaving presence unknown under a WARN that names the
// loss; and the follow (streamPresence.follow), whose own read is lost, reads the stream again once
// the connection is back, woken by the connection change, and reads it present. The follow runs on
// a fake clock the row never moves, so no period of the follow's reads the stream again: only the
// wake on the connection change does. Each time the hold withholds the read's reply, then cuts the
// connection and refuses every reconnect until the row has read what the reader did while the
// connection was down.
func TestAStreamReadLostWithItsConnectionIsAnsweredAtTheStartAndReadAgainByTheFollow(t *testing.T) {
	t.Parallel()
	_, server := testnats.Start(t)
	hold := testnats.StartReplyHold(t, server)
	t.Cleanup(hold.Restore)
	publisher := connectDispatchPublisher(t, server, hold.URL(), bus.WithStreamSubjectsRefresh(time.Hour))
	streamRead := "$JS.API.STREAM.INFO." + bus.Stream
	held := hold.Hold(streamRead)
	log := &logtest.Recorder{}
	answer := make(chan streamState, 1)
	go func() { answer <- checkStreamAtStart(testwait.Context(t), publisher, clock.Real(), slog.New(log)) }()
	testwait.Receive(t, "the hold to withhold the start check's stream read", held.Withheld())
	hooked := publisher.HookedConnectionEvents()
	hold.Cut()
	state := testwait.Receive(t, "the start check whose read the drop lost", answer)
	if publisher.Connection().IsConnected() {
		t.Fatalf("the start check answered %v only once the publisher was connected again, want it answered while the connection was down", state)
	}
	if state != streamUnknown {
		t.Fatalf("the start check whose read the drop lost = %v, want unknown", state)
	}
	var logged error
	if records := log.Records(); len(records) == 1 && records[0].Level == slog.LevelWarn {
		records[0].Attrs(func(attr slog.Attr) bool {
			if attr.Key == "error" {
				logged, _ = attr.Value.Any().(error)
			}
			return true
		})
	}
	if !errors.Is(logged, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the start check logged %v, want one WARN whose error is bus.ErrRequestLostWithConnection", log.Records())
	}
	hold.Restore()
	// The publisher's reconnect hooks run on the connection it makes again before the follow's
	// read is held, so the hold takes the follow's read and no read of theirs.
	testwait.Until(t, "the publisher's reconnect hooks to run on the connection it made again (the last read is the events they covered)", func() (uint64, bool) {
		events := publisher.HookedConnectionEvents()
		return events, events > hooked
	})

	held = hold.Hold(streamRead)
	presence := newStreamPresence(state)
	ctx, stop := context.WithCancel(testwait.Context(t))
	followed := make(chan struct{})
	go func() {
		defer close(followed)
		presence.follow(ctx, publisher, clocktest.New(time.Now()), slog.New(&logtest.Recorder{}))
	}()
	t.Cleanup(func() {
		stop()
		<-followed
	})
	testwait.Receive(t, "the hold to withhold the follow's stream read", held.Withheld())
	hold.Cut()
	testwait.Until(t, "the publisher to read its connection down once the hold was cut", func() (bool, bool) {
		up := publisher.Connection().IsConnected()
		return up, !up
	})
	if got := presence.state(); got == streamPresent {
		t.Fatalf("the follow whose read the drop lost read the stream %v while the connection was down", got)
	}
	hold.Restore()
	testwait.Until(t, "the follow to read the stream present once the connection was back", func() (streamState, bool) {
		return presence.state(), presence.state() == streamPresent
	})
}
