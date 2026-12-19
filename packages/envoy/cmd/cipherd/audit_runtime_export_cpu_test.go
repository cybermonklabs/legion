//go:build multiprocess

package main

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// cpuInterval is how often brokerCPU reads each broker's process CPU time.
const cpuInterval = time.Second

// clockTicks is the kernel's USER_HZ, the unit of /proc/<pid>/stat's utime and stime: 100 on
// every Linux the CI runners and the broker image run.
const clockTicks = 100

// brokerCPU samples, once a cpuInterval, the CPU time of each contained broker of a rig: the
// utime and stime of its container's /proc/1/stat, the broker process, which every goroutine of
// it (its exporter's runs and fills and its grant-log pages alike) spends from one 500m quota.
// A timed case's evidence then shows how much of that quota the broker spent beside its run
// times, a measurement rather than an estimate. A read that fails leaves its sample out.
type brokerCPU struct {
	mu      sync.Mutex
	samples map[int][]cpuSample
	cancel  context.CancelFunc
	done    sync.WaitGroup
}

// cpuSample is one reading: when it was read and the process's CPU seconds then.
type cpuSample struct {
	At      time.Time
	Seconds float64
}

// startCPU starts sampling every started broker of r that runs in a container.
func (r *exportRig) startCPU() *brokerCPU {
	ctx, cancel := context.WithCancel(r.ctx)
	c := &brokerCPU{samples: map[int][]cpuSample{}, cancel: cancel}
	for slot, b := range r.brokers {
		if b == nil || b.container == nil {
			continue
		}
		c.done.Add(1)
		go func() {
			defer c.done.Done()
			ticker := time.NewTicker(cpuInterval)
			defer ticker.Stop()
			for {
				out, code, err := containerExec(ctx, b.container.c, b.container.uid, "cat", "/proc/1/stat")
				if seconds, ok := procStatCPU(out); err == nil && code == 0 && ok {
					c.mu.Lock()
					c.samples[slot] = append(c.samples[slot], cpuSample{At: time.Now(), Seconds: seconds})
					c.mu.Unlock()
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	}
	return c
}

// stop ends the sampling and waits for every sampler.
func (c *brokerCPU) stop() {
	c.cancel()
	c.done.Wait()
}

// procStatCPU is the utime plus stime of one /proc/<pid>/stat line, in seconds. Its fields after
// the command, which is in parentheses and may itself hold spaces, start at the state, field 3,
// so utime and stime, fields 14 and 15, are the 12th and 13th after it.
func procStatCPU(line string) (float64, bool) {
	end := strings.LastIndexByte(line, ')')
	if end < 0 {
		return 0, false
	}
	fields := strings.Fields(line[end+1:])
	if len(fields) < 13 {
		return 0, false
	}
	utime, err := strconv.ParseUint(fields[11], 10, 64)
	if err != nil {
		return 0, false
	}
	stime, err := strconv.ParseUint(fields[12], 10, 64)
	if err != nil {
		return 0, false
	}
	return float64(utime+stime) / clockTicks, true
}

// cpuSpan is one broker's CPU over a window: the CPU seconds between its first and last sample
// in the window, the wall seconds between them, the share of one CPU that is, and the highest
// share between two samples next to each other. Samples is how many fell in the window; with
// fewer than two it holds nothing else.
type cpuSpan struct {
	Samples  int     `json:"samples"`
	CPU      float64 `json:"cpu_seconds"`
	Wall     float64 `json:"wall_seconds"`
	Share    float64 `json:"cpu_share"`
	MaxShare float64 `json:"max_interval_cpu_share"`
}

// span is slot's cpuSpan from from to to.
func (c *brokerCPU) span(slot int, from, to time.Time) cpuSpan {
	if c == nil {
		return cpuSpan{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var in []cpuSample
	for _, s := range c.samples[slot] {
		if !s.At.Before(from) && !s.At.After(to) {
			in = append(in, s)
		}
	}
	span := cpuSpan{Samples: len(in)}
	if len(in) < 2 {
		return span
	}
	first, last := in[0], in[len(in)-1]
	span.CPU = last.Seconds - first.Seconds
	span.Wall = last.At.Sub(first.At).Seconds()
	if span.Wall > 0 {
		span.Share = span.CPU / span.Wall
	}
	for i := 1; i < len(in); i++ {
		if wall := in[i].At.Sub(in[i-1].At).Seconds(); wall > 0 {
			span.MaxShare = max(span.MaxShare, (in[i].Seconds-in[i-1].Seconds)/wall)
		}
	}
	return span
}

// A /proc/<pid>/stat line is read past its command, which may hold spaces and parentheses:
// utime and stime are the 14th and 15th fields of the line, in clock ticks.
func TestProcStatCPUReadsUtimeAndStimePastTheCommand(t *testing.T) {
	t.Parallel()
	line := "1 (envoy) broker (x)) S 0 1 1 0 -1 4194560 100 0 0 0 250 50 0 0 20 0 9 0 12 0 0"
	if got, ok := procStatCPU(line); !ok || got != 3 {
		t.Fatalf("procStatCPU(%q) = %v, %v; want 3 s (250 + 50 ticks), true", line, got, ok)
	}
	for _, bad := range []string{"", "1 (envoy S 0", "1 (envoy) S 0 1 1 0 -1 4194560 100 0 0 0"} {
		if _, ok := procStatCPU(bad); ok {
			t.Errorf("procStatCPU(%q) answered a time from a line with no utime and stime", bad)
		}
	}
}
