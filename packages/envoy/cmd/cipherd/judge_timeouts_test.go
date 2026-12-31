package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// logTestTimeout prints the -test.timeout this test binary got. The entry16 startup-aggregate
// controls require the line: it shows that their mutant run ends at the timeout they set.
func logTestTimeout(t *testing.T) {
	t.Helper()
	t.Logf("test.timeout=%s", flag.Lookup("test.timeout").Value)
}

type judgeRoundTrip func(*http.Request) (*http.Response, error)

func (f judgeRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type judgeRecordingClock struct {
	clock.Clock
	mu       sync.Mutex
	spans    []time.Duration
	contexts []context.Context
}

func (c *judgeRecordingClock) WithTimeout(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	bounded, cancel := c.Clock.WithTimeout(ctx, bound)
	c.mu.Lock()
	c.spans = append(c.spans, bound)
	c.contexts = append(c.contexts, bounded)
	c.mu.Unlock()
	return bounded, cancel
}

func (c *judgeRecordingClock) recorded() ([]time.Duration, []context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.spans), slices.Clone(c.contexts)
}

type judgePendingBody struct {
	ctx     context.Context
	reading chan struct{}
	once    sync.Once
	closed  atomic.Bool
}

func (b *judgePendingBody) Read([]byte) (int, error) {
	b.once.Do(func() { close(b.reading) })
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *judgePendingBody) Close() error { b.closed.Store(true); return nil }

func TestJudgeHTTPKeepsNilProductionAndArmedBodyLifetimes(t *testing.T) {
	t.Parallel()
	base := judgeRoundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("not called") })
	for _, transport := range []http.RoundTripper{nil, base} {
		client := judgeHTTP(transport, nil)
		if client.Timeout != 10*time.Second || (client.Transport == nil) != (transport == nil) || client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
			t.Fatalf("nil production client changed: %+v", client)
		}
	}
	for _, end := range []string{"clock", "parent", "close", "transport error"} {
		t.Run(end, func(t *testing.T) {
			fake := clocktest.Held()
			timers := &judgeRecordingClock{Clock: fake}
			body := &judgePendingBody{reading: make(chan struct{})}
			failed := errors.New("Dispatch unavailable")
			transport := judgeRoundTrip(func(r *http.Request) (*http.Response, error) {
				body.ctx = r.Context()
				if end == "transport error" {
					return nil, failed
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: body, Request: r}, nil
			})
			client := judgeHTTP(transport, timers)
			if client.Timeout != 0 {
				t.Fatal("armed client kept a wall timeout")
			}
			parent, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			req, err := http.NewRequestWithContext(parent, http.MethodGet, "https://dispatch.example/api/v1/issues/EX-42", nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := client.Do(req)
			if end == "transport error" {
				if !errors.Is(err, failed) || body.ctx.Err() == nil || len(fake.Armed()) != 0 {
					t.Fatalf("error=%v context=%v timers=%v", err, body.ctx.Err(), fake.Armed())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if body.ctx.Err() != nil || len(fake.Armed()) != 1 {
				t.Fatal("HTTP arm ended at headers")
			}
			spans, _ := timers.recorded()
			if !slices.Equal(spans, []time.Duration{10 * time.Second}) {
				t.Fatalf("requested %v; want 10s", spans)
			}
			if end != "close" {
				done := make(chan error, 1)
				go func() { _, err := io.ReadAll(response.Body); done <- err }()
				testwait.Receive(t, "the pending HTTP body", body.reading)
				if end == "parent" {
					cancel()
				} else {
					fake.Advance(10 * time.Second)
				}
				if err := testwait.Receive(t, "the HTTP body cancellation", done); err == nil {
					t.Fatal("body read ignored cancellation")
				}
			}
			if err := response.Body.Close(); err != nil {
				t.Fatal(err)
			}
			if !body.closed.Load() || body.ctx.Err() == nil || len(fake.Armed()) != 0 {
				t.Fatalf("body closed=%t context=%v timers=%v", body.closed.Load(), body.ctx.Err(), fake.Armed())
			}
		})
	}
}

func TestTheColdJudgeTradeUsesBothHTTPArmsAndTheSenderClock(t *testing.T) {
	t.Parallel()
	fake := clocktest.Held()
	timers := &judgeRecordingClock{Clock: fake}
	projection := filepath.Join(t.TempDir(), "projection")
	if err := os.WriteFile(projection, []byte("projected-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	entered := make(chan context.Context, 1)
	exchange := judgeRoundTrip(func(r *http.Request) (*http.Response, error) {
		_ = r.Body.Close()
		entered <- r.Context()
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	dispatch, err := judgeDispatch(config.JudgeDispatchSettings{JudgeDispatchURL: "https://dispatch.example", JudgeDispatchExchangeTokenFile: projection}, "https://broker.example", exchange, timers)
	if err != nil {
		t.Fatal(err)
	}
	parent, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := dispatch.reader.Issue(parent, "EX-42"); done <- err }()
	ctx := testwait.Receive(t, "the cold local token exchange", entered)
	spans, _ := timers.recorded()
	if !slices.Equal(spans, []time.Duration{10 * time.Second, 30 * time.Second, 10 * time.Second}) {
		t.Fatalf("cold trade requested %v; want outer 10s, sender 30s, exchange 10s", spans)
	}
	cancel()
	if err := testwait.Receive(t, "the cold read's cancellation", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("read = %v", err)
	}
	if ctx.Err() == nil || len(fake.Armed()) != 0 {
		t.Fatalf("exchange context=%v timers=%v", ctx.Err(), fake.Armed())
	}
}

func TestStartupAndAccessUseTheSameClockAndRequestedBounds(t *testing.T) {
	t.Parallel()
	fake := clocktest.Held()
	timers := &judgeRecordingClock{Clock: fake}
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer access-token" {
			t.Error("access read lost its own credential")
		}
		if strings.HasSuffix(r.URL.Path, "/membership") {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"UNAUTHORIZED"}`)
	}))
	defer server.Close()
	access := filepath.Join(t.TempDir(), "access-token")
	if err := os.WriteFile(access, []byte("access-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatch, err := judgeDispatch(config.JudgeDispatchSettings{}, "", nil, timers)
	if err != nil {
		t.Fatal(err)
	}
	check := config.JudgeDispatchCheck{Issue: "EX-42", Ask: "0ca0c519-0940-43a0-8d2d-ea8e99a2a34a"}
	checkJudgeDispatchAtStart(testwait.Context(t), dispatch, check, server.URL, access)
	spans, contexts := timers.recorded()
	if !slices.Equal(spans, []time.Duration{80 * time.Second, 10 * time.Second, 10 * time.Second, 10 * time.Second, 10 * time.Second}) || calls.Load() != 4 {
		t.Fatalf("requested=%v access calls=%d; want aggregate 80s and four 10s reads", spans, calls.Load())
	}
	for _, ctx := range contexts {
		if ctx.Err() == nil {
			t.Fatal("startup or access arm leaked")
		}
	}
	if len(fake.Armed()) != 0 {
		t.Fatalf("timers leaked: %v", fake.Armed())
	}
}

func TestStartupAggregateBoundsTheJudgePhaseAndHonorsEarlierParents(t *testing.T) {
	t.Parallel()
	logTestTimeout(t)
	for _, parentFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "aggregate", true: "earlier parent"}[parentFirst], func(t *testing.T) {
			fake := clocktest.Held()
			timers := &judgeRecordingClock{Clock: fake}
			entered := make(chan context.Context, 2)
			dispatch, err := judgeDispatch(config.JudgeDispatchSettings{JudgeDispatchURL: "https://dispatch.example"}, "https://broker.example", localJudgeExchange{handler: http.NewServeMux()}, timers)
			if err != nil {
				t.Fatal(err)
			}
			dispatch.reader.HTTP = &http.Client{Transport: judgeRoundTrip(func(r *http.Request) (*http.Response, error) {
				entered <- r.Context()
				<-r.Context().Done()
				return nil, r.Context().Err()
			})}
			parent := testwait.Context(t)
			if parentFirst {
				var cancel context.CancelFunc
				parent, cancel = fake.WithTimeout(parent, 3*time.Second)
				defer cancel()
			}
			missing := filepath.Join(t.TempDir(), "missing")
			done := make(chan struct{})
			go func() {
				defer close(done)
				checkJudgeDispatchAtStart(parent, dispatch, config.JudgeDispatchCheck{Issue: "EX-42", Ask: "0ca0c519-0940-43a0-8d2d-ea8e99a2a34a"}, "https://dispatch.example", missing)
			}()
			ctx := testwait.Receive(t, "the startup read", entered)
			span := 80 * time.Second
			if parentFirst {
				span = 3 * time.Second
			}
			fake.Advance(span)
			testwait.Receive(t, "the startup aggregate", done)
			if !parentFirst && parent.Err() != nil {
				t.Fatalf("the startup aggregate returned after its test parent ended: %v; want completion from the aggregate clock, not parent/give-up cancellation", parent.Err())
			}
			if ctx.Err() == nil || len(fake.Armed()) != 0 {
				t.Fatalf("context=%v timers=%v", ctx.Err(), fake.Armed())
			}
		})
	}
}

func TestNilStartupKeepsItsEightySecondContext(t *testing.T) {
	t.Parallel()
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := time.Now()
	var deadline time.Time
	dispatch, err := judgeDispatch(config.JudgeDispatchSettings{JudgeDispatchURL: "https://dispatch.example"}, "https://broker.example", localJudgeExchange{handler: http.NewServeMux()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dispatch.reader.HTTP = &http.Client{Transport: judgeRoundTrip(func(r *http.Request) (*http.Response, error) {
		deadline, _ = r.Context().Deadline()
		return nil, errors.New("no Dispatch answer")
	})}
	checkJudgeDispatchAtStart(parent, dispatch, config.JudgeDispatchCheck{Issue: "EX-42", Ask: "0ca0c519-0940-43a0-8d2d-ea8e99a2a34a"}, "", filepath.Join(t.TempDir(), "missing"))
	if deadline.IsZero() || deadline.Before(started.Add(80*time.Second)) || deadline.After(time.Now().Add(80*time.Second)) {
		t.Fatalf("nil aggregate deadline=%s; want its 80s production context", deadline)
	}
}

func TestAccessAccountReadsRunWithNoGiveUpSet(t *testing.T) {
	t.Parallel()
	const ask = "0ca0c519-0940-43a0-8d2d-ea8e99a2a34a"
	access := filepath.Join(t.TempDir(), "access-token")
	if err := os.WriteFile(access, []byte("access-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		"GET /api/v1/issues/EX-42":                     1,
		"GET /api/v1/issues/EX-42/artifacts/spec/text": 1,
		"GET /api/v1/asks/" + ask:                      1,
		"GET /api/v1/projects/EX/membership":           1,
	}
	ctx := testwait.Context(t)
	testwait.Until(t, "one startup check to ask Dispatch once for each access-account read", func() (map[string]int, bool) {
		var mu sync.Mutex
		asked := map[string]int{}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer access-token" {
				mu.Lock()
				asked[r.Method+" "+r.URL.Path]++
				mu.Unlock()
			}
			if strings.HasSuffix(r.URL.Path, "/membership") {
				_, _ = io.WriteString(w, `{}`)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"UNAUTHORIZED"}`)
		}))
		defer server.Close()
		checkJudgeDispatchAtStart(ctx, &judgeDispatchClient{}, config.JudgeDispatchCheck{Issue: "EX-42", Ask: ask}, server.URL, access)
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(asked), maps.Equal(asked, want)
	})
}

func TestAccessBodyRemainsArmedUntilItIsReadAndClosed(t *testing.T) {
	t.Parallel()
	fake := clocktest.Held()
	body := &judgePendingBody{reading: make(chan struct{})}
	client := judgeHTTP(judgeRoundTrip(func(r *http.Request) (*http.Response, error) {
		body.ctx = r.Context()
		return &http.Response{StatusCode: http.StatusUnauthorized, Header: make(http.Header), Body: body, Request: r}, nil
	}), fake)
	done := make(chan struct{})
	go func() {
		defer close(done)
		judgeAccessAccountStatus(testwait.Context(t), client, "https://dispatch.example/api/v1/issues/EX-42", "access-token")
	}()
	testwait.Receive(t, "the access-account body read", body.reading)
	if body.ctx.Err() != nil || len(fake.Armed()) != 1 {
		t.Fatal("access read released at headers")
	}
	fake.Advance(10 * time.Second)
	testwait.Receive(t, "the access-account read", done)
	if !body.closed.Load() || len(fake.Armed()) != 0 {
		t.Fatal("access read leaked its body or arm")
	}
}

func TestArmedJudgeHTTPRefusesRedirectsAndReleasesTheBody(t *testing.T) {
	t.Parallel()
	fake := clocktest.Held()
	body := &judgePendingBody{reading: make(chan struct{})}
	calls := 0
	client := judgeHTTP(judgeRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		body.ctx = r.Context()
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://elsewhere.example/credential"}}, Body: body, Request: r}, nil
	}), fake)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "https://dispatch.example/api/v1/issues/EX-42", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil || response == nil || response.StatusCode != http.StatusFound || calls != 1 {
		t.Fatalf("redirect response=%v error=%v calls=%d; want the original response without following it", response, err, calls)
	}
	if body.ctx.Err() != nil {
		t.Fatal("redirect response released before its body was closed")
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if !body.closed.Load() || len(fake.Armed()) != 0 {
		t.Fatal("redirect response leaked its body or timer")
	}
}

type judgeAggregateClock struct {
	clock.Clock
}

func (c judgeAggregateClock) WithTimeout(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	if bound == 80*time.Second {
		return c.Clock.WithTimeout(ctx, bound)
	}
	return context.WithCancel(ctx)
}

func TestTheStartupAggregateStillOwnsTheAccessAccountPhase(t *testing.T) {
	t.Parallel()
	logTestTimeout(t)
	fake := clocktest.Held()
	entered := make(chan struct{}, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.(http.Flusher).Flush()
		entered <- struct{}{}
		<-r.Context().Done()
	}))
	defer server.Close()
	access := filepath.Join(t.TempDir(), "access-token")
	if err := os.WriteFile(access, []byte("access-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	parent, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	dispatch, err := judgeDispatch(config.JudgeDispatchSettings{}, "", nil, judgeAggregateClock{Clock: fake})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		checkJudgeDispatchAtStart(parent, dispatch, config.JudgeDispatchCheck{Issue: "EX-42", Ask: "0ca0c519-0940-43a0-8d2d-ea8e99a2a34a"}, server.URL, access)
	}()
	testwait.Receive(t, "the access-account phase's held response body", entered)
	fake.Advance(80 * time.Second)
	testwait.Receive(t, "the aggregate to cancel its access-account phase", done)
	if parent.Err() != nil {
		t.Fatalf("the aggregate to cancel its access-account phase returned after its test parent ended: %v; want completion from the aggregate clock, not parent/give-up cancellation", parent.Err())
	}
	if len(fake.Armed()) != 0 {
		t.Fatalf("startup aggregate leaked its timer: %v", fake.Armed())
	}
}
