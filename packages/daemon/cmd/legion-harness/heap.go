package main

import (
	"context"
	"log/slog"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"syscall"
	"time"
)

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
				began := time.Now()
				h.release()
				lastRelease = time.Now()
				var gc debug.GCStats
				debug.ReadGCStats(&gc)
				var pause time.Duration
				if len(gc.Pause) > 0 {
					pause = gc.Pause[0]
				}
				var ru syscall.Rusage
				_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
				cpu := []metrics.Sample{{Name: "/cpu/classes/gc/total:cpu-seconds"}, {Name: "/cpu/classes/scavenge/total:cpu-seconds"}, {Name: "/cpu/classes/gc/mark/idle:cpu-seconds"}, {Name: "/cpu/classes/total:cpu-seconds"}}
				metrics.Read(cpu)
				us := func(i int) int64 { return int64(cpu[i].Value.Float64() * 1e6) }
				logger.Info("legion-harness: released", "took_us", lastRelease.Sub(began).Microseconds(), "pause_us", pause.Microseconds(), "cpu_us", (ru.Utime.Nano()+ru.Stime.Nano())/1000, "gc_cpu_us", us(0), "scav_cpu_us", us(1), "idle_mark_us", us(2), "rt_cpu_us", us(3), "at_us", lastRelease.UnixMicro())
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
