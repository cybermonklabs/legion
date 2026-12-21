package api

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OwedIndexBuildRetry is how long the owed index build waits after a round before its next one,
// but after a round whose build failed in a way no retry fixes. A minute, as the search index
// build's: what holds a round off is a migration run, another process's job or another session's
// index build, each of minutes to hours, a round that finds nothing owed costs one statement, and
// an index a hand drop made owed again is built within the minute.
const OwedIndexBuildRetry = time.Minute

// RunOwedIndexBuild builds the store's owed indexes in the background (store.BuildOwedIndexes) once
// the process serves, which serving's close says, and never before, so the job holds neither the
// boot nor the process's readiness. It runs a round, and another retry after each, until ctx
// ends, and never ends on its own, so an index a hand drop made owed again is built again (the
// store's README, "Background index builds").
//
// A round whose build failed in a way no retry fixes (*store.IndexBuildFailure) writes
// indexBuildFailedLine at ERROR, the contract with the deployment's alert, and the next round runs
// at once with that index left alone for the rest of the process, so the line comes once per
// process. A round another session held off (store.ErrOwedIndexBuildHeld) or deferred
// (store.ErrIndexBuildDeferred) is logged at INFO with why, and any other failure at WARN; an
// index whose build may succeed at a later round (*store.OwedIndexRetry) goes to the end of the
// indexes each later round builds last, until a round builds it, so an index whose failure comes
// back each round holds no other owed index behind it. ctx ending is no failure: it is how the
// server stops the task, and a build whose statement was sent runs on in its backend, holding the
// job's key, until it ends.
func RunOwedIndexBuild(ctx context.Context, database *store.Store, retry time.Duration, serving <-chan struct{}) {
	runOwedIndexBuildOn(ctx, clock.Real(), database.BuildOwedIndexes, retry, serving)
}

// runOwedIndexBuildOn is RunOwedIndexBuild with its wait between rounds on c and its round build, so
// a test moves a fake to the next round and reads what each round is given.
func runOwedIndexBuildOn(ctx context.Context, c clock.Clock, build func(ctx context.Context, leftAlone func(index string) bool, last []string) ([]string, error), retry time.Duration, serving <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-serving:
	}
	failed := make(map[string]bool)
	leftAlone := func(index string) bool { return failed[index] }
	var retryLast []string
	for {
		built, err := build(ctx, leftAlone, retryLast)
		retryLast = slices.DeleteFunc(retryLast, func(index string) bool { return slices.Contains(built, index) })
		if ctx.Err() != nil {
			return
		}
		var failure *store.IndexBuildFailure
		var retried *store.OwedIndexRetry
		switch {
		case err == nil:
		case errors.As(err, &failure):
			var sqlstate string
			if pgErr := failure.SQLState.PgError(); pgErr != nil {
				sqlstate = pgErr.Code
			}
			slog.Error(indexBuildFailedLine, "index", failure.Index, "table", failure.Table, "sqlstate", sqlstate, "error", failure.Err)
			failed[failure.Index] = true
			continue
		case errors.Is(err, store.ErrOwedIndexBuildHeld), errors.Is(err, store.ErrIndexBuildDeferred):
			slog.Info(owedIndexBuildWaitsLine, "why", err)
		default:
			slog.Warn(owedIndexBuildRetryLine, "error", err)
			if errors.As(err, &retried) {
				retryLast = append(slices.DeleteFunc(retryLast, func(index string) bool { return index == retried.Index }), retried.Index)
			}
		}
		if c.Sleep(ctx, retry) != nil {
			return
		}
	}
}

// IndexBuildOverdueAfter is how long an index may be owed before each read of the overdue check
// reports it: 6 hours, the contract with the deployment's overdue alert, whose rate is one line at
// each read of each process for each index owed longer.
const IndexBuildOverdueAfter = 6 * time.Hour

// IndexBuildOverdueEvery is how often the overdue check reads the owed indexes: an hour, shorter
// than the overdue alert's auto-close, so an index still owed keeps its alert open.
const IndexBuildOverdueEvery = time.Hour

// RunIndexBuildOverdueCheck reads the store's owed set (store.OwedIndexes) and the declarations of
// every build (store.DeclaredIndexes) at once and then every every, until ctx ends, in every
// process, whether or not it runs the job. At each read it writes indexBuildOverdueLine at ERROR,
// the contract with the deployment's alert, once for each index of either read owed longer than
// after, on the database's clock, with the index and its table as schema.name, owed_since and
// whether a build of it is in progress; an index both read, owed by this build's set and declared,
// gets one line. A read that failed is logged at ERROR, and the check reads again every later.
func RunIndexBuildOverdueCheck(ctx context.Context, database *store.Store, every, after time.Duration) {
	runIndexBuildOverdueCheckOn(ctx, clock.Real(), owedIndexBuildReads(database), every, after)
}

// runIndexBuildOverdueCheckOn is RunIndexBuildOverdueCheck with its wait between reads on c and its
// read, so a test moves a fake to the next read and fails a read as it chooses.
func runIndexBuildOverdueCheckOn(ctx context.Context, c clock.Clock, read func(context.Context) ([]store.OwedIndex, []store.DeclaredIndex, error), every, after time.Duration) {
	for {
		owed, declared, err := read(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			slog.Error(owedIndexReadFailedLine, "error", err)
		default:
			writeOverdueLines(owed, declared, after)
		}
		if c.Sleep(ctx, every) != nil {
			return
		}
	}
}

// owedIndexBuildReads is the overdue check's read of database: its owed set, then the declarations.
func owedIndexBuildReads(database *store.Store) func(context.Context) ([]store.OwedIndex, []store.DeclaredIndex, error) {
	return func(ctx context.Context) ([]store.OwedIndex, []store.DeclaredIndex, error) {
		owed, err := database.OwedIndexes(ctx)
		if err != nil {
			return nil, nil, err
		}
		declared, err := database.DeclaredIndexes(ctx)
		if err != nil {
			return nil, nil, err
		}
		return owed, declared, nil
	}
}

// writeOverdueLines writes indexBuildOverdueLine for each index of owed and declared owed longer
// than after, once per schema.name.
func writeOverdueLines(owed []store.OwedIndex, declared []store.DeclaredIndex, after time.Duration) {
	written := make(map[string]bool)
	overdue := func(schema, table, index string, since time.Time, age time.Duration, building bool) {
		name := schema + "." + index
		if age <= after || written[name] {
			return
		}
		written[name] = true
		slog.Error(indexBuildOverdueLine, "index", name, "table", schema+"."+table, "owed_since", since, "building", building)
	}
	for _, index := range owed {
		overdue(index.Schema, index.Table, index.Index, index.OwedSince, index.Age, index.Building)
	}
	for _, index := range declared {
		overdue(index.Schema, index.Table, index.Index, index.OwedSince, index.Age, index.Building)
	}
}

// The lines of the owed index build and the overdue check. indexBuildFailedLine and
// indexBuildOverdueLine, with their fields, are the contract with the deployment's alert policies
// dispatch-index-build-failed and dispatch-index-build-overdue, so their words and fields change
// only with those policies.
const (
	indexBuildFailedLine    = "dispatch: an index build failed"
	owedIndexBuildWaitsLine = "dispatch: the owed index build waits; trying again later"
	owedIndexBuildRetryLine = "dispatch: an owed index build did not finish; trying again later"
	indexBuildOverdueLine   = "dispatch: an index build is overdue"
	owedIndexReadFailedLine = "dispatch: reading the owed index builds failed"
)
