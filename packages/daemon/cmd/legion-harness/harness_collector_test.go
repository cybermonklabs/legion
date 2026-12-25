package main

import (
	"context"
	"log/slog"
	"math"
	"runtime/debug"
	"runtime/metrics"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/driver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// leaseLog is a session log that answers only its lease, which is all driver.New asks of it.
type leaseLog struct{ sessionlog.Log }

func (leaseLog) Lease() time.Duration { return sessionlog.DefaultLease }

// The driver the binary makes runs the process at the Go collector percent DefaultGCPercent, and
// under a soft memory limit that follows its memory budget, as the runtime reports them once the
// driver is made: its config (driverFlags.config) passes debug.SetGCPercent and
// debug.SetMemoryLimit to driver.New, which sets them. With GOGC in the environment the percent is
// left to it. Not parallel: it sets the process's percent and limit, and puts them back after.
func TestTheBinarysDriverSetsItsGCPercentAndSoftLimit(t *testing.T) {
	percent, limit := debug.SetGCPercent(100), debug.SetMemoryLimit(math.MaxInt64)
	t.Cleanup(func() {
		debug.SetGCPercent(percent)
		debug.SetMemoryLimit(limit)
	})
	token := writeFile(t, "token", "secret\n")
	models := writeFile(t, "models.yaml", `providers:
  mock:
    api: anthropic-messages
    base_url: http://127.0.0.1:1
    token_file: `+token+`
    account: test
    api_version: "2023-06-01"
roles:
  default: [mock/mock-model]
`)
	runtimeSettings := func() (int, int64) {
		s := []metrics.Sample{{Name: "/gc/gogc:percent"}, {Name: "/gc/gomemlimit:bytes"}}
		metrics.Read(s)
		return int(s[0].Value.Uint64()), int64(s[1].Value.Uint64())
	}
	// made makes the binary's driver with a budget of budgetMiB, from a process at GC before.
	made := func(budgetMiB, before int) {
		t.Helper()
		debug.SetGCPercent(before)
		debug.SetMemoryLimit(math.MaxInt64)
		f := driverFlags{routeFlags: routeFlags{modelsFile: models, agentsDir: t.TempDir()}, memoryBudget: budgetMiB}
		lookup := func(context.Context, string) (executor.Commander, error) { return nil, nil }
		cfg, err := f.config(leaseLog{}, lookup, lookup, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := driver.New(cfg); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOGC", "")
	t.Setenv("GOMEMLIMIT", "")
	const budget = driver.DefaultMemoryBudget >> 20
	made(budget, 100)
	if got, limit := runtimeSettings(); got != driver.DefaultGCPercent || limit <= 0 || limit >= budget<<20 {
		t.Fatalf("with a %d MiB budget the binary's driver runs at GC %d under a %d-byte limit; want GC %d and a limit under the budget",
			budget, got, limit, driver.DefaultGCPercent)
	}
	made(0, 100)
	if got, limit := runtimeSettings(); got != driver.DefaultGCPercent || limit != math.MaxInt64 {
		t.Fatalf("with no budget the binary's driver runs at GC %d under a %d-byte limit; want GC %d and no limit",
			got, limit, driver.DefaultGCPercent)
	}
	// The runtime reads GOGC when the process starts: a process started with GOGC=150 runs at 150.
	t.Setenv("GOGC", "150")
	made(budget, 150)
	if got, _ := runtimeSettings(); got != 150 {
		t.Fatalf("with GOGC=150 the binary's driver runs at GC %d; want GOGC's 150", got)
	}
}
