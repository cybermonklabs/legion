package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type fakeClock struct{ at time.Time }

func testLimiter(perMinute int) (*limiter, *fakeClock, *int) {
	clock := &fakeClock{at: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)}
	waits := 0
	l := newLimiter(perMinute)
	l.now = func() time.Time { return clock.at }
	l.wait = func(ctx context.Context, _ <-chan struct{}) error {
		waits++
		clock.at = clock.at.Add(10 * time.Second)
		return ctx.Err()
	}
	return l, clock, &waits
}

func TestACallThatWouldPassTheMinutesLimitWaitsUntilTheMinuteMovesOn(t *testing.T) {
	l, clock, waits := testLimiter(1000)
	first, err := l.reserve(t.Context(), 600)
	if err != nil {
		t.Fatal(err)
	}
	first(600, true)
	started := clock.at
	second, err := l.reserve(t.Context(), 600)
	if err != nil {
		t.Fatal(err)
	}
	second(600, true)
	if *waits == 0 || clock.at.Sub(started) < time.Minute {
		t.Fatalf("the second call went after %d waits and %s, want it held until the first call's minute ended", *waits, clock.at.Sub(started))
	}
	if highest, calls := l.highestMinute(); highest > 1000 || calls != 2 {
		t.Fatalf("highest minute %d over %d calls, want at most 1000 over 2", highest, calls)
	}
}

func TestWhatACallSpentReplacesItsReservation(t *testing.T) {
	l, _, waits := testLimiter(1000)
	done, err := l.reserve(t.Context(), 900)
	if err != nil {
		t.Fatal(err)
	}
	done(100, true)
	next, err := l.reserve(t.Context(), 800)
	if err != nil {
		t.Fatal(err)
	}
	next(800, true)
	if *waits != 0 {
		t.Fatalf("a call that fits beside what was spent waited %d times", *waits)
	}
	unknown, err := l.reserve(t.Context(), 50)
	if err != nil {
		t.Fatal(err)
	}
	unknown(0, false)
	if _, err := l.reserve(t.Context(), 100); err != nil {
		t.Fatal(err)
	}
	if *waits == 0 {
		t.Fatal("a call whose spend is not known counted nothing, want its reservation counted")
	}
}

func TestTheHighestMinuteIsTheMostAnySixtySecondsSpent(t *testing.T) {
	l, clock, _ := testLimiter(10_000)
	for _, step := range []struct {
		after  time.Duration
		tokens int
	}{{0, 300}, {30 * time.Second, 400}, {40 * time.Second, 500}} {
		clock.at = clock.at.Add(step.after)
		done, err := l.reserve(t.Context(), step.tokens)
		if err != nil {
			t.Fatal(err)
		}
		done(step.tokens, true)
	}
	if highest, _ := l.highestMinute(); highest != 900 {
		t.Fatalf("highest minute %d, want 900 (the second and third calls, 40 s apart)", highest)
	}
}

func TestTheProxyCountsWhatEachAnthropicCallSpent(t *testing.T) {
	var seen *http.Request
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Clone(context.Background())
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":120,\"cache_read_input_tokens\":30,\"output_tokens\":1}}}\n\n"+
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"Hi\"}}\n\n"+
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":50}}\n\n")
	}))
	defer upstream.Close()
	base, _ := url.Parse(upstream.URL)
	l := newLimiter(500_000)
	proxy, err := startChatProxy(base, l, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.close()
	request, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, proxy.endpoint()+"/v1/messages", strings.NewReader(`{"max_tokens":2000,"stream":true}`))
	request.Header.Set("x-api-key", "the-servers-key")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if !strings.Contains(string(body), `"text":"Hi"`) {
		t.Fatalf("the answer passed through as %q", body)
	}
	if seen == nil || seen.URL.Path != "/v1/messages" || seen.Header.Get("x-api-key") != "the-servers-key" {
		t.Fatalf("the upstream saw %+v, want /v1/messages with the server's own key", seen)
	}
	highest, calls := l.highestMinute()
	for deadline := time.Now().Add(5 * time.Second); highest != 200 && time.Now().Before(deadline); highest, calls = l.highestMinute() {
		time.Sleep(10 * time.Millisecond)
	}
	if highest != 200 || calls != 1 {
		t.Fatalf("the limiter counted %d tokens over %d calls, want 200 (120 in, 30 read from cache, 50 out) over 1", highest, calls)
	}
}
