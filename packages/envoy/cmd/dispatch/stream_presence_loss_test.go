package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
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

//nolint:paralleltest // HoldStalledWrite inspects every goroutine's stack to identify the stalled transport write.
func TestFollowStreamPresenceReturnsItsBodyBeforeJoiningCanceledTransport(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	publisher := connectDispatchPublisher(t, url, hold.URL())
	conn := publisher.Connection()
	withheld := hold.Withhold("$JS.API.STREAM.INFO."+testnatsstream.NotificationsStream, "")
	ctx, cancel := context.WithCancel(t.Context())
	state := &startupState{ctx: ctx, cancel: cancel}
	release := func() {}
	t.Cleanup(func() {
		release()
		withheld.Release()
		cancel()
		testwait.Returns(t, "the stream presence body to return at cleanup", state.publisherProducers.Close)
	})

	parent := goroutinetest.ID()
	state.followStreamPresence(publisher, newStreamPresence(streamPresent, nil), clocktest.New(time.Now()), slog.New(&logtest.Recorder{}))
	testwait.Receive(t, "the proxy to withhold the follow's stream read", withheld.Held())
	body := testwait.Until(t, "the actual follow to run on its publisher producer", func() (uint64, bool) {
		for _, id := range goroutinetest.Running("(*streamPresence).follow(") {
			trace, live := goroutinetest.Trace(id)
			if live && strings.Contains(trace, ".(*startupState).followStreamPresence.func1(") &&
				strings.Contains(trace, "/duty.(*Work).launch") && strings.Contains(trace, fmt.Sprintf(" in goroutine %d\n", parent)) {
				return id, true
			}
		}
		return 0, false
	})
	readOfFollow := func(id uint64) bool {
		reading := false
		for id != body {
			trace, live := goroutinetest.Trace(id)
			creator, parent, created := createdBy(trace)
			if !live || !created {
				return false
			}
			reading = reading || strings.Contains(creator, "/bus.(*Client).streamReadWatch")
			id = parent
		}
		return reading
	}
	child := testwait.Until(t, "the follow's StreamInfo request child to wait for its withheld reply", func() (uint64, bool) {
		for _, id := range goroutinetest.Running("(*Conn).requestWithContext(") {
			trace, live := goroutinetest.Trace(id)
			header, _, _ := strings.Cut(trace, "\n")
			if live && strings.Contains(header, "[select") && readOfFollow(id) {
				return id, true
			}
		}
		return 0, false
	})

	release = hold.HoldStalledWrite(t, conn)
	if t.Failed() {
		return
	}
	cancel()
	testwait.Until(t, "the canceled StreamInfo child to wait for the connection lock behind the held writer", func() (string, bool) {
		trace, live := goroutinetest.Trace(child)
		return trace, live && childWaitsForLock(trace)
	})
	testwait.Eventually(t, "the actual presence producing body to return while its lower request waits", func() bool {
		return !goroutinetest.Live(body)
	})
	testwait.Returns(t, "publisherProducers.Close after the actual presence body returned", state.publisherProducers.Close)
	testnats.RequireLockHeld(t, conn)

	closeIt, releaseCaptured, joinTransport := publisher.CaptureClose()
	ids, joined := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(joined)
		ids <- goroutinetest.ID()
		joinTransport()
	}()
	t.Cleanup(func() {
		release()
		withheld.Release()
		releaseCaptured()
		closeIt()
		testwait.Receive(t, "the captured connection's transport join to return at cleanup", joined)
	})
	joiner := testwait.Receive(t, "the captured connection's transport join to start", ids)
	testwait.Until(t, "the captured connection's transport owner to keep the actual StreamInfo child", func() (string, bool) {
		select {
		case <-joined:
			trace, _ := goroutinetest.Trace(child)
			t.Fatalf("the captured connection's transport join returned while StreamInfo still waited behind the writer:\n%s", trace)
		default:
		}
		trace, live := goroutinetest.Trace(joiner)
		header, _, _ := strings.Cut(trace, "\n")
		parked := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		return trace, live && parked && strings.Contains(trace, ".(*transportTails).join(")
	})
	if trace, live := goroutinetest.Trace(child); !live || !childWaitsForLock(trace) {
		t.Fatalf("the retained StreamInfo child left the connection lock before captured release:\n%s", trace)
	}
	testnats.RequireLockHeld(t, conn)
	exit := &publisherExit{clk: clock.Real(), client: publisher}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		exit.closeCaptured()
	}()
	if _, done := testwait.Within(finished, 4*time.Second); !done {
		trace, _ := goroutinetest.Trace(child)
		t.Fatalf("the captured publisher Close did not release and join within 4s while the writer stayed frozen:\n%s", trace)
	}
	testwait.Receive(t, "the captured connection's transport join after captured release", joined)
	if goroutinetest.Live(child) {
		t.Fatal("the captured Close returned before its retained StreamInfo child returned")
	}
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
