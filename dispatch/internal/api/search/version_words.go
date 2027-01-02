package search

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/search/searchkit"
	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// VersionWordsBuilders is how many document versions each worker process makes the search words of at one time.
const VersionWordsBuilders = 2

const versionWordsWarnEvery = time.Minute

// RunVersionWords makes the search words of each document version whose save stored it without them
// (store.FillVersionWords), the version that waits longest first, until ctx ends. Each signal of a wake starts a pass of
// one builder, at most one each searchkit.SearchItemsWorkerGap, which goes on until no version waits. wakes are wakes on
// events.SearchQueueChannel, which every commit that appends an event signals, as each save of a document does.
//
// Two builders never take one version, in one process or in two: each passes over a version that another one works on, and
// takes the next oldest. Where every version that waits is taken, it looks again after searchkit.SearchItemsWorkerRetry,
// because nothing says that the other one stopped without its work done.
//
// A version whose words cannot be made is logged and left out for a time that doubles with each further failure, up to
// searchkit.SearchItemsWorkerRetryMax, while the others go on. Until its words are made, a search at a past time makes
// them from its text. While a save would make its own words because too many versions or too much text waits, or one waits
// for too long, one builder logs that each minute.
func RunVersionWords(ctx context.Context, database *store.Store, wakes [VersionWordsBuilders]<-chan struct{}) {
	var builders sync.WaitGroup
	for index, wake := range wakes {
		builders.Go(func() { duty.RunWoken(ctx, versionWordsLoop(database, wake, clock.Real(), index == 0)) })
	}
	builders.Wait()
}

func versionWordsLoop(database *store.Store, wake <-chan struct{}, c clock.Clock, warns bool) duty.WokenLoop {
	builder := &versionWordsBuilder{database: database, clock: c, warns: warns,
		retry: duty.Backoff{First: searchkit.SearchItemsWorkerRetry, Max: searchkit.SearchItemsWorkerRetryMax}}
	return duty.WokenLoop{Wake: wake, MinGap: searchkit.SearchItemsWorkerGap, Clock: c, Pass: builder.pass}
}

type versionWordsBuilder struct {
	database *store.Store
	clock    clock.Clock

	failed      []string
	failedUntil time.Time
	retry       duty.Backoff

	warns  bool
	warned time.Time
}

func (b *versionWordsBuilder) pass(ctx context.Context) time.Time {
	if !b.clock.Now().Before(b.failedUntil) {
		b.failed, b.failedUntil = nil, time.Time{}
	}
	for ctx.Err() == nil {
		waiting, err := b.database.VersionsWithoutWords(ctx, b.failed...)
		if err != nil {
			return b.after(ctx, err)
		}
		b.warn(waiting)
		if waiting.Others == 0 {
			if waiting.Versions == 0 {
				b.retry.Reset()
			}
			return b.failedUntil
		}
		filled, err := b.database.FillVersionWords(ctx, b.failed...)
		switch {
		case err != nil && filled.ID == "":
			return b.after(ctx, err)
		case err != nil:
			b.failedUntil = b.after(ctx, err)
			b.failed = append(b.failed, filled.ID)
		case filled.ID == "":
			return b.clock.Now().Add(searchkit.SearchItemsWorkerRetry)
		}
	}
	return time.Time{}
}

func (b *versionWordsBuilder) after(ctx context.Context, err error) time.Time {
	if ctx.Err() != nil {
		return time.Time{}
	}
	wait := b.retry.Next()
	slog.Error("dispatch: make the search words of a document version", "error", err, "retry", wait)
	return b.clock.Now().Add(wait)
}

func (b *versionWordsBuilder) warn(waiting store.VersionsWithoutWords) {
	now := b.clock.Now()
	if !b.warns || !waiting.Full || now.Sub(b.warned) < versionWordsWarnEvery {
		return
	}
	b.warned = now
	slog.Warn("dispatch: too many document versions wait for their search words, so each save makes its own until they are made",
		"versions", waiting.Versions, "bytes", waiting.Bytes, "oldest", waiting.Oldest)
}
