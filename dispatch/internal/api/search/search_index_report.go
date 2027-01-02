package search

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/platform/serverlog"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const (
	searchIndexReportInterval = 5 * time.Minute
	searchIndexReportTimeout  = 30 * time.Second
	searchIndexSmallMost      = 100
	searchIndexSmallFor       = 20 * time.Minute
	searchIndexLargeMost      = 100
	searchItemsUnwrittenMost  = 2000
)

const (
	searchIndexReportLine       = "dispatch: segments of a search index"
	searchIndexLargeLine        = "dispatch: too many large segments of a search index"
	searchItemsUnwrittenLine    = "dispatch: saved rows that the search indexes have not written out"
	searchItemsQueueLine        = "dispatch: the queue of changed search items"
	searchIndexReportedLine     = "dispatch: segments of the search indexes reported"
	searchIndexReportFailedLine = "dispatch: segments of the search indexes not reported"
)

type searchIndexRound struct {
	Indexes   []store.SearchIndexLevels
	Unwritten *int
	Queue     store.SearchItemsQueueHead
}

type searchIndexRoundRead func(ctx context.Context) (searchIndexRound, error)

// RunSearchIndexReport writes to log what makes searches slow or late without an error, at the start
// and then every five minutes until ctx ends:
//   - a line for each bm25 index of search_items with its segments, a warning once each round
//     that could read found more than searchIndexSmallMost of them on the levels that the steps join
//     (store.SearchIndexStepLevels) for searchIndexSmallFor. So many can gather beside one large join
//     without a fault, and go when it ends;
//   - a warning for each index with more than searchIndexLargeMost segments above those levels, whose
//     number no join brings down for good;
//   - a line with the number of saved rows that the indexes have not written out, a warning where the
//     last round found more than searchItemsUnwrittenMost too and upkeep.OneList says that searches
//     read them;
//   - a line with the search items queue, a warning where its first row that names no text file is that
//     of the last round. The worker takes that row before any other but those of text files, so it has
//     written none of the others since. One item that a limit of the server ends again and again does
//     not do that: each try moves it to the queue's end, and the tries are a minute apart at most
//     (RunSearchItemsWorker). Any other error leaves the rows of the batch first, and the queue stands;
//   - a last line that says that the round is whole, and how many indexes it has.
//
// A database that ranks without these indexes (store.RankerBuiltin) has the last two lines alone. A
// round that gets no answer in 30 seconds, or an error, says that alone, and the next one compares
// itself with the last round that could read.
//
// It is a job beside the joins (RunSearchIndexCompaction), so it goes on where nobody makes any: while
// one step keeps that job busy for minutes, or while a session keeps the lease of the steps. Each
// process whose roles include worker reports for itself, with no lease, because it compares a round
// with its own last one: with a lease that moves between them, a count could begin anew at each round.
// So it begins anew with each process, and searchIndexSmallFor has to fit into the life of a worker,
// which the next release can end after half an hour.
//
// log takes the lines of a round in one Write, so a log that can lose a write loses all of them or
// none, and the last line never vouches for a line that is gone. They have the form of the server's
// other lines (serverlog). The lines are written for an operator's alert rules, so a change of their
// words, levels or fields needs the rules changed first. They are in the deployment repository, and
// their test holds two rounds of this report's test word for word.
func RunSearchIndexReport(ctx context.Context, database *store.Store, upkeep SearchIndexUpkeep, log io.Writer) {
	runSearchIndexReportOn(ctx, clock.Real(), func(ctx context.Context) (searchIndexRound, error) {
		return readSearchIndexRound(ctx, database)
	}, upkeep, log)
}

func readSearchIndexRound(ctx context.Context, database *store.Store) (round searchIndexRound, err error) {
	if round.Queue, err = database.SearchItemsQueueHead(ctx); err != nil {
		return round, err
	}
	ranking, err := database.SearchRanking(ctx, database.Pool)
	if err != nil || ranking.Ranker() == store.RankerBuiltin {
		return round, err
	}
	names, err := database.SearchIndexNames(ctx)
	if err != nil {
		return round, err
	}
	for _, name := range names {
		index, err := database.SearchIndexLevels(ctx, name)
		if err != nil {
			return round, err
		}
		round.Indexes = append(round.Indexes, index)
	}
	unwritten, err := database.SearchItemsUnwrittenRows(ctx)
	if errors.Is(err, store.ErrNoSearchItemsUnwritten) {
		return round, nil
	}
	round.Unwritten = &unwritten
	return round, err
}

func runSearchIndexReportOn(ctx context.Context, c clock.Clock, read searchIndexRoundRead, upkeep SearchIndexUpkeep, log io.Writer) {
	for last := (searchIndexRoundFound{}); ; {
		bounded, cancel := c.WithTimeout(ctx, searchIndexReportTimeout)
		round, err := read(bounded)
		cancel()
		if ctx.Err() != nil {
			return
		}
		var lines bytes.Buffer
		logger := slog.New(serverlog.NewHandler(&lines))
		if err != nil {
			logger.Error(searchIndexReportFailedLine, "error", err)
		} else {
			last = logSearchIndexRound(ctx, logger, round, last, c.Now(), upkeep)
		}
		_, _ = log.Write(lines.Bytes())
		if c.Sleep(ctx, searchIndexReportInterval) != nil {
			return
		}
	}
}

type searchIndexRoundFound struct {
	smallSince    map[string]time.Time
	unwrittenOver bool
	queueFirst    int64
}

func logSearchIndexRound(ctx context.Context, logger *slog.Logger, round searchIndexRound, last searchIndexRoundFound, now time.Time, upkeep SearchIndexUpkeep) searchIndexRoundFound {
	warnIf := func(bad bool, line string, fields ...any) {
		level := slog.LevelInfo
		if bad {
			level = slog.LevelWarn
		}
		logger.Log(ctx, level, line, fields...)
	}
	joins := "writes"
	if upkeep.JoinsInSteps {
		joins = "steps"
	}
	found := searchIndexRoundFound{smallSince: map[string]time.Time{}, queueFirst: round.Queue.First}
	for _, index := range round.Indexes {
		small, large := searchIndexSegments(index)
		var overFor time.Duration
		if small > searchIndexSmallMost {
			since, stands := last.smallSince[index.Index]
			if !stands {
				since = now
			}
			found.smallSince[index.Index], overFor = since, now.Sub(since)
		}
		warnIf(overFor >= searchIndexSmallFor, searchIndexReportLine, "index", index.Index, "joins", joins, "small", small, "over_small", small > searchIndexSmallMost,
			"over_minutes", int(overFor.Minutes()), "large", large, "levels", index.Levels)
		if large > searchIndexLargeMost {
			logger.Warn(searchIndexLargeLine, "index", index.Index, "large", large)
		}
	}
	if round.Unwritten != nil {
		found.unwrittenOver = *round.Unwritten > searchItemsUnwrittenMost
		stands := found.unwrittenOver && last.unwrittenOver
		warnIf(stands && upkeep.OneList, searchItemsUnwrittenLine, "rows", *round.Unwritten, "over_most", found.unwrittenOver, "stands", stands, "one_list", upkeep.OneList)
	}
	stands := found.queueFirst > 0 && found.queueFirst == last.queueFirst
	warnIf(stands, searchItemsQueueLine, "rows", round.Queue.Rows, "first", found.queueFirst, "stands", stands)
	logger.Info(searchIndexReportedLine, "indexes", len(round.Indexes))
	return found
}

func searchIndexSegments(index store.SearchIndexLevels) (small, large int32) {
	for level, segments := range index.Levels {
		if level < store.SearchIndexStepLevels {
			small += segments
		} else {
			large += segments
		}
	}
	return small, large
}
