package platform

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OwedIndexBuildRetry is how long the owed index build waits after a round before its next one,
// but after a round whose build failed in a way no retry fixes. A minute, as the search index
// build's: what holds a round off is a search index build, another process's job or another
// session's index build, each of minutes to hours, a round that finds nothing owed costs one
// statement, and an index a hand drop made owed again is built within the minute.
const OwedIndexBuildRetry = time.Minute

// RunOwedIndexBuild builds the store's owed indexes in the background (store.BuildOwedIndexes) once
// the process serves, which serving's close says, and never before, so the job holds neither the
// boot nor the process's readiness. It runs a round, and another retry after each, until ctx
// ends, and never ends on its own, so an index a hand drop made owed again is built again
// (store/background-index-builds.md).
//
// A round whose build failed in a way no retry fixes (*store.IndexBuildFailure) writes the
// failure's line at ERROR (store.IndexBuildFailure.Report), the contract with the deployment's
// alert, and the next round runs at once with that index left alone for the rest of the process,
// so the line comes once per process. A round another session held off
// (store.ErrOwedIndexBuildHeld) or deferred (store.ErrIndexBuildDeferred) is logged at INFO with
// why, and any other failure at WARN; an index whose build may succeed at a later round
// (*store.OwedIndexRetry) goes to the end of the indexes each later round builds last, until a
// round builds it, so an index whose failure comes back each round holds no other owed index
// behind it. ctx ending is no failure: it is how the server stops the task, and a build whose
// statement was sent runs on in its backend, holding the job's key, until it ends. A failure the
// store classified, or PostgreSQL answered, before ctx ended still writes its line, even where the
// stop lands in the session's settings restore or ends the drop of the INVALID index the build
// left; so does the failure a build that ran on past ctx's end meets while the process still runs,
// which the store reports itself (store.BuildOwedIndexes).
func RunOwedIndexBuild(ctx context.Context, database *store.Store, retry time.Duration, serving <-chan struct{}) {
	runOwedIndexBuildOn(ctx, clock.Real(), database.BuildOwedIndexes, retry, serving)
}

func runOwedIndexBuildOn(ctx context.Context, c clock.Clock, build func(ctx context.Context, leftAlone func(store.IndexName) bool, last []store.IndexName) ([]store.IndexName, error), retry time.Duration, serving <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-serving:
	}
	failed := make(map[store.IndexName]bool)
	leftAlone := func(index store.IndexName) bool { return failed[index] }
	var retryLast []store.IndexName
	for {
		built, err := build(ctx, leftAlone, retryLast)
		retryLast = slices.DeleteFunc(retryLast, func(index store.IndexName) bool { return slices.Contains(built, index) })
		if failure, ok := errors.AsType[*store.IndexBuildFailure](err); ok {
			failure.Report()
			failed[failure.Index] = true
			if ctx.Err() != nil {
				return
			}
			continue
		}
		if ctx.Err() != nil {
			return
		}
		switch {
		case err == nil:
		case errors.Is(err, store.ErrOwedIndexBuildHeld), errors.Is(err, store.ErrIndexBuildDeferred):
			slog.Info(owedIndexBuildWaitsLine, "why", err)
		default:
			slog.Warn(owedIndexBuildRetryLine, "error", err)
			if retried, ok := errors.AsType[*store.OwedIndexRetry](err); ok {
				retryLast = append(slices.DeleteFunc(retryLast, func(index store.IndexName) bool { return index == retried.Index }), retried.Index)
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
// process, whether or not it runs the job. Once prerequisites closes, and before each read from then
// on, it settles the first tries of the search and meaning-vector builds (store.SettleFirstTries),
// and logs a failure of that at ERROR and reads all the same; until then it only reads, since a
// server writes nothing to a database that waits for its migrate step. At each read it writes
// indexBuildOverdueLine at ERROR,
// the contract with the deployment's alert, once for each index of either read owed longer than
// after, on the database's clock, with the index and its table as schema.name, owed_since and
// whether a build of it is in progress; an index both read, owed by this build's set and declared,
// gets one line. A read that failed is logged at ERROR, the lines of the other read are written, and
// the check reads again every later.
func RunIndexBuildOverdueCheck(ctx context.Context, database *store.Store, prerequisites <-chan struct{}, every, after time.Duration) {
	runIndexBuildOverdueCheckOn(ctx, clock.Real(), prerequisites, database.SettleFirstTries, owedIndexBuildReads(database), every, after)
}

func runIndexBuildOverdueCheckOn(ctx context.Context, c clock.Clock, prerequisites <-chan struct{}, settle func(context.Context) error, reads []func(context.Context) ([]store.OwedIndex, error), every, after time.Duration) {
	settleFirstTries := func() {
		if err := settle(ctx); err != nil && ctx.Err() == nil {
			slog.Error(firstTriesUnsettledLine, "error", err)
		}
	}
	for {
		unmet := prerequisites
		select {
		case <-prerequisites:
			unmet = nil
			settleFirstTries()
		default:
		}
		var owed []store.OwedIndex
		for _, read := range reads {
			indexes, err := read(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				slog.Error(owedIndexReadFailedLine, "error", err)
			}
			owed = append(owed, indexes...)
		}
		writeOverdueLines(owed, after)
		next := c.NewTimer(every)
		for due := false; !due; {
			select {
			case <-ctx.Done():
				next.Stop()
				return
			case <-unmet:
				unmet = nil
				settleFirstTries()
			case <-next.C():
				due = true
			}
		}
	}
}

func owedIndexBuildReads(database *store.Store) []func(context.Context) ([]store.OwedIndex, error) {
	return []func(context.Context) ([]store.OwedIndex, error){database.OwedIndexes, database.DeclaredIndexes}
}

func writeOverdueLines(owed []store.OwedIndex, after time.Duration) {
	written := make(map[store.IndexName]bool)
	for _, index := range owed {
		name := index.Name()
		if index.Age <= after || written[name] {
			continue
		}
		written[name] = true
		slog.Error(indexBuildOverdueLine, "index", name.String(), "table", index.Schema+"."+index.Table, "owed_since", index.OwedSince, "building", index.Building)
	}
}

const (
	owedIndexBuildWaitsLine = "dispatch: the owed index build waits; trying again later"
	owedIndexBuildRetryLine = "dispatch: an owed index build did not finish; trying again later"
	indexBuildOverdueLine   = "dispatch: an index build is overdue"
	owedIndexReadFailedLine = "dispatch: reading the owed index builds failed"
	firstTriesUnsettledLine = "dispatch: clearing the first tries of settled index builds failed"
)
