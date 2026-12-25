// Command dispatch-migration-locks applies one set of Dispatch's migrations to one database, as a
// deployed runner does, and logs as JSON to standard error:
//
//	dispatch-migration-locks --set <dir> [--index-build-timeout <duration>] [--retry-budget <duration>] [--test-lock-timeout <duration>]
//
// This package's tests start it as the runner whose locks they judge
// (internal/dispatch/store/README.md); it is no command to run by hand. The database is the one that
// DISPATCH_MIGRATION_LOCKS_DATABASE_URL names, and the set is <dir>/migrations. Index-build and retry
// durations are options of this one run; the test-only lock timeout changes its newly opened store.
// Zero keeps production's settings.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	databaseURLVariable = "DISPATCH_MIGRATION_LOCKS_DATABASE_URL"
	applyFailed         = "dispatch-migration-locks: the migration set failed"
)

func main() {
	mainStarted := time.Now()
	set := flag.String("set", "", "a directory whose migrations/ holds the set to apply")
	var options store.MigrateOptions
	flag.DurationVar(&options.IndexBuildTimeout, "index-build-timeout", 0, "the lock bound of a concurrent index build or drop; zero keeps production's")
	flag.DurationVar(&options.RetryBudget, "retry-budget", 0, "the budget of the run's timed-out attempts and pauses; zero keeps production's")
	lockingTimeoutForTest := flag.Duration("test-lock-timeout", 0, "test-only lock timeout of the child store; zero keeps production's")
	flag.Parse()
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	slog.Info("childphase", "phase", "main-entry", "at", mainStarted.UTC().Format(time.RFC3339Nano), "pid", os.Getpid())
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := apply(ctx, *set, options, *lockingTimeoutForTest)
	stop()
	if err != nil {
		slog.Error(applyFailed, "error", err.Error())
		os.Exit(1)
	}
}

func apply(ctx context.Context, set string, options store.MigrateOptions, lockingTimeoutForTest time.Duration) error {
	applyStarted := time.Now()
	defer childStage("apply-total", applyStarted)
	started := time.Now()
	database, err := store.Open(ctx, os.Getenv(databaseURLVariable))
	childStage("store-open", started)
	if err != nil {
		return err
	}
	defer func() {
		started := time.Now()
		database.Pool.Close()
		childStage("pool-close", started)
	}()
	if lockingTimeoutForTest != 0 {
		database.SetLockingTimeoutForTest(lockingTimeoutForTest)
	}
	started = time.Now()
	err = database.MigrateSet(ctx, os.DirFS(set), options)
	childStage("migrate-set", started)
	return err
}

func childStage(phase string, started time.Time) {
	ended := time.Now()
	slog.Info("childphase", "phase", phase, "start", started.UTC().Format(time.RFC3339Nano),
		"end", ended.UTC().Format(time.RFC3339Nano), "elapsed_ns", ended.Sub(started).Nanoseconds(), "pid", os.Getpid())
}
