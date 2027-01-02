package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

type fakeStreamPublisher struct {
	mu        sync.Mutex
	connected bool
	changed   chan struct{}
	read      func(context.Context) (bool, error)
}

func newFakeStreamPublisher(connected bool) *fakeStreamPublisher {
	return &fakeStreamPublisher{connected: connected, changed: make(chan struct{})}
}

func (f *fakeStreamPublisher) Connected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected
}

func (f *fakeStreamPublisher) ConnectionChanged() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.changed
}

func (f *fakeStreamPublisher) changeConnection(connected bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connected = connected
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *fakeStreamPublisher) AwaitConnected(ctx context.Context) bool {
	for ctx.Err() == nil {
		changed := f.ConnectionChanged()
		if f.Connected() {
			return ctx.Err() == nil
		}
		select {
		case <-ctx.Done():
		case <-changed:
		}
	}
	return false
}

func (f *fakeStreamPublisher) StreamExists(ctx context.Context) (bool, error) {
	return f.read(ctx)
}

func TestTheStartCheckDecidesByTheStreamsAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, connection string
		found            bool
		readErr          error
		want             streamState
		level            slog.Level
		message          string
	}{
		{name: "already present", connection: "ready", found: true, want: streamPresent},
		{name: "already missing", connection: "ready", want: streamMissing},
		{name: "late connection with no stream", connection: "late", want: streamMissing},
		{name: "no connection before the bound", connection: "never", want: streamUnknown, level: slog.LevelInfo, message: "NATS did not answer at start"},
		{name: "denied", connection: "ready", readErr: envoybustest.ErrPublishDenied, want: streamUnknown, level: slog.LevelWarn, message: "could not read the NATS stream at start"},
		{name: "timed out", connection: "ready", readErr: context.DeadlineExceeded, want: streamUnknown, level: slog.LevelWarn, message: "could not read the NATS stream at start"},
		{name: "late connection with a silent read", connection: "late", readErr: context.DeadlineExceeded, want: streamUnknown, level: slog.LevelWarn, message: "could not read the NATS stream at start"},
		{name: "JetStream disabled", connection: "ready", readErr: natsgo.ErrJetStreamNotEnabled, want: streamUnknown, level: slog.LevelWarn, message: "could not read the NATS stream at start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			clk := clocktest.New(start)
			publisher := newFakeStreamPublisher(tc.connection == "ready")
			reads := make(chan struct{}, 1)
			publisher.read = func(ctx context.Context) (bool, error) {
				reads <- struct{}{}
				if tc.readErr == context.DeadlineExceeded {
					<-ctx.Done()
					return false, ctx.Err()
				}
				return tc.found, tc.readErr
			}
			log := &logtest.Recorder{}
			type startCheck struct {
				state    streamState
				notFound error
			}
			answer := make(chan startCheck, 1)
			go func() {
				state, notFound := checkStreamAtStart(t.Context(), publisher, clk, slog.New(log))
				answer <- startCheck{state, notFound}
			}()
			if tc.connection != "ready" {
				clk.AwaitArmedAt(t, "the start check", start.Add(5*time.Second))
				if tc.connection == "late" {
					clk.Advance(4 * time.Second)
					publisher.changeConnection(true)
				} else {
					clk.Advance(5 * time.Second)
				}
			}
			if tc.readErr == context.DeadlineExceeded {
				testwait.Receive(t, "the start's stream read", reads)
				clk.AwaitArmedAt(t, "the stream read's end", start.Add(5*time.Second))
				clk.Set(start.Add(5 * time.Second))
			}
			got := testwait.Receive(t, "the start check's decision", answer)
			if got.state != tc.want {
				t.Fatalf("start check = %v, want %v", got.state, tc.want)
			}
			var notFound error
			if tc.want == streamMissing {
				notFound = natsgo.ErrStreamNotFound
			}
			if got.notFound != notFound {
				t.Fatalf("start check's not-found answer = %v, want %v", got.notFound, notFound)
			}
			if tc.connection == "never" && len(reads) != 0 {
				t.Error("sent a stream read without a connection")
			}
			wantStreamLog(t, log, tc.level, tc.message, tc.readErr)
		})
	}
}

func TestStreamPresenceFollowsEachRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		initial, want streamState
		found, stale  bool
		operatorMade  bool
		err           error
		logged        error
		level         slog.Level
		message       string
	}{
		{name: "unknown to present", initial: streamUnknown, want: streamPresent, found: true},
		{name: "present to missing", initial: streamPresent, want: streamMissing, logged: errors.New("ENVOY_NOTIFICATIONS is missing: where the hub has lost it, follow packages/envoy/infra/docs/nats-hub.md#recovery-of-the-hub; on a new hub, the start of its session listener (envoy-nats-listener) makes it, or a run of the topology Job with ENVOY_COPIED_BUCKET_REPAIR=create where that listener makes no store (nats: stream not found)"), level: slog.LevelError, message: "the NATS stream is missing"},
		{name: "present to missing with the variable", initial: streamPresent, want: streamMissing, operatorMade: true, logged: errors.New("ENVOY_NOTIFICATIONS is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: where the hub has lost it, follow packages/envoy/infra/docs/nats-hub.md#recovery-of-the-hub; on a new hub, the start of its session listener (envoy-nats-listener) makes it, or a run of the topology Job with ENVOY_COPIED_BUCKET_REPAIR=create where that listener makes no store (nats: stream not found)"), level: slog.LevelError, message: "the NATS stream is missing"},
		{name: "still missing", initial: streamMissing, want: streamMissing},
		{name: "missing to present", initial: streamMissing, want: streamPresent, found: true, level: slog.LevelInfo, message: "the NATS stream is back"},
		{name: "present to unknown", initial: streamPresent, want: streamUnknown, err: envoybustest.ErrPublishDenied, level: slog.LevelWarn, message: "could not read the NATS stream"},
		{name: "missing to unknown", initial: streamMissing, want: streamUnknown, err: envoybustest.ErrPublishDenied, level: slog.LevelWarn, message: "could not read the NATS stream"},
		{name: "still unknown", initial: streamUnknown, want: streamUnknown, err: envoybustest.ErrPublishDenied},
		{name: "replaced connection", initial: streamMissing, want: streamMissing, found: true, stale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			publisher := newFakeStreamPublisher(true)
			publisher.read = func(context.Context) (bool, error) {
				if tc.stale {
					publisher.changeConnection(true)
				}
				return tc.found, tc.err
			}
			clk := clocktest.New(time.Now())
			presence := newStreamPresence(tc.initial, envoybustest.MissingStore(testnatsstream.NotificationsStream, tc.operatorMade, false, natsgo.ErrStreamNotFound))
			if tc.initial == streamMissing {
				presence.line.Due(clk.Now(), streamFollowEvery)
			}
			log := &logtest.Recorder{}
			presence.followRead(t.Context(), publisher.ConnectionChanged(), publisher, clk, slog.New(log))
			if got := presence.state(); got != tc.want {
				t.Fatalf("followed stream state = %v, want %v", got, tc.want)
			}
			logged := tc.logged
			if logged == nil {
				logged = tc.err
			}
			wantStreamLog(t, log, tc.level, tc.message, logged)
		})
	}
	t.Run("connection events, each period and cancellation", func(t *testing.T) {
		start := time.Now()
		clk := clocktest.New(start)
		publisher := newFakeStreamPublisher(true)
		reads := make(chan time.Time, 4)
		publisher.read = func(context.Context) (bool, error) {
			reads <- clk.Now()
			return true, nil
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		done := make(chan struct{})
		go func() {
			defer close(done)
			newStreamPresence(streamUnknown, nil).follow(ctx, publisher, clk, slog.New(&logtest.Recorder{}))
		}()
		wantReadAt := func(at time.Time) {
			t.Helper()
			if got := testwait.Receive(t, "the next stream read", reads); !got.Equal(at) {
				t.Fatalf("stream read at %v, want %v", got.Sub(start), at.Sub(start))
			}
		}
		wantReadAt(start)
		for i := 1; i <= 2; i++ {
			at := start.Add(time.Duration(i) * 10 * time.Second)
			clk.AwaitArmedAt(t, "the next periodic read", at)
			clk.Advance(10 * time.Second)
			wantReadAt(at)
		}
		publisher.changeConnection(false)
		at := start.Add(40 * time.Second)
		clk.Advance(20 * time.Second)
		if len(reads) != 0 {
			t.Fatal("sent a periodic read while disconnected")
		}
		publisher.changeConnection(true)
		wantReadAt(at)
		stop()
		testwait.Receive(t, "the follow loop to stop", done)
	})
}

func TestDispatchNamesAMissingStreamAgainEachMinute(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		publisher := newFakeStreamPublisher(true)
		publisher.read = func(context.Context) (bool, error) { return false, nil }
		presence := newStreamPresence(streamPresent, envoybustest.MissingStore(testnatsstream.NotificationsStream, true, false, natsgo.ErrStreamNotFound))
		log := &logtest.Recorder{}
		start := time.Now()
		ctx, stop := context.WithTimeout(t.Context(), 2*time.Minute+time.Second)
		defer stop()
		presence.follow(ctx, publisher, clock.Real(), slog.New(log))
		var named []time.Duration
		for _, record := range log.Records() {
			if strings.Contains(record.Message, "the NATS stream is missing") {
				named = append(named, record.Time.Sub(start))
			}
		}
		if want := []time.Duration{0, time.Minute, 2 * time.Minute}; !slices.Equal(named, want) {
			t.Fatalf("a stream missing for two minutes was named at %v, want %v", named, want)
		}
	})
}

func wantStreamLog(t *testing.T, log *logtest.Recorder, level slog.Level, message string, cause error) {
	t.Helper()
	got := log.Records()
	if message == "" {
		if len(got) != 0 {
			t.Fatalf("logged %v, want no log", got)
		}
		return
	}
	if len(got) != 1 || got[0].Level != level || !strings.Contains(got[0].Message, message) {
		t.Fatalf("logged %v, want one %s line with %q", got, level, message)
	}
	var stream string
	var err error
	got[0].Attrs(func(attr slog.Attr) bool {
		switch attr.Key {
		case "stream":
			stream = attr.Value.String()
		case "error":
			err, _ = attr.Value.Any().(error)
		}
		return true
	})
	if (level != slog.LevelInfo || message == "the NATS stream is back") && stream != testnatsstream.NotificationsStream {
		t.Errorf("log stream = %q, want %q", stream, testnatsstream.NotificationsStream)
	}
	if fmt.Sprint(err) != fmt.Sprint(cause) {
		t.Errorf("log error = %v, want %v", err, cause)
	}
}
