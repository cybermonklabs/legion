package api

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// meaningCodesFillLease names the lease the meaning codes fill runs under, so one process of a roll
// fills and the other skips: two would walk the same keys, each batch of the second skipping the
// rows the first holds and coding nothing the first had not. Lower case and hyphenated, as every
// other lease name is (they are listed in store.LeasePoolSize's comment).
const meaningCodesFillLease = "meaning-codes-fill"

// meaningCodesFillRetry is how long a process waits before trying again after a try that did not
// finish the fill: one that found the lease held, failed, or stopped at a set an operator paused.
// A minute, so an unpause starts the fill within a minute, at one take of the lease and one read of
// the registry a minute while a set stays paused.
const meaningCodesFillRetry = time.Minute

// meaningCodesFillProgressEvery is how often a running fill says where it has got to.
const meaningCodesFillProgressEvery = 30 * time.Second

// errMeaningCodesFillStopped is a pass that stopped at a set it may not fill now - paused by an
// operator, or past its passes (store.ErrMeaningCodesPassesSpent) - with every other set done or
// stopped too: the loop tries again without a failure line (fillLoop.stopped).
var errMeaningCodesFillStopped = errors.New("the meaning codes fill stopped at a set it may not fill now")

// MeaningCodesPacing is how fast the meaning codes fill writes. After each batch it sleeps the
// longer of the two waits each bound asks for: Duty is the share of the fill's own time it spends
// in batches, so a batch of elapsed e is followed by e × (1/Duty − 1); WALBytesPerSecond caps the
// write-ahead log it lets the cluster write, so a batch that measured w bytes is followed by
// w / WALBytesPerSecond − e.
type MeaningCodesPacing struct {
	Duty              float64
	WALBytesPerSecond int64
}

// DefaultMeaningCodesPacing is the pacing with neither setting set: a quarter of the fill's time
// in batches, and 2 MiB of write-ahead log a second.
var DefaultMeaningCodesPacing = MeaningCodesPacing{Duty: 0.25, WALBytesPerSecond: 2 << 20}

// MeaningCodesMinDuty is the least duty cmd/dispatch accepts: a batch is then followed by 999 times
// its own time, and a smaller duty asks for sleeps no slower fill needs.
const MeaningCodesMinDuty = 0.001

// pause is the sleep after a batch that took elapsed and measured walBytes. Each wait is worked
// out in floating point and held to the longest time.Duration, so a wait too long to represent is
// that longest wait rather than a wrapped negative one that max would drop.
func (p MeaningCodesPacing) pause(elapsed time.Duration, walBytes int64) time.Duration {
	byDuty := durationOf(float64(elapsed) * (1/p.Duty - 1))
	byWAL := durationOf(float64(walBytes)/float64(p.WALBytesPerSecond)*float64(time.Second) - float64(elapsed))
	return max(byDuty, byWAL, 0)
}

// durationOf is nanoseconds as a time.Duration, the longest one where nanoseconds is more.
func durationOf(nanoseconds float64) time.Duration {
	if nanoseconds >= math.MaxInt64 {
		return math.MaxInt64
	}
	return time.Duration(nanoseconds)
}

// RunMeaningCodesFill makes the meaning codes fill (store.FillMeaningCodes) of every vector set
// whose codes are not done, under meaningCodesFillLease, and keeps trying until every set is done,
// whichever process finishes it. The boot starts it in the background
// (cmd/dispatch/startup_store_loops.go). A set an operator paused writes nothing: the pass stops
// at it, and the next try, a minute later, reads the row again. The first fill of a deployment's
// current set starts paused, and its row refuses to unpause until a backup is recorded (store
// migration 20261210033017).
//
// The loop is runLeasedFill's (api/leased_fill.go), for the reasons it gives. It stops for good on
// the registry not being there to read (store.ErrMeaningCodesProgressGone).
func RunMeaningCodesFill(ctx context.Context, database *store.Store, leases duty.Leases, pacing MeaningCodesPacing) {
	runMeaningCodesFillOn(ctx, clock.Real(), leases, &meaningCodesFill{
		clock:  clock.Real(),
		pacing: pacing,
		sets:   database.MeaningCodeSetsToFill,
		batch:  database.FillMeaningCodes,
		done:   database.MeaningCodesFillDone,
	})
}

// runMeaningCodesFillOn is RunMeaningCodesFill with its waits on c and its passes made by fill.
func runMeaningCodesFillOn(ctx context.Context, c clock.Clock, leases duty.Leases, fill *meaningCodesFill) {
	runLeasedFill(ctx, c, leases, meaningCodesFillLease, fillLoop{
		fill:           fill.pass,
		done:           fill.done,
		retry:          meaningCodesFillRetry,
		gone:           store.ErrMeaningCodesProgressGone,
		stopped:        errMeaningCodesFillStopped,
		table:          "meaning_codes_sets",
		failedLine:     "dispatch: the meaning codes fill failed",
		doneFailedLine: "dispatch: reading whether the meaning codes fill is done failed",
		goneLine:       "dispatch: the meaning codes fill has no registry to record its place in, so this process will not try to fill again",
	})
}

// meaningCodesFill is one process's meaning codes fill: its clock, its pacing, and the store's
// reads and batch, which a test replaces.
type meaningCodesFill struct {
	clock  clock.Clock
	pacing MeaningCodesPacing
	sets   func(context.Context) ([]store.MeaningCodeSetFill, error)
	batch  func(context.Context, store.MeaningCodeSet) (store.MeaningFillProgress, error)
	done   func(context.Context) (bool, error)
	// said is what this process last said of each set it stopped at, so it says it once, not at
	// every try.
	said map[string]string
}

// pass fills every set not done that it may fill now, one after another, and answers the codes it
// wrote; a pass that stopped at a set it may not fill now answers errMeaningCodesFillStopped once
// every other set is done.
func (f *meaningCodesFill) pass(ctx context.Context) (int64, error) {
	sets, err := f.sets(ctx)
	if err != nil {
		return 0, err
	}
	var coded int64
	stopped := false
	for _, set := range sets {
		if set.Paused {
			f.sayOnce(set.Set.Suffix, "paused", func() {
				slog.Info("dispatch: the meaning codes fill of a set is paused; it starts once the set's row is unpaused",
					"set", set.Set.Suffix, "phase", set.Phase, "requires_backup", set.RequiresBackup,
					"backup_recorded", set.BackupRef != "")
			})
			stopped = true
			continue
		}
		if set.Phase != store.MeaningCodesPhaseFill && set.Sweeps >= store.MeaningCodesMaxSweeps {
			f.sayOnce(set.Set.Suffix, "spent", func() {
				slog.Error("dispatch: the meaning codes fill stopped at a set whose passes are spent; setting its sweeps back to 0 tries again",
					"set", set.Set.Suffix, "phase", set.Phase, "passes", set.Sweeps)
			})
			stopped = true
			continue
		}
		written, err := f.fillSet(ctx, set)
		coded += written
		switch {
		case errors.Is(err, store.ErrMeaningCodesFillPaused):
			stopped = true
		case errors.Is(err, store.ErrMeaningCodesPassesSpent):
			f.sayOnce(set.Set.Suffix, "spent", func() {
				slog.Error("dispatch: the meaning codes fill stopped at a set whose passes are spent; setting its sweeps back to 0 tries again",
					"set", set.Set.Suffix, "error", err)
			})
			stopped = true
		case err != nil:
			return coded, err
		}
	}
	if stopped {
		return coded, errMeaningCodesFillStopped
	}
	return coded, nil
}

// sayOnce runs say unless this process already said what for set.
func (f *meaningCodesFill) sayOnce(set, what string, say func()) {
	if f.said == nil {
		f.said = map[string]string{}
	}
	if f.said[set] == what {
		return
	}
	f.said[set] = what
	say()
}

// fillSet runs set's batches until its row reads done, sleeping between them as the pacing asks,
// and answers the codes it wrote. It says when it begins, every meaningCodesFillProgressEvery with
// what it did since and the write-ahead log and duty it kept, and when the set is done.
func (f *meaningCodesFill) fillSet(ctx context.Context, set store.MeaningCodeSetFill) (int64, error) {
	delete(f.said, set.Set.Suffix)
	started := f.clock.Now()
	slog.Info("dispatch: the meaning codes fill began a set", "set", set.Set.Suffix, "phase", set.Phase, "kind", set.Kind,
		"from_id", set.ID, "duty", f.pacing.Duty, "wal_bytes_per_second", f.pacing.WALBytesPerSecond)
	var coded, deleted, batches int64
	var sinceWAL int64
	var sinceWork time.Duration
	said := started
	for {
		start := f.clock.Now()
		progress, err := f.batch(ctx, set.Set)
		elapsed := f.clock.Now().Sub(start)
		if err != nil {
			return coded, err
		}
		batches++
		coded += progress.Coded
		deleted += progress.Deleted
		sinceWAL += progress.WALBytes
		sinceWork += elapsed
		if progress.Phase == store.MeaningCodesPhaseDone {
			slog.Info("dispatch: the meaning codes fill finished a set", "set", set.Set.Suffix, "coded", coded,
				"deleted", deleted, "batches", batches, "duration", f.clock.Now().Sub(started))
			return coded, nil
		}
		if now := f.clock.Now(); now.Sub(said) >= meaningCodesFillProgressEvery {
			span := now.Sub(said)
			slog.Info("dispatch: the meaning codes fill is coding", "set", set.Set.Suffix, "phase", progress.Phase,
				"kind", progress.Kind, "coded", coded, "deleted", deleted, "left", progress.Left, "batches", batches,
				"wal_bytes_per_second", int64(float64(sinceWAL)/span.Seconds()), "duty", sinceWork.Seconds()/span.Seconds(),
				"paused", false)
			said, sinceWAL, sinceWork = now, 0, 0
		}
		if err := f.clock.Sleep(ctx, f.pacing.pause(elapsed, progress.WALBytes)); err != nil {
			return coded, err
		}
	}
}
