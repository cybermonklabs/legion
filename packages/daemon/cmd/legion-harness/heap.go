package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"sync"
	"syscall"
	"time"
)

func init() {
	dir := os.Getenv("LEGION_E2E_PROFILE_DIR")
	if dir == "" {
		return
	}
	runtime.MemProfileRate = 16 << 10
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGUSR2)
	go func() {
		n := 0
		for range sig {
			n++
			runtime.GC()
			runtime.GC()
			base := filepath.Join(dir, fmt.Sprintf("%d-%d", os.Getpid(), n))
			for _, kind := range []string{"heap", "goroutine"} {
				f, err := os.Create(base + "-" + kind + ".txt")
				if err != nil {
					panic(err)
				}
				if err := pprof.Lookup(kind).WriteTo(f, 1); err != nil {
					panic(err)
				}
				if err := f.Close(); err != nil {
					panic(err)
				}
			}
			if err := os.WriteFile(base+".done", nil, 0o600); err != nil {
				panic(err)
			}
		}
	}()
}

func releaseIdleHeap(ctx context.Context, logger *slog.Logger) (activity func(int), stop func()) {
	return heapRelease{quiet: 250 * time.Millisecond, interval: 10 * time.Second, release: debug.FreeOSMemory}.start(ctx, logger)
}

type heapRelease struct {
	quiet, interval time.Duration
	release         func()
}

func (h heapRelease) start(ctx context.Context, logger *slog.Logger) (activity func(int), stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	wake := make(chan struct{}, 1)
	var mu sync.Mutex
	var active int
	var idleSince time.Time
	logger.Info("legion-harness: idle", "idle_since_us", time.Now().UnixMicro())
	go func() {
		defer close(done)
		quiet := time.NewTimer(h.quiet)
		quiet.Stop()
		defer quiet.Stop()
		busy := time.NewTimer(h.interval)
		defer busy.Stop()
		var lastIdle, lastQuiet, lastRelease time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				quiet.Reset(h.quiet)
			case <-busy.C:
				if wait := time.Until(lastRelease.Add(h.interval)); wait > 0 {
					busy.Reset(wait)
					continue
				}
				busy.Reset(h.interval)
				mu.Lock()
				working := active != 0
				mu.Unlock()
				if !working {
					continue
				}
				h.release()
				lastRelease = time.Now()
				logger.Info("legion-harness: released", "at_us", lastRelease.UnixMicro())
			case <-quiet.C:
				mu.Lock()
				if active != 0 || !idleSince.After(lastIdle) || ctx.Err() != nil {
					mu.Unlock()
					continue
				}
				if wait := max(time.Until(idleSince.Add(h.quiet)), time.Until(lastQuiet.Add(h.interval))); wait > 0 {
					mu.Unlock()
					quiet.Reset(wait)
					continue
				}
				h.release()
				now := time.Now()
				lastRelease, lastQuiet, lastIdle = now, now, idleSince
				mu.Unlock()
				logger.Info("legion-harness: idle", "idle_since_us", lastIdle.UnixMicro())
			}
		}
	}()
	return func(delta int) {
		mu.Lock()
		defer mu.Unlock()
		active += delta
		if active == 0 {
			idleSince = time.Now()
			select {
			case wake <- struct{}{}:
			default:
			}
		}
	}, func() { cancel(); <-done }
}
