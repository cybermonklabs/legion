package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock"
	versioncensus "github.com/sjawhar/envoy/internal/dispatch/census"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The version census's completion and daily log runner: it walks the census
// (versioncensus.ReadPage) a page a pass across every serving process, keeps the walk in the one
// capture_census_log_state row, logs each page once it is recorded and the walk's totals once it
// is complete (versioncensus.WriteLog, versioncensus.WriteLogTotals), and walks again on the next
// UTC day. It reports and decides nothing: no decision reads its row or its lines.
//
// It takes no lease and no lease-pool connection. Each pass claims the row for update skip locked,
// with a claim token that lapses 30 s on, then holds no connection while it reads its page, and
// records the page only where its claim still holds the row, so two processes never count one
// page twice and a process whose claim lapsed counts nothing. A pass ends within 5 s of its claim
// on the runner's clock: its reads end at 4.5 s and its record at 5 s.
const (
	versionCensusPageSize = 100
	versionCensusClaim    = 30 * time.Second
	versionCensusRead     = 4500 * time.Millisecond
	versionCensusRecord   = 5 * time.Second
	versionCensusGap      = time.Second
	versionCensusRetry    = time.Minute
)

// versionCensusLogs is the runner's dependencies: the store it claims, reads and records on, the
// clock its deadlines and due times run on (clock.Real in production, a test's fake), where it logs
// and how many documents a page reads.
type versionCensusLogs struct {
	db       *store.Store
	clock    clock.Clock
	logger   *slog.Logger
	pageSize int
}

// runVersionCensusLogs runs the runner until ctx ends: a pass at once, then at each due time a
// pass returns (duty.RunWoken with no lease and no wake).
func runVersionCensusLogs(ctx context.Context, logs versionCensusLogs) {
	duty.RunWoken(store.WithTransactionTracking(ctx), duty.WokenLoop{
		MinGap: versionCensusGap, Clock: logs.clock, Pass: logs.pass,
	})
}

// pass claims the walk, reads its next page and records it, and answers when the next pass is
// due: a second after its claim while the walk has pages left, the next UTC midnight once it is
// complete, or a minute on where the row was locked or claimed, or the claim, the read or the
// record failed, or the claim lapsed before its record.
func (l versionCensusLogs) pass(ctx context.Context) time.Time {
	ctx = store.WithTransactionTracking(ctx)
	now := l.clock.Now()
	retry := now.Add(versionCensusRetry)
	claim, err := store.ClaimCensusLog(ctx, l.db.Pool, uuid.NewString(), now, now.Add(versionCensusClaim))
	switch {
	case err != nil:
		l.logger.Warn("dispatch: version census log runner could not claim its walk", "error", err)
		return retry
	case claim.Outcome == store.CensusLogHeld:
		return retry
	case claim.Outcome == store.CensusLogDone:
		return nextUTCDay(now)
	}
	walk := versioncensus.Walk{Cycle: claim.Cycle, Day: claim.Day.Format(time.DateOnly)}
	var totals versioncensus.Totals
	if claim.Totals != nil {
		if totals, err = versioncensus.DecodeTotals(claim.Totals); err != nil {
			l.logger.Warn("dispatch: version census log runner could not read its walk's totals", "cycle", walk.Cycle, "error", err)
			return retry
		}
	}
	recordCtx, endRecord := l.clock.WithDeadline(ctx, now.Add(versionCensusRecord))
	defer endRecord()
	readCtx, endRead := l.clock.WithDeadline(recordCtx, now.Add(versionCensusRead))
	page, err := versioncensus.ReadPage(readCtx, l.db, claim.After, l.pageSize)
	endRead()
	if err != nil {
		l.logger.Warn("dispatch: version census log runner could not read its page", "cycle", walk.Cycle, "error", err)
		return retry
	}
	totals.Add(page)
	recorded, err := store.RecordCensusLogPage(recordCtx, l.db.Pool, claim, page.Next, totals.Encode(), page.Complete, now)
	switch {
	case err != nil:
		l.logger.Warn("dispatch: version census log runner could not record its page", "cycle", walk.Cycle, "error", err)
		return retry
	case !recorded:
		l.logger.Info("dispatch: version census log runner's claim lapsed before its record; another process walks on and this page counts for nothing",
			"cycle", walk.Cycle)
		return retry
	}
	versioncensus.WriteLog(l.logger, walk, page)
	if page.Complete {
		versioncensus.WriteLogTotals(l.logger, walk, totals)
		return nextUTCDay(now)
	}
	return now.Add(versionCensusGap)
}

// nextUTCDay is the UTC midnight after now.
func nextUTCDay(now time.Time) time.Time {
	year, month, day := now.UTC().Date()
	return time.Date(year, month, day+1, 0, 0, 0, 0, time.UTC)
}
