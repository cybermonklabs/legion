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

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
)

// These are the keeper's log messages, pinned verbatim because the boot-recovery driver and its
// evidence read them.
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
	log    *logtest.Buffer
	r      PodSessionRenewal
}

func newRegistrationFixture(t *testing.T) *registrationFixture {
	t.Helper()
	broker, server := newRegistrationBroker(t, "pod-paced")
	timers := &manualTimers{clock: clocktest.New(outageStart)}
	broker.now = timers.now
	log := &logtest.Buffer{}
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

func registrationRecords(t *testing.T, log *logtest.Buffer) []map[string]any {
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

func assertRegistrationLines(t *testing.T, log *logtest.Buffer, want []registrationLine) {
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

type registrationTransport func(*http.Request) (*http.Response, error)

func (f registrationTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func registrationResponse(status int, body io.ReadCloser) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: body}
}

type failedRegistrationBody struct{}

func (failedRegistrationBody) Read([]byte) (int, error) {
	return 0, errors.New("answer body interrupted")
}
func (failedRegistrationBody) Close() error { return nil }

// Each row drives the keeper's real request, timer and halt paths. Calling halt at a token or
// transport barrier fixes the race's winner without making a wall-clock sleep decide it.
func TestEachRegistrationWriteEndsInOneOutcomeLine(t *testing.T) {
	queued := registrationLine{message: registrationQueued, write: 1}
	written := registrationLine{message: registrationWritten, write: 1}
	retry := registrationLine{message: registrationRetry, write: 1}
	cancelled := func(reason, stage string) []registrationLine {
		return []registrationLine{
			{registrationCancelled, 1, reason, stage, ""},
			{renewalCancelled, 1, reason, stage, "write"},
		}
	}
	for _, row := range []struct {
		name, initial, event string
		want                 []registrationLine
		waiting              string
		ended                bool
	}{
		{"01 turn now", "", "", []registrationLine{written}, "renewal", false},
		{"01 binding", "binding", "", []registrationLine{written}, "renewal", false},
		{"02 turn later", "queued", "", []registrationLine{queued}, "queued", false},
		{"03 queued turn", "queued", "fire", []registrationLine{queued, written}, "renewal", false},
		{"04 queued stop", "queued", "stop", append([]registrationLine{queued}, cancelled("stopped", "queued")...), "", true},
		{"05 queued context", "queued", "context", append([]registrationLine{queued}, cancelled("context ended", "queued")...), "", true},
		{"06 late queued timer after stop", "queued", "late stop", append([]registrationLine{queued}, cancelled("stopped", "queued")...), "", true},
		{"06 late queued timer after context", "queued", "late context", append([]registrationLine{queued}, cancelled("context ended", "queued")...), "", true},
		{"07 stop token read fails", "stop token", "", cancelled("stopped", "pod token"), "", true},
		{"07 stop call no answer", "stop transport", "", cancelled("stopped", "call"), "", true},
		{"07 stop call retryable answer", "stop answer", "", cancelled("stopped", "answered"), "", true},
		{"07 stop call taken", "stop taken", "", append([]registrationLine{written}, registrationLine{renewalCancelled, 1, "stopped", "answered", "write"}), "", true},
		{"07 stop call permanent", "stop permanent", "", []registrationLine{{message: registrationRefused, write: 1}, {renewalCancelled, 1, "stopped", "answered", "write"}}, "", true},
		{"07 stop malformed answer", "stop malformed", "", cancelled("stopped", "answered"), "", true},
		{"07 stop empty answer", "stop empty", "", cancelled("stopped", "answered"), "", true},
		{"07 stop answer body read fails", "stop body", "", cancelled("stopped", "answered"), "", true},
		{"08 context during token", "context token", "", cancelled("context ended", "pod token"), "", true},
		{"08 context before token", "context before", "", cancelled("context ended", "pod token"), "", true},
		{"09 taken answer", "", "", []registrationLine{written}, "renewal", false},
		{"10 token failure", "retry", "", []registrationLine{retry}, "retry", false},
		{"10 call bound", "bound", "", []registrationLine{retry}, "retry", false},
		{"10 transport failure", "transport", "", []registrationLine{retry}, "retry", false},
		{"10 retryable answer", "answer", "", []registrationLine{retry}, "retry", false},
		{"11 permanent answer", "permanent", "", []registrationLine{{message: registrationRefused, write: 1}}, "", true},
		{"12 context during call", "context transport", "", cancelled("context ended", "call"), "", true},
		{"13 renewal timer", "", "fire", []registrationLine{written, {message: registrationWritten, write: 2}}, "renewal", false},
		{"13 retry timer", "retry", "fire", []registrationLine{retry, {message: registrationWritten, write: 2}}, "renewal", false},
		{"14 renewal stop", "", "stop", []registrationLine{written, {message: renewalCancelled, reason: "stopped", at: "renewal"}}, "", true},
		{"14 renewal context", "", "context", []registrationLine{written, {message: renewalCancelled, reason: "context ended", at: "renewal"}}, "", true},
		{"15 retry stop", "retry", "stop", []registrationLine{retry, {message: renewalCancelled, reason: "stopped", at: "retry"}}, "", true},
		{"15 retry context", "retry", "context", []registrationLine{retry, {message: renewalCancelled, reason: "context ended", at: "retry"}}, "", true},
		{"16 late renewal stop", "", "late stop", []registrationLine{written, {message: renewalCancelled, reason: "stopped", at: "renewal"}}, "", true},
		{"16 late renewal context", "", "late context", []registrationLine{written, {message: renewalCancelled, reason: "context ended", at: "renewal"}}, "", true},
		{"16 late retry stop", "retry", "late stop", []registrationLine{retry, {message: renewalCancelled, reason: "stopped", at: "retry"}}, "", true},
		{"16 late retry context", "retry", "late context", []registrationLine{retry, {message: renewalCancelled, reason: "context ended", at: "retry"}}, "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newRegistrationFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			k := &podSessionKeeper{client: f.client, r: f.r, ctx: ctx}
			k.r.Taken = func() {
				if !k.mu.TryLock() {
					t.Error("Taken ran while the keeper held its lock")
				} else {
					k.mu.Unlock()
				}
			}
			t.Cleanup(func() { k.halt("stopped"); k.flying.Wait() })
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
						if got := registrationRecords(t, f.log); len(got) != 0 {
							t.Errorf("stop logged before the token read ended: %v", got)
						}
					} else if row.initial == "context token" {
						cancel()
					}
					return "", errors.New("pod token read interrupted")
				}
			}
			switch row.initial {
			case "stop transport", "stop answer", "stop taken", "stop permanent", "stop malformed", "stop empty", "stop body",
				"context transport", "transport", "answer", "permanent", "bound":
				f.client.HTTP = &http.Client{Transport: registrationTransport(func(req *http.Request) (*http.Response, error) {
					if strings.HasPrefix(row.initial, "stop ") {
						k.halt("stopped")
						if got := registrationRecords(t, f.log); len(got) != 0 {
							t.Errorf("stop logged before the call ended: %v", got)
						}
					}
					switch row.initial {
					case "stop transport", "transport":
						return nil, errors.New("connection interrupted")
					case "context transport":
						cancel()
						return nil, req.Context().Err()
					case "bound":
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
				for _, record := range registrationRecords(t, f.log) {
					if record["write"] == float64(k.writes) && record["msg"] != registrationQueued {
						t.Errorf("write %d had an outcome before its token read: %v", k.writes, record)
					}
				}
				return token(ctx)
			}
			k.mu.Lock()
			run := k.requestLocked()
			k.mu.Unlock()
			if run {
				_ = k.write()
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
					// Let the timer, rather than a context AfterFunc, observe ctx's end.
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
			assertRegistrationLines(t, f.log, row.want)
			k.mu.Lock()
			waiting, ended := k.waiting, k.ended
			k.mu.Unlock()
			if waiting != row.waiting || ended != row.ended {
				t.Errorf("next state waiting=%q ended=%t, want %q and %t", waiting, ended, row.waiting, row.ended)
			}
			wantArmed := 0
			if row.waiting != "" {
				wantArmed = 1
			}
			if got := f.timers.armed(); got != wantArmed {
				t.Errorf("armed %d timers, want %d", got, wantArmed)
			}
			if row.ended {
				k.halt("stopped")
				k.fire()
				assertRegistrationLines(t, f.log, row.want)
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
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) <= 0 {
			t.Error("the queued write spent its bound before reading the token")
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
	// The transport is held directly, so synctest can prove stop is blocked on the write,
	// without waiting on a socket or letting a wall-clock sleep decide the race.
	synctest.Test(t, func(t *testing.T) {
		held, release := make(chan struct{}), make(chan struct{})
		calls := 0
		var interrupted bool
		f.client.HTTP = &http.Client{Transport: registrationTransport(func(req *http.Request) (*http.Response, error) {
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

func TestAWriteQueuedPastAMinuteIsLoggedAtWarn(t *testing.T) {
	f := newRegistrationFixture(t)
	f.client.registrationLimiter().Reserve(f.timers.now())
	for range 3100 {
		if _, err := f.keep(t, context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	records := registrationRecords(t, f.log)
	if len(records) != 3100 || len(f.broker.received()) != 0 {
		t.Fatalf("got %d queued lines and %d broker arrivals, want 3100 and none", len(records), len(f.broker.received()))
	}
	for _, row := range []struct {
		index int
		level string
		wait  time.Duration
	}{
		{2999, "INFO", time.Minute},
		{3000, "WARN", time.Minute + 20*time.Millisecond},
		{3099, "WARN", 62 * time.Second},
	} {
		record := records[row.index]
		if record["msg"] != registrationQueued || record["level"] != row.level || record["queued_for"] != row.wait.String() || record["write_at"] != outageStart.Add(row.wait).Format(time.RFC3339Nano) {
			t.Errorf("queued write %d: %v, want %s for %s at its reserved turn", row.index+1, record, row.level, row.wait)
		}
	}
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
	// Existing reservations outlast this write's first backoff.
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
			// Nil Now must use the client's clock, which is the same clock After moves.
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
				// Once taken, even a binding registration's renewals wait their turn.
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
