package daemon

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const seriesReadBound = 5 * time.Second
const seriesWarningInterval = 10 * time.Minute

type seriesRead struct {
	name        string
	every       time.Duration
	read        func(context.Context) error
	next        time.Time
	lastWarning time.Time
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
	ctx, cancel := context.WithTimeout(store.ForConcurrentWorker(ctx), seriesReadBound)
	defer cancel()
	if err := read.read(ctx); err != nil {
		now := time.Now()
		if read.lastWarning.IsZero() || now.Sub(read.lastWarning) >= seriesWarningInterval {
			logger := s.log
			if logger == nil {
				logger = slog.Default()
			}
			logger.Warn("daemon series read failed", "kind", read.name, "error", err)
			read.lastWarning = now
		}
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
