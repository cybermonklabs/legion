package hook

import (
	"bufio"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const timingRuns = 200

const timingBoundMs = 800

func cgroupCPUs() int {
	raw, err := os.ReadFile("/sys/fs/cgroup/cpu.max")
	if err != nil {
		return runtime.NumCPU()
	}
	quota, period, ok := strings.Cut(strings.TrimSpace(string(raw)), " ")
	if !ok || quota == "max" {
		return runtime.NumCPU()
	}
	q, err1 := strconv.ParseFloat(quota, 64)
	p, err2 := strconv.ParseFloat(period, 64)
	if err1 != nil || err2 != nil || p == 0 {
		return runtime.NumCPU()
	}
	return int(math.Max(1, math.Ceil(q/p)))
}

func loadCPUs(ctx context.Context, n int) *sync.WaitGroup {
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			x := 0
			for ctx.Err() == nil {
				for j := range 1_000_000 {
					x += j
				}
			}
			_ = x
		}()
	}
	return &wg
}

// TestHookStartTiming runs each scenario marked timing 200 times while every CPU of the container's
// quota runs a busy loop, reads each run's start-to-exit time from the hook's own log line, and
// fails a hook whose 99th percentile passes 800 ms.
func TestHookStartTiming(t *testing.T) {
	if testing.Short() {
		t.Skip("the timing row runs 200 hooks per scenario")
	}
	var chosen []*scenarioFile
	for _, path := range loadScenarios(t) {
		sc := readScenario(t, path)
		if sc.Timing {
			chosen = append(chosen, sc)
		}
	}
	if len(chosen) == 0 {
		t.Skip("no scenario is marked timing")
	}
	ctx, cancel := context.WithCancel(context.Background())
	load := loadCPUs(ctx, cgroupCPUs())
	defer func() { cancel(); load.Wait() }()
	for _, sc := range chosen {
		t.Run(sc.Hook+"/"+sc.Host+"/"+sc.Name, func(t *testing.T) {
			times := make([]float64, 0, timingRuns)
			for i := range timingRuns {
				ms, ok := timedRun(t, sc)
				if !ok {
					t.Fatalf("run %d wrote no log line", i)
				}
				times = append(times, ms)
			}
			sort.Float64s(times)
			p99 := times[int(math.Ceil(0.99*float64(len(times))))-1]
			t.Logf("%s --host %s: p50 %.1f ms, p99 %.1f ms, max %.1f ms over %d runs", sc.Hook, sc.Host, times[len(times)/2], p99, times[len(times)-1], len(times))
			if p99 > timingBoundMs {
				t.Errorf("%s --host %s: p99 %.1f ms is past %d ms", sc.Hook, sc.Host, p99, timingBoundMs)
			}
		})
	}
}

func timedRun(t *testing.T, sc *scenarioFile) (float64, bool) {
	t.Helper()
	logDir := t.TempDir()
	timed := *sc
	timed.Env = map[string]string{}
	for name, value := range sc.Env {
		timed.Env[name] = value
	}
	hostDir := "CLAUDE_PLUGIN_DATA"
	if sc.Host == string(Codex) {
		if _, ok := timed.Env["PLUGIN_DATA"]; ok {
			hostDir = "PLUGIN_DATA"
		}
	}
	if _, ok := timed.Env[hostDir]; !ok {
		timed.Env[hostDir] = logDir
	}
	var logFile string
	runScenarioWith(t, &timed, false, func(root string) {
		logFile = filepath.Join(strings.ReplaceAll(timed.Env[hostDir], "${ROOT}", root), LogFileName)
	})
	f, err := os.Open(logFile)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	var last logLine
	found := false
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if err := json.Unmarshal(scanner.Bytes(), &last); err == nil && last.Hook == sc.Hook {
			found = true
		}
	}
	return last.Ms, found
}
