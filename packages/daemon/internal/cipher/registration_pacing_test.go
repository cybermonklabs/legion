package cipher

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/roundtrip"
)

const (
	registrationQueued    = "agent-secrets: the pod's session registration is queued"
	registrationWritten   = "agent-secrets: registered the pod to trade under its session"
	registrationRetry     = "agent-secrets: the pod's session registration was not written; writing it again"
	registrationRefused   = "agent-secrets: the pod's session registration cannot be written for this pod; not writing it again"
	registrationCancelled = "agent-secrets: the pod's session registration write was cancelled"
	renewalCancelled      = "agent-secrets: the pod's session registration was cancelled"
)

type registrationFixture struct {
	broker *registrationBroker
	client *Client
	timers *manualTimers
	log    *lockedLog
	r      PodSessionRenewal
}

func newRegistrationFixture(t *testing.T) *registrationFixture {
	t.Helper()
	broker, server := newRegistrationBroker(t, "pod-paced")
	timers := &manualTimers{clock: clocktest.New(outageStart)}
	broker.now = timers.now
	log := &lockedLog{}
	return &registrationFixture{
		broker: broker, timers: timers, log: log,
		client: &Client{
			URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "daemon-token-not-for-logs"),
			Log: slog.New(slog.NewJSONHandler(log, nil)), clock: timers.clock,
		},
		r: PodSessionRenewal{
			PodUID: "pod-paced", Session: "ses_paced", Thumbprint: testThumbprint, Generation: 7,
			After: timers.after, Now: timers.now, Bound: time.Second,
			Token: func(context.Context) (string, error) { return testPodToken, nil },
		},
	}
}

func (f *registrationFixture) keep(t *testing.T, ctx context.Context) (func(), error) {
	t.Helper()
	stop, err := f.client.KeepPodSession(ctx, f.r)
	t.Cleanup(stop)
	return stop, err
}

func registrationRecords(t *testing.T, log *lockedLog) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(log.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("registration log is not JSON: %q: %v", line, err)
		}
		for key, want := range map[string]any{"pod": "pod-paced", "session": "ses_paced", "generation": float64(7)} {
			if record[key] != want {
				t.Errorf("registration line has %s=%v, want %v: %s", key, record[key], want, line)
			}
		}
		if strings.Contains(line, testPodToken) || strings.Contains(line, "daemon-token-not-for-logs") {
			t.Errorf("registration line repeats a token: %s", line)
		}
		records = append(records, record)
	}
	return records
}

type registrationLine struct {
	message string
	write   int
	reason  string
	stage   string
	at      string
}

func assertRegistrationLines(t *testing.T, log *lockedLog, want []registrationLine) {
	t.Helper()
	records := registrationRecords(t, log)
	if len(records) != len(want) {
		t.Fatalf("got %d registration lines, want %d:\n%s", len(records), len(want), log.String())
	}
	for i, expected := range want {
		record := records[i]
		fields := map[string]any{"msg": expected.message}
		if expected.write != 0 {
			fields["write"] = float64(expected.write)
		}
		for key, value := range map[string]string{"reason": expected.reason, "stage": expected.stage, "at": expected.at} {
			if value != "" {
				fields[key] = value
			}
		}
		for key, value := range fields {
			if record[key] != value {
				t.Errorf("line %d has %s=%v, want %v:\n%s", i+1, key, record[key], value, log.String())
			}
		}
		if expected.message == registrationQueued && (record["write_at"] == nil || record["queued_for"] == nil) {
			t.Errorf("queued line lacks its turn or wait: %v", record)
		}
	}
}

func registrationResponse(status int, body io.ReadCloser) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: body}
}

type failedRegistrationBody struct{}

func (failedRegistrationBody) Read([]byte) (int, error) {
	return 0, errors.New("answer body interrupted")
}
func (failedRegistrationBody) Close() error { return nil }

func TestEachRegistrationWriteEndsInOneOutcome(t *testing.T) {
	type outcome struct {
		arrivals, writes, failed int
		taken, ended             bool
		reason, waiting, err     string
	}
	renewal := outcome{arrivals: 1, writes: 1, taken: true, waiting: "renewal"}
	queued := outcome{writes: 1, waiting: "queued"}
	retry := func(arrivals int) outcome {
		return outcome{arrivals: arrivals, writes: 1, failed: 1, waiting: "retry", err: "transient"}
	}
	ended := func(o outcome, reason string) outcome {
		o.ended, o.reason, o.waiting = true, reason, ""
		return o
	}
	stopped := func(arrivals int, err string) outcome {
		return outcome{arrivals: arrivals, writes: 1, ended: true, reason: "stopped", err: err}
	}
	contextEnded := func(arrivals int, err string) outcome {
		return outcome{arrivals: arrivals, writes: 1, ended: true, reason: "context ended", err: err}
	}
	for _, row := range []struct {
		name, initial, event string
		want                 outcome
	}{
		{"01 turn now", "", "", renewal},
		{"01 binding", "binding", "", renewal},
		{"02 turn later", "queued", "", queued},
		{"03 queued turn", "queued", "fire", renewal},
		{"04 queued stop", "queued", "stop", ended(queued, "stopped")},
		{"05 queued context", "queued", "context", ended(queued, "context ended")},
		{"06 late queued timer after stop", "queued", "late stop", ended(queued, "stopped")},
		{"06 late queued timer after context", "queued", "late context", ended(queued, "context ended")},
		{"07 stop token read fails", "stop token", "", stopped(0, "transient")},
		{"07 stop call no answer", "stop transport", "", stopped(1, "transient")},
		{"07 stop call retryable answer", "stop answer", "", stopped(1, "transient")},
		{"07 stop call taken", "stop taken", "", ended(renewal, "stopped")},
		{"07 stop call permanent", "stop permanent", "", stopped(1, "permanent")},
		{"07 stop malformed answer", "stop malformed", "", stopped(1, "transient")},
		{"07 stop empty answer", "stop empty", "", stopped(1, "transient")},
		{"07 stop answer body read fails", "stop body", "", stopped(1, "transient")},
		{"08 context during token", "context token", "", contextEnded(0, "transient")},
		{"08 context before token", "context before", "", contextEnded(0, "")},
		{"10 token failure", "retry", "", retry(0)},
		{"10 call bound", "bound", "", retry(1)},
		{"10 transport failure", "transport", "", retry(1)},
		{"10 retryable answer", "answer", "", retry(1)},
		{"11 permanent answer", "permanent", "", outcome{arrivals: 1, writes: 1, waiting: "retry", err: "permanent"}},
		{"12 context during call", "context transport", "", contextEnded(1, "transient")},
		{"13 renewal timer", "", "fire", outcome{arrivals: 2, writes: 2, taken: true, waiting: "renewal"}},
		{"13 retry timer", "retry", "fire", outcome{writes: 2, arrivals: 1, taken: true, waiting: "renewal", err: "transient"}},
		{"14 renewal stop", "", "stop", ended(renewal, "stopped")},
		{"14 renewal context", "", "context", ended(renewal, "context ended")},
		{"15 retry stop", "retry", "stop", ended(retry(0), "stopped")},
		{"15 retry context", "retry", "context", ended(retry(0), "context ended")},
		{"16 late renewal stop", "", "late stop", ended(renewal, "stopped")},
		{"16 late renewal context", "", "late context", ended(renewal, "context ended")},
		{"16 late retry stop", "retry", "late stop", ended(retry(0), "stopped")},
		{"16 late retry context", "retry", "late context", ended(retry(0), "context ended")},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newRegistrationFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			k := &podSessionKeeper{client: f.client, r: f.r, ctx: ctx}
			takenCalls := 0
			k.r.Taken = func() {
				takenCalls++
				if !k.mu.TryLock() {
					t.Error("Taken ran while the keeper held its lock")
				} else {
					k.mu.Unlock()
				}
			}
			t.Cleanup(func() { k.halt("stopped"); k.flying.Wait() })
			inFlight := func(what string) {
				k.mu.Lock()
				active, ended, waiting := k.active, k.ended, k.waiting
				k.mu.Unlock()
				if !active || ended || waiting != "" {
					t.Errorf("%s: active=%t ended=%t waiting=%q, want the write in flight with no outcome yet", what, active, ended, waiting)
				}
			}
			switch row.initial {
			case "context before":
				cancel()
			case "queued", "binding":
				f.client.registrationLimiter().Reserve(f.timers.now())
				k.r.Binding = row.initial == "binding"
			case "retry", "stop token", "context token":
				reads := 0
				k.r.Token = func(context.Context) (string, error) {
					reads++
					if reads > 1 {
						return testPodToken, nil
					}
					if row.initial == "stop token" {
						k.halt("stopped")
						inFlight("a stop during the token read")
					} else if row.initial == "context token" {
						cancel()
					}
					return "", errors.New("pod token read interrupted")
				}
			}
			calls := 0
			switch row.initial {
			case "stop transport", "stop answer", "stop taken", "stop permanent", "stop malformed", "stop empty", "stop body",
				"context transport", "transport", "answer", "permanent", "bound":
				f.client.HTTP = &http.Client{Transport: roundtrip.Func(func(req *http.Request) (*http.Response, error) {
					calls++
					if strings.HasPrefix(row.initial, "stop ") {
						k.halt("stopped")
						inFlight("a stop during the call")
					}
					switch row.initial {
					case "stop transport", "transport":
						return nil, errors.New("connection interrupted")
					case "context transport":
						cancel()
						return nil, req.Context().Err()
					case "bound":
						f.timers.clock.Advance(f.r.Bound)
						<-req.Context().Done()
						return nil, req.Context().Err()
					case "stop taken":
						return registrationResponse(http.StatusOK, io.NopCloser(strings.NewReader(mustJSON(t, map[string]any{
							"pod_uid": f.r.PodUID, "thumbprint": testThumbprint, "generation": 7, "expires_at": registrationExpiry,
						})))), nil
					case "stop malformed":
						return registrationResponse(http.StatusOK, io.NopCloser(strings.NewReader("{"))), nil
					case "stop empty":
						return registrationResponse(http.StatusOK, io.NopCloser(strings.NewReader(""))), nil
					case "stop body":
						return registrationResponse(http.StatusOK, failedRegistrationBody{}), nil
					case "stop permanent", "permanent":
						return registrationResponse(http.StatusForbidden, io.NopCloser(strings.NewReader(`{"code":"POD_ACCOUNT_NOT_LISTED","error":"not listed"}`))), nil
					default:
						return registrationResponse(http.StatusTooManyRequests, io.NopCloser(strings.NewReader(`{"code":"RATE_LIMITED","error":"try later"}`))), nil
					}
				})}
			}
			token := k.r.Token
			k.r.Token = func(ctx context.Context) (string, error) {
				inFlight("the token read")
				return token(ctx)
			}
			k.mu.Lock()
			run := k.requestLocked()
			k.mu.Unlock()
			class := ""
			if run {
				if err := k.write(); IsPermanent(err) {
					class = "permanent"
				} else if err != nil {
					class = "transient"
				}
			}
			switch row.event {
			case "fire":
				if !f.timers.fire() {
					t.Fatal("the next write was not armed")
				}
			case "stop", "context", "late stop", "late context":
				var late func()
				if strings.HasPrefix(row.event, "late ") {
					f.timers.mu.Lock()
					timer := f.timers.pending[len(f.timers.pending)-1]
					timer.fired = true
					late = timer.f
					f.timers.mu.Unlock()
				}
				if strings.HasSuffix(row.event, "context") {
					cancel()
					if late != nil {
						late()
					} else {
						k.halt("context ended")
					}
				} else {
					k.halt("stopped")
					if late != nil {
						late()
					}
				}
			}
			check := func(when string) {
				t.Helper()
				k.mu.Lock()
				got := outcome{
					arrivals: len(f.broker.received()) + calls, writes: k.writes, failed: k.failed,
					taken: k.taken, ended: k.ended, reason: k.reason, waiting: k.waiting, err: class,
				}
				k.mu.Unlock()
				if got != row.want {
					t.Errorf("%s: outcome %+v, want %+v", when, got, row.want)
				}
				wantTaken, wantArmed := 0, 0
				if row.want.taken {
					wantTaken = 1
				}
				if takenCalls != wantTaken {
					t.Errorf("%s: Taken ran %d times, want %d", when, takenCalls, wantTaken)
				}
				if row.want.waiting != "" {
					wantArmed = 1
				}
				if armed := f.timers.armed(); armed != wantArmed {
					t.Errorf("%s: armed %d timers, want %d", when, armed, wantArmed)
				}
			}
			check("after the row's event")
			if row.want.ended {
				k.halt("stopped")
				k.fire()
				check("after a stop and a timer once it had ended")
			}
		})
	}
}

func TestRegistrationWritesLeaveAtTheLimitersPace(t *testing.T) {
	f := newRegistrationFixture(t)
	for range 10 {
		if _, err := f.keep(t, context.Background()); err != nil {
			t.Fatalf("asking for a registration: %v", err)
		}
	}
	if got := len(f.broker.received()); got != 1 {
		t.Fatalf("%d writes left in the calls, want only the first", got)
	}
	waits := f.timers.scheduled()
	if len(waits) != 10 || waits[0] != RegistrationRenewal {
		t.Fatalf("initial timers are %v, want a renewal and nine queued writes", waits)
	}
	for i := 1; i < 10; i++ {
		if want := time.Duration(i) * 20 * time.Millisecond; waits[i] != want {
			t.Errorf("write %d queued for %s, want %s", i+1, waits[i], want)
		}
		if !f.timers.fire() {
			t.Fatalf("queued write %d was not armed", i+1)
		}
	}
	for i, write := range f.broker.received() {
		if want := outageStart.Add(time.Duration(i) * 20 * time.Millisecond); !write.at.Equal(want) {
			t.Errorf("write %d arrived at %s, want %s", i+1, write.at, want)
		}
	}
}

func TestABindingWriteIsWrittenInTheCallBehindAFullQueue(t *testing.T) {
	f := newRegistrationFixture(t)
	if _, err := f.keep(t, context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if _, err := f.keep(t, context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if !f.timers.fire() {
		t.Fatal("the first queued write was not armed")
	}
	f.timers.clock.Advance(10 * time.Millisecond)
	f.r.Binding = true
	if _, err := f.keep(t, context.Background()); err != nil {
		t.Fatalf("binding write: %v", err)
	}
	if writes := f.broker.received(); len(writes) != 3 || !writes[2].at.Equal(outageStart.Add(30*time.Millisecond)) {
		t.Fatalf("binding write did not reach the broker in the call: %v", writes)
	}
	f.r.Binding = false
	if _, err := f.keep(t, context.Background()); err != nil {
		t.Fatalf("write asked for after the binding: %v", err)
	}
	waits := f.timers.scheduled()
	if got, want := waits[len(waits)-1], 2010*time.Millisecond; got != want {
		t.Fatalf("write asked for after the binding queued for %s, want %s, including the binding's spent turn", got, want)
	}
	for range 100 {
		if !f.timers.fire() {
			t.Fatal("a queued write disappeared")
		}
	}
	writes := f.broker.received()
	if len(writes) != 103 {
		t.Fatalf("got %d arrivals, want 101 paced writes, a binding, and the next write", len(writes))
	}
	for i, write := range writes {
		var elapsed time.Duration
		switch {
		case i < 2:
			elapsed = time.Duration(i) * 20 * time.Millisecond
		case i == 2:
			elapsed = 30 * time.Millisecond
		case i < 102:
			elapsed = time.Duration(i-1) * 20 * time.Millisecond
		default:
			elapsed = 2040 * time.Millisecond
		}
		if want := outageStart.Add(elapsed); !write.at.Equal(want) {
			t.Errorf("arrival %d was at %s, want %s: existing turns must not move for the binding", i+1, write.at, want)
		}
	}
}

func TestAQueuedWriteReadsItsTokenWhenItLeaves(t *testing.T) {
	f := newRegistrationFixture(t)
	f.client.registrationLimiter().Reserve(f.timers.now())
	reads := 0
	token := "token-before-the-turn"
	f.r.Token = func(ctx context.Context) (string, error) {
		reads++
		if armed, want := f.timers.clock.Armed(), f.timers.now().Add(f.r.Bound); !slices.EqualFunc(armed, []time.Time{want}, time.Time.Equal) {
			t.Errorf("the queued write read its token under the bounds %v, want its own bound from its turn, %v", armed, want)
		}
		return token, nil
	}
	if _, err := f.keep(t, context.Background()); err != nil {
		t.Fatalf("queuing the first write answered %v, want nil", err)
	}
	if reads != 0 || len(f.broker.received()) != 0 {
		t.Fatal("a queued write read its token or reached the broker before its turn")
	}
	token = "token-at-the-turn"
	if !f.timers.fire() {
		t.Fatal("the queued write was not armed")
	}
	writes := f.broker.received()
	if reads != 1 || len(writes) != 1 || writes[0].body["pod_token"] != token {
		t.Fatalf("reads=%d, writes=%v, want one write presenting the token read at its turn", reads, writes)
	}
	assertRegistrationLines(t, f.log, []registrationLine{
		{message: registrationQueued, write: 1}, {message: registrationWritten, write: 1},
	})
}

func TestAStopDropsAQueuedWriteAndLogsItCancelled(t *testing.T) {
	f := newRegistrationFixture(t)
	f.client.registrationLimiter().Reserve(f.timers.now())
	reads := 0
	f.r.Token = func(context.Context) (string, error) { reads++; return testPodToken, nil }
	stop, err := f.keep(t, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f.timers.mu.Lock()
	late := f.timers.pending[0].f
	f.timers.mu.Unlock()
	stop()
	stop()
	late()
	if reads != 0 || len(f.broker.received()) != 0 || f.timers.armed() != 0 {
		t.Fatalf("stopped queue: reads=%d, writes=%v, armed=%d", reads, f.broker.received(), f.timers.armed())
	}
	assertRegistrationLines(t, f.log, []registrationLine{
		{message: registrationQueued, write: 1},
		{registrationCancelled, 1, "stopped", "queued", ""},
		{renewalCancelled, 1, "stopped", "queued", "write"},
	})
}

func TestAStopStillWaitsForTheWriteInFlight(t *testing.T) {
	f := newRegistrationFixture(t)
	synctest.Test(t, func(t *testing.T) {
		held, release := make(chan struct{}), make(chan struct{})
		calls := 0
		var interrupted bool
		f.client.HTTP = &http.Client{Transport: roundtrip.Func(func(req *http.Request) (*http.Response, error) {
			calls++
			if calls == 2 {
				close(held)
				<-release
				interrupted = req.Context().Err() != nil
			}
			return registrationResponse(http.StatusOK, io.NopCloser(strings.NewReader(mustJSON(t, map[string]any{
				"pod_uid": f.r.PodUID, "thumbprint": testThumbprint, "generation": 7, "expires_at": registrationExpiry,
			})))), nil
		})}
		first, err := f.client.KeepPodSession(context.Background(), f.r)
		defer first()
		if err != nil {
			t.Fatal(err)
		}
		stop, err := f.client.KeepPodSession(context.Background(), f.r)
		defer stop()
		if err != nil {
			t.Fatal(err)
		}
		behind, err := f.client.KeepPodSession(context.Background(), f.r)
		defer behind()
		if err != nil {
			t.Fatal(err)
		}
		fired := make(chan struct{})
		go func() { f.timers.fire(); close(fired) }()
		<-held
		stopped := make(chan struct{})
		go func() { stop(); close(stopped) }()
		synctest.Wait()
		select {
		case <-stopped:
			t.Error("stop returned before the held write was answered")
		default:
		}
		behind()
		if got := f.timers.armed(); got != 1 {
			t.Errorf("%d timers remain, want only the first registration's renewal", got)
		}
		close(release)
		<-stopped
		<-fired
		assertRegistrationLines(t, f.log, []registrationLine{
			{message: registrationWritten, write: 1},
			{message: registrationQueued, write: 1},
			{message: registrationQueued, write: 1},
			{registrationCancelled, 1, "stopped", "queued", ""},
			{renewalCancelled, 1, "stopped", "queued", "write"},
			{message: registrationWritten, write: 1},
			{renewalCancelled, 1, "stopped", "answered", "write"},
		})
		if interrupted || calls != 2 {
			t.Errorf("interrupted=%t calls=%d, want the held write answered and no queued successor sent", interrupted, calls)
		}
	})
}

func TestARetryWaitsForItsBackoffAndThenForTheLimiter(t *testing.T) {
	f := newRegistrationFixture(t)
	reads := 0
	f.r.Token = func(context.Context) (string, error) {
		reads++
		if reads == 1 {
			return "", errors.New("pod token is not ready")
		}
		return testPodToken, nil
	}
	if _, err := f.keep(t, context.Background()); err == nil {
		t.Fatal("the in-call write's token failure was not returned")
	}
	for range 800 {
		f.client.registrationLimiter().Reserve(f.timers.now())
	}
	if !f.timers.fire() {
		t.Fatal("the retry backoff was not armed")
	}
	if got := f.timers.now(); !got.Equal(outageStart.Add(15 * time.Second)) {
		t.Fatalf("retry asked for at %s, want the 15 s backoff", got)
	}
	if reads != 1 || len(f.broker.received()) != 0 {
		t.Fatal("the retry read its token before the limiter's turn")
	}
	if !f.timers.fire() {
		t.Fatal("the retry's reserved turn was not armed")
	}
	if got, want := f.timers.scheduled(), []time.Duration{15 * time.Second, 1020 * time.Millisecond, RegistrationRenewal}; !slices.Equal(got, want) {
		t.Errorf("timers=%v, want backoff, then limiter, then renewal: %v", got, want)
	}
	writes := f.broker.received()
	if reads != 2 || len(writes) != 1 || !writes[0].at.Equal(outageStart.Add(16020*time.Millisecond)) {
		t.Fatalf("retry reads=%d arrivals=%v, want its write at the one turn it reserved, 16.02 s", reads, writes)
	}
	assertRegistrationLines(t, f.log, []registrationLine{
		{message: registrationRetry, write: 1},
		{message: registrationQueued, write: 2},
		{message: registrationWritten, write: 2},
	})
}

func TestTakenReportsTheFirstSuccessfulWriteExactlyOnce(t *testing.T) {
	for _, row := range []struct {
		name                   string
		binding, queued, retry bool
	}{
		{"in call", false, false, false},
		{"binding in call", true, true, false},
		{"queued", false, true, false},
		{"retry", false, false, true},
		{"binding retry", true, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newRegistrationFixture(t)
			f.r.Binding = row.binding
			f.r.Now = nil
			if row.queued {
				f.client.registrationLimiter().Reserve(f.timers.now())
			}
			onClock, taken, reads := false, 0, 0
			f.r.After = func(d time.Duration, run func()) func() bool {
				return f.timers.after(d, func() {
					onClock = true
					defer func() { onClock = false }()
					run()
				})
			}
			f.r.Taken = func() {
				taken++
				if wantOnClock := row.retry || (row.queued && !row.binding); onClock != wantOnClock {
					t.Errorf("Taken on clock=%t, want %t for the first successful write", onClock, wantOnClock)
				}
			}
			f.r.Token = func(context.Context) (string, error) {
				reads++
				if row.retry && reads == 1 {
					return "", errors.New("pod token not ready")
				}
				return testPodToken, nil
			}
			if _, err := f.keep(t, context.Background()); (err != nil) != row.retry {
				t.Fatalf("first write error=%v, want an error only for a failed in-call write", err)
			}
			wantInCall := 1
			if row.retry || (row.queued && !row.binding) {
				wantInCall = 0
			}
			if taken != wantInCall {
				t.Fatalf("Taken called %d times in KeepPodSession, want %d", taken, wantInCall)
			}
			if row.binding && row.retry {
				for range 1000 {
					f.client.registrationLimiter().Reserve(f.timers.now())
				}
			}
			for range 3 {
				if !f.timers.fire() {
					t.Fatal("the registration stopped before its renewals")
				}
			}
			if row.binding {
				f.timers.clock.Advance(RegistrationRenewal)
				f.client.registrationLimiter().Reserve(f.timers.now())
				before := len(f.broker.received())
				if !f.timers.fire() || len(f.broker.received()) != before {
					t.Fatal("a renewal of a taken binding skipped the limiter")
				}
				if !f.timers.fire() {
					t.Fatal("the binding's renewal was not armed for its reserved turn")
				}
			}
			if taken != 1 {
				t.Errorf("Taken called %d times, want exactly once despite retries and renewals", taken)
			}
		})
	}
}

func TestTheBrokersFinalRefusalIsReportedAndAskedAgain(t *testing.T) {
	const expiry = `{"pod_uid":"pod-paced","session":"ses_paced","thumbprint":"` + testThumbprint + `","generation":7,"expires_at":"2026-11-17T05:00:00Z"}`
	final := enrollAnswer{status: http.StatusForbidden, body: `{"error":"access_denied"}`}
	for name, answers := range map[string][]enrollAnswer{
		"to the first write": {final},
		"to a retry":         {{status: http.StatusServiceUnavailable, body: `{"error":"unavailable"}`}, final},
		"to a renewal":       {{status: http.StatusOK, body: expiry}, final},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRegistrationFixture(t)
			f.broker.answers = answers
			var refused []error
			f.r.Refused = func(err error) { refused = append(refused, err) }
			taken := 0
			f.r.Taken = func() { taken++ }
			_, _ = f.keep(t, context.Background())
			for range answers[1:] {
				if len(refused) != 0 {
					t.Fatalf("refused before the broker's final answer: %v", refused)
				}
				if !f.timers.fire() {
					t.Fatal("no later write was armed")
				}
			}
			if len(refused) != 1 || !IsPermanent(refused[0]) {
				t.Fatalf("Refused heard %v, want the broker's final answer once", refused)
			}
			if !f.timers.fire() {
				t.Fatal("no write is armed after the broker's final answer")
			}
			if taken != 1 || len(refused) != 1 {
				t.Errorf("the broker took the registration %d times after %d refusals, want once after one", taken, len(refused))
			}
		})
	}
}
