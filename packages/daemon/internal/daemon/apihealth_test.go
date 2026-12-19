package daemon

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/apihealth"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type r1ProbeClock struct{ *clocktest.Fake }

func (c r1ProbeClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	return c.Fake.AfterFunc(d, f)
}
func (c r1ProbeClock) At(at time.Time, f func()) supervise.Cancel {
	return c.AfterFunc(at.Sub(c.Now()), f)
}

func TestR1AdvertisedHealthProbe(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body string
		status     int
		want       bool
	}{
		{"project", `{"status":"ok","project":"test"}`, 200, true},
		{"wrong_project", `{"status":"ok","project":"elsewhere"}`, 200, false},
		{"wrong_status", `{"status":"stopped","project":"test"}`, 200, false},
		{"uncoded_gateway", `{"status":"ok","project":"test"}`, 503, false},
		{"invalid_body", `not-json`, 200, false},
		{"extra_body", `{"status":"ok","project":"test"} {}`, 200, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/advertised/healthz" || r.Method != http.MethodGet {
					t.Errorf("probe = %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(row.status)
				io.WriteString(w, row.body)
			}))
			defer peer.Close()
			clock := r1ProbeClock{clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))}
			p := apiHealthProbe{clock: clock, client: peer.Client(), url: peer.URL + "/advertised/healthz", project: "test"}
			if got := p.once(context.Background()); got != row.want {
				t.Fatalf("probe = %t, want %t", got, row.want)
			}
		})
	}
}

func TestR1AdvertisedHealthProbeBodyBound(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"headers", "body"} {
		t.Run(stage, func(t *testing.T) {
			started := make(chan struct{})
			ended := make(chan struct{})
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(ended)
				if stage == "body" {
					io.WriteString(w, `{"status":"ok","project":"test"}`)
					w.(http.Flusher).Flush()
				}
				close(started)
				<-r.Context().Done()
			}))
			defer peer.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			clock := r1ProbeClock{clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))}
			p := apiHealthProbe{clock: clock, client: peer.Client(), url: peer.URL + "/healthz", project: "test"}
			answer := make(chan bool, 1)
			go func() { answer <- p.once(ctx) }()
			testwait.Receive(t, "the advertised probe reaches "+stage, started)
			clock.Advance(5 * time.Second)
			if testwait.Receive(t, "the complete probe is bounded", answer) {
				t.Fatal("an incomplete response succeeded")
			}
			testwait.Receive(t, "the bounded HTTP handler ends", ended)
		})
	}
}

func TestR1AdvertisedHealthProbeLifetime(t *testing.T) {
	t.Parallel()
	clock := r1ProbeClock{clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))}
	var pending atomic.Bool
	requests := make(chan string, 8)
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.Path
		fmt.Fprint(w, `{"status":"ok","project":"test"}`)
	}))
	defer peer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := apiHealthProbe{clock: clock, client: peer.Client(), url: peer.URL + "/healthz", project: "test",
		health: apihealth.New(clock.Now()), pending: pending.Load, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	done := make(chan struct{})
	go func() { defer close(done); p.run(ctx) }()
	clock.Fake.AwaitArmed(t, "the first probe cadence", 1)
	clock.Advance(30 * time.Second)
	clock.Fake.AwaitArmed(t, "no-start probe cadence", 1)
	select {
	case path := <-requests:
		t.Fatalf("probe with no pending registration: %s", path)
	default:
	}
	pending.Store(true)
	clock.Advance(30 * time.Second)
	testwait.Receive(t, "the advertised route is probed while a start waits", requests)
	testwait.Eventually(t, "the first qualified probe completes", func() bool { return len(clock.Armed()) == 1 && clock.Armed()[0].Equal(clock.Now().Add(30*time.Second)) })
	pending.Store(false)
	clock.Advance(30 * time.Second)
	clock.Fake.AwaitArmed(t, "the cadence after registration ends", 1)
	select {
	case path := <-requests:
		t.Fatalf("probe after the final registration ended: %s", path)
	default:
	}
	cancel()
	testwait.Receive(t, "the probe loop stops", done)
	clock.Advance(time.Hour)
	select {
	case path := <-requests:
		t.Fatalf("probe after shutdown: %s", path)
	default:
	}
}

func TestR1AdvertisedHealthProbeHasOneAttemptPerCadence(t *testing.T) {
	t.Parallel()
	clock := r1ProbeClock{clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))}
	started, ended := make(chan int32, 4), make(chan struct{}, 4)
	var active, maximum, attempts atomic.Int32
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := active.Add(1)
		for old := maximum.Load(); current > old && !maximum.CompareAndSwap(old, current); old = maximum.Load() {
		}
		started <- attempts.Add(1)
		<-r.Context().Done()
		active.Add(-1)
		ended <- struct{}{}
	}))
	defer peer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := apiHealthProbe{clock: clock, client: peer.Client(), url: peer.URL + "/healthz", project: "test",
		health: apihealth.New(clock.Now()), pending: func() bool { return true }, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	done := make(chan struct{})
	go func() { defer close(done); p.run(ctx) }()
	clock.AwaitArmed(t, "the first cadence", 1)
	clock.Advance(30 * time.Second)
	if got := testwait.Receive(t, "the first probe attempt", started); got != 1 {
		t.Fatalf("attempt = %d", got)
	}
	clock.Advance(5 * time.Second)
	testwait.Receive(t, "the bounded first HTTP request ends", ended)
	testwait.Eventually(t, "the next probe waits for its cadence rather than retrying", func() bool {
		armed := clock.Armed()
		return len(armed) == 1 && armed[0].Equal(clock.Now().Add(25*time.Second))
	})
	clock.Advance(24 * time.Second)
	if attempts.Load() != 1 {
		t.Fatal("a timed-out probe retried before its next cadence")
	}
	clock.Advance(time.Second)
	if got := testwait.Receive(t, "the second cadence's single request", started); got != 2 {
		t.Fatalf("attempt = %d", got)
	}
	cancel()
	testwait.Receive(t, "the probe loop joins its active request", done)
	testwait.Receive(t, "the last HTTP request ends", ended)
	if maximum.Load() != 1 {
		t.Fatalf("concurrent probe requests = %d", maximum.Load())
	}
}
