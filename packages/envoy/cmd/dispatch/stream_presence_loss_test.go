package main

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The start's read of the stream (checkStreamAtStart, through bus.Client.StreamExists) whose reply
// the drop of its connection lost answers the loss while the connection is still down: presence
// stays unknown, the WARN names the loss, and the follow reads the stream present once the
// connection is back. The hold withholds the read's reply, then cuts the connection and refuses
// every reconnect until the start check has answered, so a read that waited out its own bound
// answers a deadline rather than the loss, and a read that waited for the reconnect never answers.
func TestAStreamReadLostWithItsConnectionLeavesPresenceUnknownAndIsReadAgain(t *testing.T) {
	t.Parallel()
	_, server := testnats.Start(t)
	hold := testnats.StartReplyHold(t, server)
	t.Cleanup(hold.Restore)
	publisher := connectDispatchPublisher(t, server, hold.URL(), bus.WithStreamSubjectsRefresh(time.Hour))
	held := hold.Hold("$JS.API.STREAM.INFO." + bus.Stream)
	log := &logtest.Recorder{}
	answer := make(chan streamState, 1)
	go func() {
		state, _ := checkStreamAtStart(testwait.Context(t), publisher, clock.Real(), slog.New(log))
		answer <- state
	}()
	testwait.Receive(t, "the hold to withhold the start's stream read", held.Withheld())
	hold.Cut()
	state := testwait.Receive(t, "the start check whose read the drop lost", answer)
	if publisher.Connection().IsConnected() {
		t.Fatalf("the start check answered %v only once the publisher was connected again, want it answered while the connection was down", state)
	}
	if state != streamUnknown {
		t.Fatalf("the start check whose read the drop lost = %v, want unknown", state)
	}
	records := log.Records()
	var logged error
	if len(records) == 1 && records[0].Level == slog.LevelWarn {
		records[0].Attrs(func(attr slog.Attr) bool {
			if attr.Key == "error" {
				logged, _ = attr.Value.Any().(error)
			}
			return true
		})
	}
	if !errors.Is(logged, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the start check logged %v, want one WARN whose error is bus.ErrRequestLostWithConnection", records)
	}

	hold.Restore()
	presence := newStreamPresence(state)
	followCtx, stop := context.WithCancel(testwait.Context(t))
	followed := make(chan struct{})
	go func() {
		defer close(followed)
		presence.follow(followCtx, publisher, clock.Real(), slog.New(&logtest.Recorder{}))
	}()
	t.Cleanup(func() {
		stop()
		<-followed
	})
	testwait.Until(t, "the follow to read the stream present once the connection was back", func() (streamState, bool) {
		return presence.state(), presence.state() == streamPresent
	})
}
