package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

const privacyAnswerRefresh = 2 * time.Second
const privacyAnswerLifetime = 30 * time.Second
const privacyAnswerUnknownLogEvery = 30 * time.Second

type missingAnswer string

func (e missingAnswer) Error() string { return string(e) }

func (missingAnswer) Is(target error) bool { return target == bus.ErrAuthorizationAnswerMissing }

var errPrivacyAnswerUnknown error = missingAnswer("the listener cannot read whether a project or person is restricted")

var (
	errPrivacyAnswerExpired       = errors.New("the last privacy answer is at least 30 seconds old on the monotonic or wall clock")
	errPrivacyAnswerInvalid       = errors.New("the privacy answer holds an invalid record")
	errPrivacyAnswerServerWritten = errors.New("the message server wrote the privacy answer record")
	errPrivacyAnswerMissing       = errors.New("the privacy answer is missing after a stored answer was seen")
)

type privacySnapshot struct {
	value   string
	started time.Time
	wall    time.Time
}

type privacyAnswer struct {
	client  *bus.Client
	logger  *logging.Logger
	clock   clock.Clock
	wallNow func() time.Time
	read    func(context.Context, *bus.Client) (bus.LeaderEntry, error)
	view    atomic.Pointer[privacySnapshot]

	stored         atomic.Bool
	lastRestricted atomic.Bool

	mu            sync.Mutex
	held          bool
	failing       bool
	lastErr       error
	reason        string
	unknownLogged time.Time
}

func newPrivacyAnswer(client *bus.Client, logger *logging.Logger) *privacyAnswer {
	return &privacyAnswer{client: client, logger: logger, clock: clock.Real(), read: bus.ReadPrivacyAnswer}
}

func (p *privacyAnswer) times() (time.Time, time.Time) {
	now := p.clock.Now()
	wall := now
	if p.wallNow != nil {
		wall = p.wallNow()
	}
	return now, wall.Round(0)
}

func (p *privacyAnswer) isCurrent(snapshot *privacySnapshot) bool {
	if p == nil || snapshot == nil || p.view.Load() != snapshot {
		return false
	}
	now, wall := p.times()
	if now.Sub(snapshot.started) >= privacyAnswerLifetime || wall.Sub(snapshot.wall) >= privacyAnswerLifetime {
		p.view.CompareAndSwap(snapshot, nil)
		return false
	}
	return true
}

func (p *privacyAnswer) snapshot() *privacySnapshot {
	if p == nil {
		return nil
	}
	for {
		view := p.view.Load()
		if p.isCurrent(view) {
			return view
		}
		if p.view.Load() == view {
			return nil
		}
	}
}

func (p *privacyAnswer) current() string {
	if view := p.snapshot(); view != nil {
		return view.value
	}
	return ""
}

func (p *privacyAnswer) unknown() int64 {
	if p.current() != "" {
		return 0
	}
	return 1
}

func (p *privacyAnswer) everStored() bool { return p != nil && p.stored.Load() }

func (p *privacyAnswer) olderListenersMayRun() bool {
	if view := p.snapshot(); view != nil {
		return view.value != bus.PrivacyAnswerRestricted
	}
	return p == nil || !p.lastRestricted.Load()
}

func (p *privacyAnswer) personRefusal(r *http.Request) *edgeRefusal {
	if caller, broker := brokerCaller(r); p != nil && broker && caller.Person != "" && p.current() == "" {
		return privateProjectsUnknownRefusal()
	}
	return nil
}

func (p *privacyAnswer) refresh(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.reportUnknown()
	started, wall := p.times()
	readCtx, cancel := clock.WithShownTimeout(p.clock, ctx, bus.RequestTimeout)
	entry, err := p.read(readCtx, p.client)
	cancel()
	if err == nil && entry.Kind != bus.LeaderAbsent {
		p.stored.Store(true)
	}
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return
	}
	if err != nil {
		reason := "read_failure"
		switch {
		case errors.Is(err, bus.ErrPublishDenied):
			reason = "refused_read"
		case bus.BucketMissing(err):
			reason = "missing_bucket"
		}
		if reason != "read_failure" {
			p.view.Store(nil)
			p.held = false
		}
		p.failed(reason, err)
		return
	}
	value := ""
	switch entry.Kind {
	case bus.LeaderAbsent:
		if !p.stored.Load() {
			value = bus.PrivacyAnswerOpen
		}
	case bus.LeaderPut:
		if string(entry.Value) == bus.PrivacyAnswerOpen || string(entry.Value) == bus.PrivacyAnswerRestricted {
			value = string(entry.Value)
		}
	}
	if value == "" {
		p.view.Store(nil)
		p.held = false
		switch entry.Kind {
		case bus.LeaderAbsent, bus.LeaderMarker:
			p.failed("missing_after_seen", errPrivacyAnswerMissing)
		case bus.LeaderServerWritten:
			p.failed("server_written_record", errPrivacyAnswerServerWritten)
		default:
			p.failed("invalid_record", errPrivacyAnswerInvalid)
		}
		return
	}
	p.recordRead(&privacySnapshot{value: value, started: started, wall: wall})
}

func (p *privacyAnswer) failed(reason string, err error) {
	p.lastErr, p.reason = err, reason
	if !p.failing {
		p.logger.Warn("listener could not read the privacy answer",
			slog.String("bucket", bus.PrivacyAnswerBucket), slog.String("reason", reason),
			slog.Duration("stale_after", privacyAnswerLifetime), slog.String("error", err.Error()))
	}
	p.failing = true
}

func (p *privacyAnswer) reportUnknown() {
	if p.current() != "" {
		p.unknownLogged = time.Time{}
		return
	}
	now := p.clock.Now()
	if !p.unknownLogged.IsZero() && now.Sub(p.unknownLogged) < privacyAnswerUnknownLogEvery {
		return
	}
	p.unknownLogged = now
	reason, cause := p.reason, "no read has answered yet"
	if p.lastErr != nil {
		cause = p.lastErr.Error()
	}
	readError := ""
	if p.held {
		reason, cause = "age_expired", errPrivacyAnswerExpired.Error()
		if p.lastErr != nil {
			readError = p.lastErr.Error()
		}
	}
	p.logger.Warn("listener holds no privacy answer it may act on",
		slog.String("bucket", bus.PrivacyAnswerBucket), slog.String("reason", reason),
		slog.String("effect", "requests that need the privacy answer are answered 503 private_projects_unknown or authorization_answer_missing, and Dispatch frames wait; envoy_privacy_answer_unknown reads 1"),
		slog.String("error", cause), slog.String("read_error", readError))
}

func (p *privacyAnswer) recordRead(view *privacySnapshot) {
	recovering := p.failing || !p.unknownLogged.IsZero()
	p.held = true
	p.lastRestricted.Store(view.value == bus.PrivacyAnswerRestricted)
	p.view.Store(view)
	if !p.isCurrent(view) {
		return
	}
	p.lastErr, p.reason, p.failing = nil, "", false
	if recovering {
		p.logger.Info("listener reads the privacy answer again", slog.String("bucket", bus.PrivacyAnswerBucket))
	}
}

func (p *privacyAnswer) run(ctx context.Context) {
	ticker := clock.NewTicker(p.clock, privacyAnswerRefresh, false)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C():
			ticker.Took()
			p.refresh(ctx)
			ticker.Next()
		}
	}
}

func (p *privacyAnswer) start() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.run(ctx)
	}()
	p.client.AddDrainHook(func(ctx context.Context) {
		cancel()
		select {
		case <-done:
		case <-ctx.Done():
		}
	})
}
