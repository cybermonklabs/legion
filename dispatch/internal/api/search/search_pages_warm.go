package search

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const (
	searchPagesWarmLease  = "search-pages-warm"
	searchPagesWarmEvery  = time.Minute
	searchPagesWarmPeriod = time.Microsecond
	searchPagesWarmBound  = 10 * time.Minute
	searchPagesWarmRate   = 40_000_000
	searchPagesWarmRange  = 2048
	searchPagesWarmTries  = 3
)

const (
	searchPagesWarmLine            = "dispatch: read the pages of search_items into the memory of the database's machine"
	searchPagesWarmFailedLine      = "dispatch: reading the pages of search_items after a start of the database failed; searches read the rest from the disk"
	searchPagesWarmGivenUpLine     = "dispatch: reading the pages of search_items failed too often for this start of the database; this process does not try again before the next one"
	searchPagesWarmUnavailableLine = "dispatch: the pages of search_items cannot be read ahead: pg_prewarm is not installed and this login may not create it"
)

// RunSearchPagesWarm loads the pages that a search with quotes reads from search_items, once after each start of the database server, until ctx ends.
// One process of all loads them, under a lease.
// duty_passes records the pass by the time of the server's start, so a process that starts later does not repeat it.
// A pass in which a read failed is not recorded, and the process tries again a minute later, searchPagesWarmTries times for one start.
// It loads room bytes at most, and effective_cache_size where room is 0.
func RunSearchPagesWarm(ctx context.Context, database *store.Store, room int64) {
	c, warmer := clock.Real(), searchPagesWarmer{logger: slog.Default(), room: room}
	for ctx.Err() == nil {
		warmer.turn(ctx, c, database)
		if c.Sleep(ctx, duty.Jittered(searchPagesWarmEvery)) != nil {
			return
		}
	}
}

type searchPagesWarmer struct {
	logger  *slog.Logger
	room    int64
	started time.Time
	done    bool
	failed  int
}

func (w *searchPagesWarmer) turn(ctx context.Context, c clock.Clock, database *store.Store) (blocks int64) {
	started, err := store.ReadServerStart(ctx, database.Pool)
	if err != nil {
		w.warn(ctx, err)
		return 0
	}
	if !started.Equal(w.started) {
		w.started, w.done, w.failed = started, false, 0
	}
	if w.done || w.failed == searchPagesWarmTries {
		return 0
	}
	w.done, blocks, err = w.pass(ctx, c, database, started)
	if err != nil && ctx.Err() == nil {
		if w.failed++; w.failed == searchPagesWarmTries {
			w.logger.Warn(searchPagesWarmGivenUpLine, "tries", w.failed, "error", err)
		}
	}
	return blocks
}

func (w *searchPagesWarmer) pass(ctx context.Context, c clock.Clock, database *store.Store, started time.Time) (done bool, blocks int64, err error) {
	served, err := duty.PeriodServed(ctx, database.Pool, searchPagesWarmLease, started, searchPagesWarmPeriod)
	if err != nil {
		w.warn(ctx, err)
		return false, 0, nil
	}
	if served {
		return true, 0, nil
	}
	if err := database.EnsureMeaningVectorPrewarm(ctx); errors.Is(err, store.ErrMeaningVectorPrewarmUnavailable) {
		w.logger.Warn(searchPagesWarmUnavailableLine, "error", err)
		return true, 0, nil
	} else if err != nil {
		w.warn(ctx, err)
		return false, 0, nil
	}
	passing, leaveUnserved := context.WithCancel(ctx)
	defer leaveUnserved()
	lease := &duty.HeldLease{Leases: database.Pool}
	done = duty.ExclusiveOn(passing, c, w.logger, lease, searchPagesWarmLease, started, searchPagesWarmPeriod, func(ctx context.Context) {
		if blocks, err = loadSearchPages(ctx, c, w.logger, lease.Conn, w.room); err != nil {
			w.warn(ctx, err)
			leaveUnserved()
		}
	})
	return done, blocks, err
}

func searchPagesWarmLimit(blocks int64) time.Duration {
	return max(searchPagesWarmBound, time.Duration(blocks*8192/searchPagesWarmRate)*time.Second)
}

func loadSearchPages(ctx context.Context, c clock.Clock, logger *slog.Logger, q store.Queryer, room int64) (blocks int64, err error) {
	began := c.Now()
	relations, err := store.ReadSearchPages(ctx, q, room)
	if err != nil {
		return 0, err
	}
	var planned int64
	for _, relation := range relations {
		planned += relation.Blocks
	}
	limit := searchPagesWarmLimit(planned)
	var left []string
	for _, relation := range relations {
		first := int64(0)
		for ; first < relation.Blocks && c.Now().Sub(began) < limit; first += searchPagesWarmRange {
			read, err := store.LoadSearchPages(ctx, q, relation.OID, first, min(first+searchPagesWarmRange, relation.Blocks)-1)
			if err != nil {
				return blocks, fmt.Errorf("load the %s: %w", relation.Name, err)
			}
			blocks += read
		}
		for _, unread := range []struct {
			blocks int64
			why    string
		}{{relation.Blocks - first, "out of time"}, {relation.Left, "no room in memory"}} {
			if unread.blocks > 0 {
				left = append(left, fmt.Sprintf("%s: %d of %d bytes, %s", relation.Name, unread.blocks*8192, (relation.Blocks+relation.Left)*8192, unread.why))
			}
		}
	}
	logger.Info(searchPagesWarmLine, "bytes", blocks*8192, "seconds", c.Now().Sub(began).Seconds(), "complete", len(left) == 0, "left_out", strings.Join(left, "; "))
	return blocks, nil
}

func (w *searchPagesWarmer) warn(ctx context.Context, err error) {
	if ctx.Err() == nil {
		w.logger.Warn(searchPagesWarmFailedLine, "error", err)
	}
}
