//go:build testhooks

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
	"github.com/sjawhar/envoy/pgdsn"
)

const coverageFillTimeoutHook = "DISPATCH_TEST_COVERAGE_FILL_TIMEOUT"

func main() {
	flags := flag.NewFlagSet("dispatch-measure", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	databaseURL := flags.String("database-url", "", "PostgreSQL URL of the unfilled scale corpus copy (required)")
	binary := flags.String("dispatch-bin", "", "path to a Dispatch executable built with testhooks (defaults to the declared Bazel executable)")
	timeout := flags.Duration("timeout", 3*time.Hour, "deadline for both starts and readings")
	fillTimeout := flags.Duration("fill-timeout", 0, "override the server's fill timeout for a negative control (zero keeps the server default)")
	if err := flags.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(os.Stdout)
			flags.PrintDefaults()
			return
		}
		fmt.Fprintln(os.Stderr, pgdsn.FlagRefusal(flags.Name(), err))
		os.Exit(2)
	}
	if err := run(flags.Args(), *databaseURL, *binary, *timeout, *fillTimeout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, databaseURL, binary string, timeout, fillTimeout time.Duration) error {
	if len(args) != 0 {
		return errors.New("unexpected positional arguments; give the database as --database-url")
	}
	if strings.TrimSpace(databaseURL) == "" {
		return errors.New("dispatch-measure: --database-url must name the unfilled corpus copy from coverage-measure scale --serve (packages/envoy/scripts/coverage-scale.sh with COVERAGE_SCALE_SERVE=1)")
	}
	if timeout <= 0 || fillTimeout < 0 {
		return errors.New("--timeout must be positive and --fill-timeout must not be negative")
	}
	var err error
	if binary == "" {
		binary, err = packagedDispatchBinary()
		if err != nil {
			return fmt.Errorf("locate the declared Dispatch executable: %w; use bazel run or pass --dispatch-bin with a testhooks build", err)
		}
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return fmt.Errorf("resolve --dispatch-bin: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return measureFillLength(ctx, databaseURL, binary, fillTimeout)
}

func measureFillLength(ctx context.Context, databaseURL, binary string, fillTimeout time.Duration) error {
	config, err := store.ConnConfig(databaseURL)
	if err != nil {
		return err
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open %s: %w", config.Database, err)
	}
	defer database.Pool.Close()
	fillLengthLine("database %s", config.Database)
	done, err := coverageFilled(ctx, database)
	if err != nil {
		return reportFillFailure(err)
	}
	if done {
		return reportFillFailure(fmt.Errorf("search_coverage_filled holds done_at before the first start, so %s is no first deploy's database; use a fresh corpus copy", config.Database))
	}
	var maxConnections, reserved int
	if err := database.Pool.QueryRow(ctx, `select current_setting('max_connections')::int,
		current_setting('superuser_reserved_connections')::int`).Scan(&maxConnections, &reserved); err != nil {
		return reportFillFailure(fmt.Errorf("read the PostgreSQL connection ceiling: %w", err))
	}
	budget, err := testlimits.PoolBudget(maxConnections, reserved)
	if err != nil {
		return reportFillFailure(fmt.Errorf("size Dispatch's pools for the measurement server: %w", err))
	}
	if fillTimeout != 0 {
		fillLengthLine("both starts run with %s=%s from --fill-timeout", coverageFillTimeoutHook, fillTimeout)
	}
	options := serverOptions{binary: binary, databaseURL: databaseURL, budget: budget, fillTimeout: fillTimeout}

	fill, _, err := measureStart(ctx, options, "the first start", "fill", coverageFillStartedLine, coverageFilledLine, coverageFillFailedLine)
	if err != nil {
		return reportFillFailure(err)
	}
	fillLengthLine("first start (done_at unset): listened at since_start_ms=%d", fill.sinceStart)
	fillLengthLine("first start: the fill took elapsed_ms=%d", fill.elapsed.Milliseconds())
	fillLengthLine("first start: the fill ended %d ms after the server listened", fill.endedAfterListening().Milliseconds())
	fillLengthLine("first start: coverageFillTimeout in force %v, 4 x the fill %v", fill.timeout, 4*fill.elapsed)
	var failures []string
	if fill.endedAfterListening() <= 0 {
		failures = append(failures, fmt.Sprintf("the first start listened %d ms after its fill ended, so the start waited for the fill",
			-fill.endedAfterListening().Milliseconds()))
	}
	if fill.timeout < 4*fill.elapsed {
		failures = append(failures, fmt.Sprintf("coverageFillTimeout, %v, is less than four times the fill's %d ms", fill.timeout, fill.elapsed.Milliseconds()))
	}
	if done, err := coverageFilled(ctx, database); err != nil {
		return reportFillFailure(err)
	} else if !done {
		return reportFillFailure(errors.New("the first start logged its fill's end and left done_at unset"))
	}

	recount, loggedFill, err := measureStart(ctx, options, "the second start", "recount", coverageRecountStartedLine, coverageRecountedLine, coverageRecountFailedLine)
	if err != nil {
		return reportFillFailure(err)
	}
	fillLengthLine("second start (done_at set): listened at since_start_ms=%d", recount.sinceStart)
	fillLengthLine("second start: logged a fill: %t", loggedFill)
	fillLengthLine("second start: the recount took elapsed_ms=%d", recount.elapsed.Milliseconds())
	fillLengthLine("second start: the recount ended %d ms after the server listened", recount.endedAfterListening().Milliseconds())
	fillLengthLine("second start: coverageRecountTimeout in force %v, 4 x the recount %v", recount.timeout, 4*recount.elapsed)
	if loggedFill {
		failures = append(failures, "the second start, on counts a fill had filled, logged a fill")
	}
	if recount.endedAfterListening() <= 0 {
		failures = append(failures, fmt.Sprintf("the second start listened %d ms after its recount ended, so the start waited for the recount",
			-recount.endedAfterListening().Milliseconds()))
	}
	if recount.timeout < 4*recount.elapsed {
		failures = append(failures, fmt.Sprintf("coverageRecountTimeout, %v, is less than four times the recount's %d ms", recount.timeout, recount.elapsed.Milliseconds()))
	}

	verdict := "pass"
	if len(failures) > 0 {
		verdict = "FAIL: " + strings.Join(failures, "; ")
	}
	fillLengthLine("%s: database %s; the first start listened at since_start_ms=%d, its fill took %d ms and ended %d ms after it listened, "+
		"coverageFillTimeout %v against 4 x the fill %v; the second start logged a fill: %t, listened at since_start_ms=%d, its recount took %d ms "+
		"and ended %d ms after it listened, coverageRecountTimeout %v against 4 x the recount %v",
		verdict, config.Database, fill.sinceStart, fill.elapsed.Milliseconds(), fill.endedAfterListening().Milliseconds(), fill.timeout, 4*fill.elapsed,
		loggedFill, recount.sinceStart, recount.elapsed.Milliseconds(), recount.endedAfterListening().Milliseconds(), recount.timeout, 4*recount.elapsed)
	if len(failures) > 0 {
		return errors.New(strings.Join(failures, "; "))
	}
	return nil
}

func coverageFilled(ctx context.Context, database *store.Store) (bool, error) {
	var done bool
	err := database.Pool.QueryRow(ctx, `select exists (select 1 from search_coverage_filled)`).Scan(&done)
	if err != nil {
		return false, fmt.Errorf("read the coverage fill marker: %w", err)
	}
	return done, nil
}

func fillLengthLine(format string, args ...any) {
	fmt.Printf("fill-length: "+format+"\n", args...)
}

func reportFillFailure(err error) error {
	fillLengthLine("FAIL: %v", err)
	return err
}
