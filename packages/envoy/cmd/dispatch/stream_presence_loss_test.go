package main

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestAStreamReadLostWithItsConnectionLeavesPresenceUnknownAndIsReadAgain(t *testing.T) {
	t.Parallel()
	_, server := testnats.Start(t)
	hold := testnats.StartReplyHold(t, server)
	t.Cleanup(hold.Restore)
	publisher := connectDispatchPublisher(t, server, hold.URL(), envoybustest.WithStreamSubjectsRefresh(time.Hour))
	held := hold.Hold("$JS.API.STREAM.INFO." + testnatsstream.NotificationsStream)
	log := &logtest.Recorder{}
	answer := make(chan streamState, 1)
	go func() {
		state, _ := checkStreamAtStart(testwait.Context(t), publisher, clocktest.New(time.Now()), slog.New(log))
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
	if !errors.Is(logged, envoybustest.ErrRequestLostWithConnection) {
		t.Fatalf("the start check logged %v, want one WARN whose error is bus.ErrRequestLostWithConnection", records)
	}

	hold.Restore()
	presence := newStreamPresence(state, nil)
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

func TestAStreamReadTheFollowLostWithItsConnectionIsReadAgainOnTheNewConnection(t *testing.T) {
	t.Parallel()
	_, server := testnats.Start(t)
	hold := testnats.StartReplyHold(t, server)
	t.Cleanup(hold.Restore)
	publisher := connectDispatchPublisher(t, server, hold.URL(), envoybustest.WithStreamSubjectsRefresh(time.Hour))
	held := hold.Hold("$JS.API.STREAM.INFO." + testnatsstream.NotificationsStream)
	presence := newStreamPresence(streamUnknown, nil)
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
	testwait.Until(t, "the follow to read the stream present once the connection was back, its period's clock standing still", func() (streamState, bool) {
		return presence.state(), presence.state() == streamPresent
	})
}
