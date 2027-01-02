package documents

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	filePiecesFreshGap  = 250 * time.Millisecond
	filePiecesPauseLook = 30 * time.Second
	filePiecesLeftEvery = time.Minute
)

// RunFilePieces writes the pieces by which the list of long files finds a file, in two lanes until ctx ends, whatever
// store.FileSearch says. The boot starts it in every process whose roles include worker.
//
// The fresh lane writes the files whose text has come since migration 20270102041116, without a pause, so a new file is
// found within seconds also while the fill runs: it runs on each signal of owed, a wake on store.FilePiecesOwedChannel,
// and when a claim or a backoff ends. With nothing owed it holds no timer and sends no statement.
//
// The fill lane writes the files stored before, the newest first, until none is left. The fill lanes of all processes take
// turns at the pace that an operator sets (store.RunFilePiecesFillTurn). A lane that finds the fill paused looks again
// every 30 s. Before it takes a turn it waits for pause, which returns once the database's load allows more work.
func RunFilePieces(ctx context.Context, database *store.Store, pause func(context.Context) error, owed <-chan struct{}) {
	writer := &filePiecesWriter{database: database, pause: pause, clock: clock.Real()}
	var lanes duty.Work
	for _, lane := range []duty.WokenLoop{writer.fresh(owed), writer.fill()} {
		lanes.Go(func() { duty.RunWoken(ctx, lane) })
	}
	lanes.Wait()
}

type filePiecesWriter struct {
	database *store.Store
	pause    func(context.Context) error
	clock    clock.Clock
}

func (w *filePiecesWriter) loop(lane string, wake <-chan struct{}, gap time.Duration, pass func(context.Context) (time.Time, error)) duty.WokenLoop {
	retry := duty.Backoff{First: searchkit.SearchItemsWorkerRetry, Max: searchkit.SearchItemsWorkerRetryMax}
	return duty.WokenLoop{Wake: wake, MinGap: gap, Clock: w.clock, Pass: func(ctx context.Context) time.Time {
		next, err := pass(ctx)
		if err == nil || ctx.Err() != nil {
			retry.Reset()
			return next
		}
		slog.Error("dispatch: a pass over the long files' pieces failed; what it claimed is claimed again once the claim ends", "lane", lane, "error", err)
		return w.clock.Now().Add(retry.Next())
	}}
}

func (w *filePiecesWriter) fresh(owed <-chan struct{}) duty.WokenLoop {
	return w.loop("fresh", owed, filePiecesFreshGap, func(ctx context.Context) (time.Time, error) {
		for {
			wait, owes, err := w.database.FreshFilePiecesDue(ctx)
			if err != nil || !owes {
				return time.Time{}, err
			}
			next := w.clock.Now().Add(wait)
			if wait > 0 {
				return next, nil
			}
			if claimed, err := w.database.WriteFreshFilePieces(ctx); err != nil || !claimed {
				return next, err
			}
		}
	})
}

func (w *filePiecesWriter) fill() duty.WokenLoop {
	var owed, began, saidPaused, saidWaits bool
	var counted time.Time
	return w.loop("fill", nil, 0, func(ctx context.Context) (time.Time, error) {
		if !owed {
			if _, err := w.database.OweFilePiecesOfStoredFiles(ctx); err != nil {
				return time.Time{}, err
			}
			owed = true
		}
		for {
			fill, err := w.database.ReadFilePiecesFill(ctx)
			if err != nil {
				return time.Time{}, err
			}
			now := w.clock.Now()
			if !fill.Owes {
				if began {
					slog.Info("dispatch: the fill of the long files' pieces is done")
				}
				return time.Time{}, nil
			}
			if fill.Paused {
				if !saidPaused {
					slog.Info("dispatch: the fill of the long files' pieces is paused; it runs once file_text_pieces_fill.paused is false")
				}
				saidPaused = true
				return now.Add(filePiecesPauseLook), nil
			}
			saidPaused = false
			if !began || now.Sub(counted) >= filePiecesLeftEvery {
				left, err := w.database.StoredFilePiecesLeft(ctx)
				if err != nil {
					return time.Time{}, err
				}
				line := "dispatch: the fill of the long files' pieces is running"
				if !began {
					line = "dispatch: the fill of the long files' pieces began"
				}
				slog.Info(line, "files_left", left)
				began, counted = true, now
			}
			if fill.WaitsFor != "" && !saidWaits {
				slog.Info("dispatch: the fill of the long files' pieces waits", "waits_for", fill.WaitsFor)
			}
			saidWaits = fill.WaitsFor != ""
			if fill.Due > 0 {
				return now.Add(fill.Due), nil
			}
			if err := w.pause(ctx); err != nil {
				return time.Time{}, err
			}
			if err := w.database.RunFilePiecesFillTurn(ctx); err != nil {
				return time.Time{}, err
			}
		}
	})
}
