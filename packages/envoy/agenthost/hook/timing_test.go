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

// TestHookStartTiming runs each scenario marked timing and reads each run's start-to-exit time
// from the hook's own log line, and fails a hook whose 99th percentile passes 800 ms. With
// HOOK_TIMING=1 it is the measured row: 200 runs while every CPU of the container's quota runs a
// busy loop. Without it, 20 runs with no load keep the check alive in CI.
func TestHookStartTiming(t *testing.T) {
	if testing.Short() {
		t.Skip("the timing row runs many hooks per scenario")
	}
	measured := os.Getenv("HOOK_TIMING") == "1"
	runs := 20
	if measured {
		runs = timingRuns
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
	if measured {
		ctx, cancel := context.WithCancel(context.Background())
		load := loadCPUs(ctx, cgroupCPUs())
		defer func() { cancel(); load.Wait() }()
	}
	for _, sc := range chosen {
		t.Run(sc.Hook+"/"+sc.Host+"/"+sc.Name, func(t *testing.T) {
			logged := make([]float64, 0, runs)
			walls := make([]float64, 0, runs)
			for i := range runs {
				ms, wall, ok := timedRun(t, sc)
				if !ok {
					t.Fatalf("run %d wrote no log line", i)
				}
				logged = append(logged, ms)
				walls = append(walls, wall)
			}
			p99 := percentile(walls, 0.99)
			t.Logf("%s --host %s over %d runs: spawn to exit p50 %.1f ms, p99 %.1f ms, max %.1f ms; logged p50 %.1f ms, p99 %.1f ms", sc.Hook, sc.Host, runs, percentile(walls, 0.5), p99, percentile(walls, 1), percentile(logged, 0.5), percentile(logged, 0.99))
			if p99 > timingBoundMs || percentile(logged, 0.99) > timingBoundMs {
				t.Errorf("%s --host %s: p99 %.1f ms (spawn to exit) or %.1f ms (logged) is past %d ms", sc.Hook, sc.Host, p99, percentile(logged, 0.99), timingBoundMs)
			}
		})
	}
}

func percentile(values []float64, p float64) float64 {
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	at := int(math.Ceil(p*float64(len(sorted)))) - 1
	if at < 0 {
		at = 0
	}
	return sorted[at]
}

// timedRun runs sc once and gives the hook's logged start-to-exit time and the wall time from its
// spawn to its exit, in milliseconds.
func timedRun(t *testing.T, sc *scenarioFile) (float64, float64, bool) {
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
	got := runScenarioWith(t, &timed, false, func(root string) {
		logFile = filepath.Join(strings.ReplaceAll(timed.Env[hostDir], "${ROOT}", root), LogFileName)
	})
	wall := float64(got.Elapsed.Microseconds()) / 1000
	f, err := os.Open(logFile)
	if err != nil {
		return 0, wall, false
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
	return last.Ms, wall, found
}
