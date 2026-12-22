package daemon

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

const seriesReadBound = 5 * time.Second
const seriesWarningInterval = 10 * time.Minute

type seriesRead struct {
	name        string
	every       time.Duration
	read        func(context.Context) error
	next        time.Time
	lastWarning map[string]time.Time
}

type seriesSampler struct {
	mu    sync.Mutex
	reads []seriesRead
	log   *slog.Logger
}

func (s *seriesSampler) add(name string, every time.Duration, read func(context.Context) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads = append(s.reads, seriesRead{name: name, every: every, read: read})
}

func (s *seriesSampler) addLockWaits(reg *metrics.Registry) {
	s.add("lock waits", 0, func(context.Context) error {
		reg.SampleLockWaits()
		return nil
	})
}

func (s *seriesSampler) sample(ctx context.Context, read *seriesRead) {
	ctx, cancel := context.WithTimeout(pg.ForConcurrentWorker(ctx), seriesReadBound)
	defer cancel()
	if err := read.read(ctx); err != nil {
		s.warnRead(read, err, time.Now())
	}
}

func (s *seriesSampler) warnRead(read *seriesRead, err error, now time.Time) {
	if group, ok := err.(interface{ Unwrap() []error }); ok {
		for _, member := range group.Unwrap() {
			s.warnRead(read, member, now)
		}
		return
	}
	kind := "other"
	var classified interface{ SeriesFailureKind() string }
	if errors.As(err, &classified) {
		kind = classified.SeriesFailureKind()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		kind += " timeout"
	}
	if read.lastWarning == nil {
		read.lastWarning = make(map[string]time.Time)
	}
	last := read.lastWarning[kind]
	if last.IsZero() || now.Sub(last) >= seriesWarningInterval {
		logger := s.log
		if logger == nil {
			logger = slog.Default()
		}
		logger.Warn("daemon series read failed", "kind", read.name, "failure_kind", kind, "error", err)
		read.lastWarning[kind] = now
	}
}

func (s *seriesSampler) run(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.tick(ctx, now)
		}
	}
}

func (s *seriesSampler) tick(ctx context.Context, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.reads {
		read := &s.reads[i]
		if read.next.IsZero() || !now.Before(read.next) {
			read.next = now.Add(read.every)
			s.sample(ctx, read)
		}
	}
}
