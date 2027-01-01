package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

const (
	listenersRecordSubject = "$KV." + native.PresenceBucket + "." + native.ListenersKey

	recordWrittenLine    = `"msg":"listeners' record written`
	recordNotWrittenLine = `"msg":"listeners' record not written`
	recordRefusedLine    = `"msg":"listeners' record refused`
)

// timedPresence answers for the presence bucket on a hub without JetStream and stores by a fake clock. A
// real server stores by its own clock, so there a break of 90 seconds takes 90 seconds.
type timedPresence struct {
	url   string
	conn  *natsgo.Conn
	clock *clocktest.Fake

	mu       sync.Mutex
	value    []byte
	storedAt time.Time
	revision uint64
}

func startTimedPresence(t *testing.T) *timedPresence {
	t.Helper()
	_, url := testnats.StartConfig(t, "", nil, true)
	conn, err := testnats.ConnectSeed(t, url, "")
	if err != nil {
		t.Fatalf("connect the store: %v", err)
	}
	t.Cleanup(conn.Close)
	s := &timedPresence{url: url, conn: conn, clock: clocktest.New(time.Now().Truncate(time.Second))}
	for subject, answer := range map[string]func(*natsgo.Msg) []byte{
		"$JS.API.STREAM.MSG.GET.KV_" + native.PresenceBucket: s.last,
		listenersRecordSubject:                               s.store,
	} {
		if _, err := conn.Subscribe(subject, func(msg *natsgo.Msg) { _ = msg.Respond(answer(msg)) }); err != nil {
			t.Fatalf("answer on %s: %v", subject, err)
		}
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *timedPresence) last(*natsgo.Msg) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revision == 0 {
		return []byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)
	}
	answer, _ := json.Marshal(map[string]any{"message": map[string]any{
		"subject": listenersRecordSubject, "seq": s.revision, "data": s.value, "time": s.storedAt,
	}})
	return answer
}

func (s *timedPresence) store(write *natsgo.Msg) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if expected, err := strconv.ParseUint(write.Header.Get(natsgo.ExpectedLastSubjSeqHdr), 10, 64); err != nil || expected != s.revision {
		return fmt.Appendf(nil, `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: %d"}}`, s.revision)
	}
	s.value, s.storedAt, s.revision = write.Data, s.clock.Now(), s.revision+1
	return fmt.Appendf(nil, `{"stream":"KV_%s","seq":%d}`, native.PresenceBucket, s.revision)
}

func (s *timedPresence) record(t *testing.T) presence.ServiceRecord {
	t.Helper()
	js, err := jetstream.New(s.conn)
	if err != nil {
		t.Fatal(err)
	}
	record, err := presence.ReadServiceRecord(testnats.Context(t), js, native.ListenersKey)
	if err != nil {
		t.Fatalf("read the listeners' record: %v", err)
	}
	return record
}

func (s *timedPresence) requirePrevious(t *testing.T, last presence.ServiceRecord) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := native.DecodeReadServiceRecord(s.value)
	if err != nil || !raw.Previous.Equal(last.StoredAt) {
		t.Fatalf("the first record after the stop is %s (%v), want one that rests on the last one, of %s", s.value, err, last.StoredAt)
	}
}

type timedListener struct {
	client *bus.Client
	logs   *logtest.Buffer
	stop   func()
}

func (s *timedPresence) listener(t *testing.T, url string) *timedListener {
	t.Helper()
	client, err := bus.Connect([]string{url}, bustest.Answered(t, bus.WithPromptReconnect())...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	ctx, cancel := context.WithCancel(context.Background())
	logs := &logtest.Buffer{}
	done := startListenersRecord(ctx, config.Service{}, client, s.clock, logging.NewWithWriter("test-machine", logs))
	stop := func() {
		cancel()
		testwait.Receive(t, "the listener to stop writing the record", done)
	}
	t.Cleanup(stop)
	return &timedListener{client: client, logs: logs, stop: stop}
}

func (s *timedPresence) run(t *testing.T, listeners int, lasts time.Duration) {
	t.Helper()
	for end := s.clock.Now().Add(lasts); ; s.clock.Advance(listenersRecordEvery) {
		s.clock.AwaitArmedCountAt(t, "the next write of each listener", s.clock.Now().Add(listenersRecordEvery), listeners)
		if !s.clock.Now().Before(end) {
			return
		}
	}
}

func (s *timedPresence) requireRunningSince(t *testing.T, what string, since time.Time) {
	t.Helper()
	if record := s.record(t); !record.Since.Equal(since) || !record.StoredAt.Equal(s.clock.Now()) {
		t.Fatalf("%s: the record says %+v at %s, want one of now that counts from %s", what, record, s.clock.Now(), since)
	}
}

func TestTheListenersOfAStackShareOneRecordThatShowsWhenAllStopped(t *testing.T) {
	t.Parallel()
	s := startTimedPresence(t)
	since := s.clock.Now()
	first, second := s.listener(t, s.url), s.listener(t, s.url)
	s.run(t, 2, 2*time.Minute)
	s.requireRunningSince(t, "two listeners with no session", since)
	first.stop()
	s.run(t, 1, 2*time.Minute)
	s.requireRunningSince(t, "one of the two stopped for two minutes", since)
	second.stop()

	for _, stop := range []struct {
		lasts  time.Duration
		breaks bool
	}{{90 * time.Second, false}, {91 * time.Second, true}} {
		last := s.record(t)
		s.clock.Advance(stop.lasts)
		if stop.breaks {
			since = s.clock.Now()
		}
		first := s.listener(t, s.url)
		s.run(t, 1, 0)
		s.requirePrevious(t, last)
		second := s.listener(t, s.url)
		s.run(t, 2, time.Minute)
		s.requireRunningSince(t, fmt.Sprintf("a minute after both were stopped for %s", stop.lasts), since)
		first.stop()
		second.stop()
	}
}

func TestAListenerCutOffTheHubWritesNoRecordAndShowsTheBreakOnceItIsBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		cut  func(t *testing.T, proxy *testnats.Proxy, l *timedListener)
	}{
		{"the connection breaks", func(t *testing.T, proxy *testnats.Proxy, l *timedListener) {
			proxy.Cut()
			testwait.Eventually(t, "the listener to lose its connection", func() bool { return !l.client.Connected() })
		}},
		{"the connection goes silent", func(_ *testing.T, proxy *testnats.Proxy, _ *timedListener) { proxy.Freeze() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := startTimedPresence(t)
			proxy := testnats.StartProxy(t, s.url)
			l := s.listener(t, proxy.URL())
			s.run(t, 1, time.Minute)
			last := s.record(t)

			row.cut(t, proxy, l)
			back := s.clock.Now().Add(6 * time.Minute)
			for s.clock.Now().Before(back) {
				s.clock.Set(s.clock.AwaitArmed(t, "the listener's next try, or the end of this one", 1)[0])
			}
			if got := s.record(t); got.Revision != last.Revision {
				t.Fatalf("while the listener was cut off the record went from %+v to %+v", last, got)
			}
			if lines := logLines(l.logs.String(), recordNotWrittenLine); len(lines) != 1 {
				t.Fatalf("six minutes of failed tries logged %q, want one line", lines)
			}

			proxy.Restore()
			testwait.Eventually(t, "the listener to have its connection again", l.client.Connected)
			for s.record(t).Revision == last.Revision {
				s.clock.AwaitArmedWhere(t, "the end of the listener's try", func(armed []time.Time) bool {
					return slices.ContainsFunc(armed, func(at time.Time) bool {
						rest := at.Sub(s.clock.Now())
						return rest == listenersRecordAgain || rest == listenersRecordEvery
					})
				})
				s.clock.Advance(listenersRecordAgain)
			}
			if got := s.record(t); got.StoredAt.Before(back) || !got.Since.Equal(got.StoredAt) {
				t.Fatalf("the record after the cut is %+v, want one that counts from its own stored time, %s or later", got, back)
			}
			s.requirePrevious(t, last)
			testwait.Eventually(t, "the listener to say that it writes the record again", func() bool {
				return len(logLines(l.logs.String(), recordWrittenLine)) == 2
			})
		})
	}
}

func TestAListenerThatServesNoSessionWritesNoRecordOfTheListeners(t *testing.T) {
	t.Parallel()
	s := startTimedPresence(t)
	client, err := bus.Connect([]string{s.url}, bustest.Answered(t)...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	for setting, cfg := range map[string]config.Service{
		bus.NoSessionConsumerGrantEnvVar: {NoSessionConsumerGrant: true},
		bus.ListenerRoleEnvVar:           {HostListener: true},
	} {
		t.Run(setting, func(t *testing.T) {
			logs := &logtest.Buffer{}
			done := startListenersRecord(t.Context(), cfg, client, s.clock, logging.NewWithWriter("test-machine", logs))
			testwait.Eventually(t, "the listener to write the record or to leave it", func() bool {
				select {
				case <-done:
					return true
				default:
					return s.record(t).Revision != 0
				}
			})
			if record := s.record(t); record.Revision != 0 {
				t.Fatalf("the listener wrote %+v", record)
			}
			if lines := logLines(logs.String(), recordNotWrittenLine); len(lines) != 1 || !strings.Contains(lines[0], setting) {
				t.Fatalf("the listener logged %q, want one line that names %s", lines, setting)
			}
		})
	}
}

func TestAListenerWritesTheRecordFromTheSignInThatGrantsItAndIsReadyAllTheTime(t *testing.T) {
	t.Parallel()
	hub := startPassHub(t, passListener, passUngranted)
	hub.earlier.Store(true)
	kv := testnats.CreateKeyValueOn(t, hub.Admin(t), &natsgo.KeyValueConfig{Bucket: native.PresenceBucket})
	readService, err := kv.Put(native.ReadServiceKey, []byte("the read service's own record"))
	if err != nil {
		t.Fatal(err)
	}
	client, err := bus.Connect([]string{hub.URL()}, bustest.Answered(t, bus.WithEnvironment(hub.environment(t, passListener)), bus.WithPromptReconnect())...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	conn, clk, logs := client.Connection(), clocktest.New(time.Now()), &logtest.Buffer{}
	startListenersRecord(t.Context(), config.Service{}, client, clk, logging.NewWithWriter("test-machine", logs))

	rests := func(what string) {
		t.Helper()
		clk.AwaitArmedAt(t, what, clk.Now().Add(listenersRecordEvery))
	}
	var seen error
	refuses := func(when string) {
		t.Helper()
		seen = testwait.Until(t, "NATS to refuse the write "+when, func() (error, bool) {
			last := conn.LastError()
			return last, last != seen && errors.Is(last, natsgo.ErrPermissionViolation) && strings.Contains(last.Error(), `Publish to "`+listenersRecordSubject+`"`)
		})
		clk.Advance(bus.RequestTimeout)
		rests("the listener to know of the refusal " + when)
		if refused, ready := logLines(logs.String(), recordRefusedLine), readyOf(t, client); len(refused) != 1 || ready != passServing {
			t.Fatalf("%s the listener logged %q and answers /readyz with %+v, want one line and %+v", when, refused, ready, passServing)
		}
	}
	signsInAgain := func() {
		t.Helper()
		before := conn.Stats().Reconnects
		if err := conn.ForceReconnect(); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the listener to sign in again", func() bool { return conn.IsConnected() && conn.Stats().Reconnects > before })
	}

	refuses("on the first sign-in")
	for range 4 {
		clk.Advance(listenersRecordEvery)
		rests("the listener to leave the record until it signs in again")
	}
	if last := conn.LastError(); last != seen {
		t.Fatalf("the listener asked again on the sign-in that NATS had refused: %v", last)
	}
	signsInAgain()
	clk.Advance(listenersRecordEvery)
	refuses("on the second sign-in")

	hub.earlier.Store(false)
	signsInAgain()
	clk.Advance(listenersRecordEvery)
	rests("the listener to write the record on the sign-in that grants it")
	entry, err := kv.Get(native.ListenersKey)
	if err != nil {
		t.Fatalf("read the record that a listener with no session wrote: %v", err)
	}
	if _, err := native.DecodeReadServiceRecord(entry.Value()); err != nil {
		t.Fatalf("the record %s does not decode: %v", entry.Value(), err)
	}
	if lines, ready := logLines(logs.String(), recordWrittenLine), readyOf(t, client); len(lines) != 1 || ready != passServing {
		t.Fatalf("the listener logged %q and answers /readyz with %+v, want one line and %+v", lines, ready, passServing)
	}
	if entry, err := kv.Get(native.ReadServiceKey); err != nil || entry.Revision() != readService {
		t.Fatalf("the read service's record is %+v (%v), want the one of revision %d", entry, err, readService)
	}
}
