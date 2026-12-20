package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Only the server timestamp is advanced: the actual reaper scan, bounded purge request,
// permission refusal and HTTP routes are the listener's own paths on a real NATS server.
type roleMarkerServerTime struct {
	jetstream.JetStream
	now   func() time.Time
	reads atomic.Int32
}

type roleMarkerStreamInfo struct {
	jetstream.Stream
	info *jetstream.StreamInfo
}

func (s roleMarkerStreamInfo) CachedInfo() *jetstream.StreamInfo { return s.info }

func (s *roleMarkerServerTime) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := s.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	info := *stream.CachedInfo()
	info.TimeStamp = s.now()
	s.reads.Add(1)
	return roleMarkerStreamInfo{stream, &info}, nil
}

func TestARolePurgeTheServerRefusesIsLoggedOnceAndTheListenerServesOn(t *testing.T) {
	t.Parallel()
	const purge = "$JS.API.STREAM.PURGE.KV_envoy_roles"
	server, uri := testnats.StartConfig(t, fmt.Sprintf(`trace: true
jetstream {}
authorization { users: [ { user: listener, password: listener, permissions: {
 publish: { allow: [">"], deny: [%q] }, subscribe: { allow: [">"] }
} } ] }
`, purge), []string{"-DV", "-js"}, false)
	client := setupPublishTestClientOn(t, asUser(t, uri, "listener"))
	timers := clocktest.New(time.Now())
	logs := &logtest.Buffer{}
	harness := newListenerDeliveryHarnessWith(t, client, []store.OpenOption{
		store.WithTimerClock(timers), store.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))),
		store.WithRoleClaimWatch(kvwatch.WithStreamProbeInterval(0)),
	})
	t.Cleanup(harness.registry.StopWatch)
	t.Cleanup(harness.sessions.StopWatch)
	roles := registryRoleKV(t, harness.registry)
	if _, err := roles.Put("floor", []byte(`{"holder_session_id":"ses_kept"}`)); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"released_a", "released_b"} {
		if err := roles.Delete(key); err != nil {
			t.Fatal(err)
		}
	}
	if err := harness.sessions.Put("ses_kept", session.SessionEntry{MachineID: "test-machine"}); err != nil {
		t.Fatal(err)
	}
	serverTime := clocktest.New(time.Now().Add(20 * bus.RequestTimeout))
	var streams *roleMarkerServerTime
	swapRegistryRoleHandle(t, harness.registry, func(kv bus.KeyValue) bus.KeyValue {
		streams = &roleMarkerServerTime{JetStream: kv.Streams(), now: serverTime.Now}
		return bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), streams)
	})
	creates := testnats.FollowConsumerCreates(t, client.Conn, "KV_envoy_roles")
	ctx, cancel := context.WithCancel(t.Context())
	done := harness.registry.StartRoleClaimReaper(ctx, func(string) bool { return true }, time.Minute, 0, 0)
	t.Cleanup(func() { cancel(); testwait.Receive(t, "the role reaper and purge batch to end", done) })
	started := timers.Now()
	for pass := range 3 {
		previousRefusal := client.Conn.LastError()
		due := started.Add(time.Duration(pass+1) * time.Minute)
		timers.AwaitArmedAt(t, "the next role reap", due)
		timers.Set(due)
		timers.AwaitArmedAt(t, "the unanswered purge's request bound", due.Add(bus.RequestTimeout))
		testwait.Until(t, "the server's purge refusal", func() (string, bool) {
			trace := server.Log()
			return trace, strings.Count(trace, fmt.Sprintf("Publish Violation - Subject %q", purge)) >= pass+1
		})
		testwait.Until(t, "this purge's permission violation on its connection", func() (error, bool) {
			err := client.Conn.LastError()
			if err == nil || err == previousRefusal {
				return err, false
			}
			refused, ok := bus.RefusedPublishSubject(err)
			return err, ok && refused == purge
		})
		timers.Advance(bus.RequestTimeout)
		testwait.Until(t, "this batch's result line", func() (string, bool) {
			lines := logs.String()
			return lines, strings.Count(lines, `"msg":"role markers collected"`) == pass+1
		})
		var result string
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, `"msg":"role markers collected"`) {
				result = line
			}
		}
		if !strings.Contains(result, "context deadline exceeded") || !strings.Contains(result, "permissions violation") {
			t.Fatalf("the fake-clock bound did not end this purge with its server refusal:\n%s", result)
		}
	}
	cancel()
	testwait.Receive(t, "the role reaper and purge batch to end", done)
	if streams.reads.Load() != 6 {
		t.Fatalf("three passes made %d stream reads, want read 1 and one pre-purge check each", streams.reads.Load())
	}
	if scanned := creates.Take(t); len(scanned) != 3 {
		t.Fatalf("three passes created %d consumers, want one reaper scan each", len(scanned))
	}
	if strings.Count(logs.String(), `"msg":"role marker collection could not purge the bucket"`) != 1 {
		t.Fatal(logs.String())
	}
	if strings.Contains(logs.String(), "permission denied") {
		t.Fatal("an unanswered purge was called proof of denied permission")
	}
	if err := harness.registry.Ping(); err != nil {
		t.Fatal(err)
	}
	state := withRoleClaimDrain(t, &listenerDeps{client: client, registry: harness.registry, sessions: harness.sessions, clock: timers})
	logger := logging.New("test")
	get := httptest.NewRecorder()
	roleGetHandler(state, logger).ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/v1/roles/floor", nil))
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), `"holder":"ses_kept"`) {
		t.Fatalf("role lookup after refusal: %d %s", get.Code, get.Body.String())
	}
	set := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/roles/set", strings.NewReader(`{"session_id":"ses_kept","role":"after-purge"}`))
	request.Header.Set("Content-Type", "application/json")
	roleSetHandler(state, "test-machine", logger).ServeHTTP(set, request)
	if set.Code != http.StatusOK {
		t.Fatalf("role claim after refusal: %d %s", set.Code, set.Body.String())
	}
	for _, key := range []string{"released_a", "released_b"} {
		message, err := client.JS().GetLastMsg("KV_envoy_roles", "$KV.envoy_roles."+key)
		if err != nil || message.Header.Get("KV-Operation") != "DEL" {
			t.Fatalf("refused purge changed %s: %v, %v", key, message, err)
		}
	}
}

// A listener whose NATS user cannot purge the role bucket logs that once (the spec's R4), across
// everything the listener writes: its connection's own lines too, where nats.go reports each
// denied publish as an async error. Each pass after the first sends the purge again, so the
// refusal must add no line after the first pass's. A denied publish of a subject of its own is the
// barrier: nats.go reports a connection's async errors in order and the bus writes their lines in
// order, so once the barrier's line is written, every line of an earlier refusal is too.
func TestARolePurgeRefusalAddsNoLineAfterTheFirstPass(t *testing.T) {
	t.Parallel()
	const purge = "$JS.API.STREAM.PURGE.KV_envoy_roles"
	server, uri := testnats.StartConfig(t, fmt.Sprintf(`trace: true
jetstream {}
authorization { users: [ { user: listener, password: listener, permissions: {
 publish: { allow: [">"], deny: [%q, "tester.barrier.>"] }, subscribe: { allow: [">"] }
} } ] }
`, purge), []string{"-DV", "-js"}, false)
	busLogs := &logtest.Buffer{}
	client := setupPublishTestClientOn(t, asUser(t, uri, "listener"), bus.WithLogger(slog.New(slog.NewJSONHandler(busLogs, nil))))
	timers := clocktest.New(time.Now())
	logs := &logtest.Buffer{}
	harness := newListenerDeliveryHarnessWith(t, client, []store.OpenOption{
		store.WithTimerClock(timers), store.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))),
		store.WithRoleClaimWatch(kvwatch.WithStreamProbeInterval(0)),
	})
	t.Cleanup(harness.registry.StopWatch)
	t.Cleanup(harness.sessions.StopWatch)
	roles := registryRoleKV(t, harness.registry)
	if _, err := roles.Put("floor", []byte(`{"holder_session_id":"ses_kept"}`)); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"released_a", "released_b"} {
		if err := roles.Delete(key); err != nil {
			t.Fatal(err)
		}
	}
	if err := harness.sessions.Put("ses_kept", session.SessionEntry{MachineID: "test-machine"}); err != nil {
		t.Fatal(err)
	}
	serverTime := clocktest.New(time.Now().Add(20 * bus.RequestTimeout))
	swapRegistryRoleHandle(t, harness.registry, func(kv bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), &roleMarkerServerTime{JetStream: kv.Streams(), now: serverTime.Now})
	})
	// refusals counts the lines that report the refused purge: the connection's async error
	// lines naming its subject, and the collector's own line, once every line handed to the
	// connection's writer before the barrier's line is written.
	barriers := 0
	refusals := func() int {
		barriers++
		barrier := fmt.Sprintf("tester.barrier.%d", barriers)
		if err := client.Conn.Publish(barrier, nil); err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the barrier's async error line", func() (string, bool) {
			lines := busLogs.String()
			return lines, strings.Contains(lines, barrier)
		})
		return strings.Count(busLogs.String(), "STREAM.PURGE.KV_envoy_roles") +
			strings.Count(logs.String(), `"msg":"role marker collection could not purge the bucket"`)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := harness.registry.StartRoleClaimReaper(ctx, func(string) bool { return true }, time.Minute, 0, 0)
	t.Cleanup(func() { cancel(); testwait.Receive(t, "the role reaper and purge batch to end", done) })
	started := timers.Now()
	afterFirst := 0
	for pass := range 3 {
		due := started.Add(time.Duration(pass+1) * time.Minute)
		timers.AwaitArmedAt(t, "the next role reap", due)
		timers.Set(due)
		timers.AwaitArmedAt(t, "the unanswered purge's request bound", due.Add(bus.RequestTimeout))
		testwait.Until(t, "the server's purge refusal", func() (string, bool) {
			trace := server.Log()
			return trace, strings.Count(trace, fmt.Sprintf("Publish Violation - Subject %q", purge)) >= pass+1
		})
		timers.Advance(bus.RequestTimeout)
		testwait.Until(t, "this batch's result line", func() (string, bool) {
			lines := logs.String()
			return lines, strings.Count(lines, `"msg":"role markers collected"`) == pass+1
		})
		if pass == 0 {
			if afterFirst = refusals(); afterFirst == 0 {
				t.Fatalf("the first refused purge was logged nowhere:\n%s\n%s", busLogs.String(), logs.String())
			}
		}
	}
	if total := refusals(); total != afterFirst {
		t.Fatalf("the refused purge was logged %d times after the first pass's %d; R4 logs it once.\nconnection lines:\n%s", total, afterFirst, busLogs.String())
	}
}
