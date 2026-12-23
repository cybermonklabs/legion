package main

import (
	"context"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"
)

// releaseIdleHeap returns the heap's idle pages to the operating system (debug.FreeOSMemory, a
// full collection and then the release), so a process's resident memory follows the work it holds
// rather than the most it ever held. activity counts local work: session loops, tool commands and
// their followers after Run returns, and a standalone gateway's connections.
//
// A release follows 250 ms after that work goes quiet, at most one each 10 s; a trailing timer
// coalesces adjacent turns and remembers a quiet spell that came before the next release was
// allowed. Work that never goes quiet, a driver that always holds some turn or a gateway a client
// stays connected to, also gets a release every 10 s while it lasts: the runtime keeps the heap
// that the turns which ended meanwhile left, and without it the process would hold the most it
// ever held for as long as it works.
func releaseIdleHeap(ctx context.Context, logger *slog.Logger) (activity func(int), stop func()) {
	return heapRelease{quiet: 250 * time.Millisecond, interval: 10 * time.Second, release: debug.FreeOSMemory}.start(ctx, logger)
}

// heapRelease is releaseIdleHeap's schedule: quiet after local work ends, interval between two
// releases of one kind and between a release and the next one while work continues.
type heapRelease struct {
	quiet, interval time.Duration
	release         func()
}

// start logs "legion-harness: idle" with idle_since_us when it starts and after each release that
// follows a quiet spell, and "legion-harness: released" with at_us after each release while work
// continues.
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
