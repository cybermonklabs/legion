package daemon

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
)

func TestSamplerKeepsTheLastValueWhenAReadFails(t *testing.T) {
	t.Parallel()
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	var logs bytes.Buffer
	s := &seriesSampler{log: slog.New(slog.NewTextHandler(&logs, nil))}
	s.add("intake", time.Second, func(context.Context) error {
		r.SetIntakePending("dispatch", 7)
		r.SetIntakeOldest("dispatch", 3*time.Second)
		return nil
	})
	s.sample(context.Background(), &s.reads[0])
	failed := false
	s.reads[0].read = func(context.Context) error { failed = true; return errors.New("read failed") }
	s.sample(context.Background(), &s.reads[0])
	if !failed {
		t.Fatal("the failing read was not called")
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "read failed") {
		t.Fatalf("sampler did not log the failed read: %s", logs.String())
	}
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), "\n"+`legion_intake_pending{consumer="dispatch",project="TEST"} 7`+"\n") {
		t.Fatal("a failed sampler read changed the last successful value")
	}
	if !strings.Contains(w.Body.String(), "\n"+`legion_intake_oldest_pending_seconds{consumer="dispatch",project="TEST"} 3`+"\n") {
		t.Fatal("a failed sampler read changed the last successful age")
	}
}

type typedSeriesError string

func (e typedSeriesError) Error() string             { return string(e) }
func (e typedSeriesError) SeriesFailureKind() string { return string(e) }

func TestSamplerRateLimitsByReadAndFailureKind(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	s := &seriesSampler{log: slog.New(slog.NewTextHandler(&logs, nil))}
	s.add("first", 0, func(context.Context) error {
		return errors.Join(typedSeriesError("info"), typedSeriesError("oldest"), typedSeriesError("info"))
	})
	s.add("second", 0, func(context.Context) error { return typedSeriesError("info") })
	now := time.Now()
	s.tick(context.Background(), now)
	if count := strings.Count(logs.String(), "level=WARN"); count != 3 {
		t.Fatalf("first tick logged %d warnings, want three: %s", count, logs.String())
	}
	s.tick(context.Background(), now.Add(time.Second))
	if count := strings.Count(logs.String(), "level=WARN"); count != 3 {
		t.Fatalf("repeated failures logged %d warnings, want three: %s", count, logs.String())
	}
}

type wrappedSeriesError struct {
	kind string
	err  error
}

func (e wrappedSeriesError) Error() string             { return e.err.Error() }
func (e wrappedSeriesError) Unwrap() error             { return e.err }
func (e wrappedSeriesError) SeriesFailureKind() string { return e.kind }

func TestSamplerDistinguishesTimeoutFromOtherErrors(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"consumer info", "other"} {
		t.Run(kind, func(t *testing.T) {
			var logs bytes.Buffer
			s := &seriesSampler{log: slog.New(slog.NewTextHandler(&logs, nil))}
			underlying := errors.New("refused")
			read := &seriesRead{name: "intake"}
			first := error(underlying)
			second := error(context.DeadlineExceeded)
			if kind != "other" {
				first = wrappedSeriesError{kind: kind, err: first}
				second = wrappedSeriesError{kind: kind, err: second}
			}
			s.warnRead(read, first, time.Now())
			s.warnRead(read, second, time.Now())
			s.warnRead(read, second, time.Now())
			if count := strings.Count(logs.String(), "level=WARN"); count != 2 {
				t.Fatalf("got %d warnings, want one refusal and one timeout: %s", count, logs.String())
			}
		})
	}
}

func TestLockWaitSamplerRunsOnEveryTick(t *testing.T) {
	t.Parallel()
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	s := &seriesSampler{}
	s.addLockWaits(reg)
	if len(s.reads) != 1 {
		t.Fatalf("registered %d reads, want one", len(s.reads))
	}
	calls := 0
	read := s.reads[0].read
	s.reads[0].read = func(ctx context.Context) error {
		calls++
		return read(ctx)
	}
	start := time.Now()
	for _, offset := range []time.Duration{0, 15*time.Second + time.Nanosecond, 30 * time.Second, 45*time.Second + time.Nanosecond} {
		s.tick(context.Background(), start.Add(offset))
	}
	if calls != 4 {
		t.Fatalf("sample ran on %d ticks, want 4", calls)
	}
}

func TestSamplerSchedulesBoundedReadsAndStops(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan time.Duration, 1)
	exited := make(chan error, 1)
	s := &seriesSampler{}
	s.add("blocked", 15*time.Second, func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok {
			entered <- -1
			return errors.New("no deadline")
		}
		entered <- time.Until(deadline)
		<-ctx.Done()
		exited <- ctx.Err()
		return ctx.Err()
	})
	done := make(chan struct{})
	go func() { s.run(ctx); close(done) }()
	select {
	case remaining := <-entered:
		if remaining <= 4*time.Second || remaining > 5*time.Second {
			t.Errorf("read deadline has %s remaining, want about five seconds", remaining)
		}
	case <-time.After(45 * time.Second):
		t.Fatal("the scheduled read never started")
	}
	select {
	case err := <-exited:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("read ended with %v, want deadline exceeded", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the read was not bounded")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the sampler did not stop")
	}
}
