package main

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

type leaseFailure struct {
	mu      sync.Mutex
	since   time.Time
	reason  string
	alarmed time.Time
}

func (f *leaseFailure) record(now time.Time, action string, err error, logger *logging.Logger, key, instance string) {
	f.mu.Lock()
	first := f.since.IsZero()
	if first {
		f.since = now
	}
	f.reason = fmt.Sprintf("listener %s: %s lease %s: %v", instance, action, key, err)
	waited := now.Sub(f.since)
	alarm := waited >= listenerDurableTakeoverAlarmAfter && (f.alarmed.IsZero() || now.Sub(f.alarmed) >= durableTakeoverAlarmEvery)
	if alarm {
		f.alarmed = now
	}
	reason := f.reason
	f.mu.Unlock()
	if first {
		logger.Warn("listener lease state unavailable", slog.String("lease", key), slog.String("action", action), slog.String("error", err.Error()))
	}
	if alarm {
		logger.Error(durableTakeoverAlarmLine, slog.String("lease", key), slog.String("reason", reason), slog.Int64("waited_ms", waited.Milliseconds()))
	}
}

func (f *leaseFailure) clear(logger *logging.Logger, key string) {
	f.mu.Lock()
	failed := !f.since.IsZero()
	f.since, f.reason, f.alarmed = time.Time{}, "", time.Time{}
	f.mu.Unlock()
	if failed {
		logger.Info("listener lease state available again", slog.String("lease", key))
	}
}

func (f *leaseFailure) status(now time.Time) (time.Duration, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.since.IsZero() {
		return 0, ""
	}
	return now.Sub(f.since), f.reason
}
