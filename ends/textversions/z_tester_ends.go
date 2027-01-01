package textversions

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// ZWriteEnds runs the pass that writes the ends of the stored versions, and nothing else of the fill: its own batches, rests and pauses, on a database whose texts the tester planted.
func ZWriteEnds(ctx context.Context, db *store.Store, bound int, logger *slog.Logger) (batches, items int, rows int64, took, longest time.Duration, over5 int, err error) {
	c := clock.Real()
	f := newFiller(db.Pool, nil, c, 0, versions.HeadForm)
	f.logger = logger
	f.pause = (&pauser{signal: NewLoadSignal(db.Pool), bound: bound, clock: c, logger: logger}).waitUntilBelowBound
	sleep := f.rest
	f.rest = func(ctx context.Context, took time.Duration) error {
		longest = max(longest, took)
		if took > 5*time.Second {
			over5++
		}
		if os.Getenv("Z_NO_REST") != "" {
			return nil
		}
		return sleep(ctx, took)
	}
	pass := newEndsPass()
	_, err = (&runner{fill: f}).ends(ctx, pass, time.Time{})
	if err == nil && !pass.done {
		err = errors.New("the batch found the event log reset, so it wrote nothing")
	}
	return pass.batches, pass.versions, pass.rows, c.Now().Sub(pass.began), longest, over5, err
}
