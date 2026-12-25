package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

type stallLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *stallLog) add(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, time.Now().UTC().Format(runTime)+" "+fmt.Sprintf(format, args...))
}

func stallRead(path string, keep ...string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "unreadable:" + err.Error()
	}
	var kept []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if len(keep) == 0 || slices.ContainsFunc(keep, func(k string) bool { return strings.HasPrefix(line, k+" ") || strings.HasPrefix(line, k+":") }) {
			kept = append(kept, strings.Join(strings.Fields(line), " "))
		}
	}
	return strings.Join(kept, "; ")
}

func stallRepeat(ctx context.Context, wait *sync.WaitGroup, interval time.Duration, fn func(time.Time)) {
	wait.Go(func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case due := <-ticker.C:
				fn(due)
			}
		}
	})
}

func startStallDiagnostic() func() {
	ctx, stop := context.WithCancel(context.Background())
	log := &stallLog{}
	var samplers sync.WaitGroup
	dir, err := os.MkdirTemp("", "stall-sampler-")
	if err != nil {
		panic(err)
	}
	file, err := os.Create(filepath.Join(dir, "write-probe"))
	if err != nil {
		panic(err)
	}
	conn, err := pgx.Connect(ctx, os.Getenv("DISPATCH_TEST_DATABASE_URL"))
	if err != nil {
		panic(err)
	}
	log.add("temp %s mounts{%s}", dir, stallRead("/proc/self/mounts"))
	log.add("cpu.max{%s} cpu.weight{%s} io.max{%s}", stallRead("/sys/fs/cgroup/cpu.max"), stallRead("/sys/fs/cgroup/cpu.weight"), stallRead("/sys/fs/cgroup/io.max"))
	stallRepeat(ctx, &samplers, 10*time.Millisecond, func(due time.Time) {
		if late := time.Since(due); late > 25*time.Millisecond {
			log.add("wake late %s", late)
		}
	})
	block := make([]byte, 8192)
	stallRepeat(ctx, &samplers, 50*time.Millisecond, func(time.Time) {
		began := time.Now()
		if _, err := file.Write(block); err != nil {
			log.add("write error %v", err)
		}
		if took := time.Since(began); took > 25*time.Millisecond {
			log.add("write 8KiB took %s", took)
		}
	})
	stallRepeat(ctx, &samplers, 250*time.Millisecond, func(time.Time) {
		log.add("cpu.stat{%s} cpu.pressure{%s} io.pressure{%s} memory.stat{%s} node-cpu{%s} node-io{%s} meminfo{%s}",
			stallRead("/sys/fs/cgroup/cpu.stat", "usage_usec", "nr_periods", "nr_throttled", "throttled_usec"),
			stallRead("/sys/fs/cgroup/cpu.pressure"), stallRead("/sys/fs/cgroup/io.pressure"),
			stallRead("/sys/fs/cgroup/memory.stat", "file_dirty", "file_writeback", "pgscan"),
			stallRead("/proc/pressure/cpu"), stallRead("/proc/pressure/io"), stallRead("/proc/meminfo", "Dirty", "Writeback"))
	})
	stallRepeat(ctx, &samplers, 20*time.Millisecond, func(time.Time) {
		began := time.Now()
		if _, err := conn.Exec(ctx, "select 1", pgx.QueryExecModeSimpleProtocol); err != nil && ctx.Err() == nil {
			log.add("select error %v", err)
		}
		if took := time.Since(began); took > 25*time.Millisecond {
			log.add("select 1 took %s", took)
		}
	})
	return func() {
		stop()
		samplers.Wait()
		_ = file.Close()
		_ = conn.Close(context.Background())
		_ = os.RemoveAll(dir)
		for _, line := range log.lines {
			fmt.Println("STALL " + line)
		}
	}
}
