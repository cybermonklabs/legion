package textversions

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// ZWriteEnds runs the pass that writes the ends of the stored versions, and nothing else of the fill: its own batches, rests and pauses, on a database whose texts the tester planted.
func ZWriteEnds(ctx context.Context, db *store.Store, bound int, logger *slog.Logger) (batches, items int, rows int64, took, longest time.Duration, over5 int, err error) {
	c := clock.Real()
	f := NewFiller(db.Pool, nil, c, c.Sleep, 0, versions.HeadForm)
	f.logger = logger
	f.pause = NewPause(NewLoadSignal(db.Pool), bound, c, logger, PauseLines{})
	rate, _ := strconv.ParseInt(os.Getenv("DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND"), 10, 64)
	rate = cmp.Or(rate, 2<<20)
	rest := func(took time.Duration, walBytes int64) time.Duration {
		longest = max(longest, took)
		if took > 5*time.Second {
			over5++
		}
		if os.Getenv("Z_NO_REST") != "" {
			return 0
		}
		return max(took, time.Duration(float64(walBytes)/float64(rate)*float64(time.Second))-took)
	}
	pass, r := newEndsPass(), &runner{fill: f, cfg: Config{EndsRest: rest}}
	if os.Getenv("Z_NO_REST") == "" {
		return 0, 0, 0, 0, 0, 0, errors.New("this form of the pass rests only beside a fill that has read the log, so it is run without rests")
	}
	_, err = r.ends(ctx, pass, 0, time.Time{})
	if err == nil && !pass.done {
		err = errors.New("the batch found the event log reset, so it wrote nothing")
	}
	return pass.batches, pass.versions, pass.rows, c.Now().Sub(pass.began), longest, over5, err
}
