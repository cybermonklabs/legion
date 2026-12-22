package leakguard

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// watchNeverEnded is why a row's wait for the watch's end of its read fails. Each wait runs on a
// synctest bubble's clock, where t.Deadline panics, so it is testwait.ReceiveWithin's, bounded by
// testwait.DefaultSpan on that clock: the watch arms its timer again each time it fires, so a read
// it never ended would run the bubble's clock on forever rather than block the bubble.
const watchNeverEnded = "the watch never ended the read, and its timer, armed again each time it fires, ran the bubble's clock on"

// The watch over a read (watchProgress), on the fake clock of a synctest bubble: it ends the read
// exactly its bound after the last progress, and not before, whether the progress is a git's output
// or a pack still arriving. Each row's read makes progress every step for five bounds, then stops.
// The step neither divides the bound nor is a multiple of it, so no progress lands on an instant
// the watch checks, and the last one falls between two checks: a watch that waited a whole bound
// after each check, rather than the rest of the bound from the last progress, ends the read late.
func TestTheWatchEndsAReadItsBoundAfterItsLastProgress(t *testing.T) {
	t.Parallel()
	const bound, step = 2 * time.Minute, 70 * time.Second
	for _, row := range []struct {
		name string
		// progress makes the row's progress once, now; arrived is the last time a pack was written.
		progress func(w *watch, arrived *atomic.Int64)
	}{
		{"a git's output", func(w *watch, _ *atomic.Int64) { w.progressed() }},
		{"a pack still arriving", func(_ *watch, arrived *atomic.Int64) { arrived.Store(time.Now().UnixNano()) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var arrived atomic.Int64
				arriving := func(time.Time, []int) time.Time {
					if at := arrived.Load(); at != 0 {
						return time.Unix(0, at)
					}
					return time.Time{}
				}
				read, stop := watchProgress(context.Background(), bound, arriving)
				defer stop()
				w := watchOf(read)
				began := time.Now()
				var last time.Time
				for time.Since(began) < 5*bound {
					time.Sleep(step)
					if read.Err() != nil {
						t.Fatalf("the watch ended the read by %s after it began, while it made progress every %s", time.Since(began), step)
					}
					row.progress(w, &arrived)
					last = time.Now()
				}
				testwait.ReceiveWithin(t, testwait.DefaultSpan, "the watch's end of the read", watchNeverEnded, read.Done())
				if quiet := time.Since(last); quiet != bound {
					t.Errorf("the watch ended the read %s after its last progress, want its bound, %s", quiet, bound)
				}
				if got := stalledBy(read); got != bound {
					t.Errorf("the read's end names the bound %s, want %s (cause %v)", got, bound, context.Cause(read))
				}
			})
		})
	}
}

// A record with the rules is the guard's own time, however long: the watch does not end the read
// while one is (watch.busyWith), and the bound starts again when it leaves them.
func TestTheWatchNeverEndsAReadWhileARecordIsWithTheRules(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const bound = 2 * time.Minute
		read, stop := watchProgress(context.Background(), bound, nil)
		defer stop()
		err := watchOf(read).busyWith(func() error {
			time.Sleep(3 * bound)
			if read.Err() != nil {
				return fmt.Errorf("the watch ended the read while a record was with the rules: %w", context.Cause(read))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		left := time.Now()
		testwait.ReceiveWithin(t, testwait.DefaultSpan, "the watch's end of the read", watchNeverEnded, read.Done())
		if quiet := time.Since(left); quiet != bound {
			t.Errorf("the watch ended the read %s after the record left the rules, want its bound, %s", quiet, bound)
		}
	})
}

// A read that ends before its bound ends the watch with it (the stop watchProgress answers), and
// its context then names no stall.
func TestTheWatchsStopNamesNoStall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const bound = 2 * time.Minute
		read, stop := watchProgress(context.Background(), bound, nil)
		time.Sleep(bound / 2)
		stop()
		if cause := context.Cause(read); !errors.Is(cause, context.Canceled) || stalledBy(read) != 0 {
			t.Errorf("the stopped read's cause is %v, want context.Canceled and no stall", cause)
		}
	})
}

// A pack that finishes between two of the watch's samples is progress at the sample that finds it
// gone (packWatch.arriving), on the fake clock of a synctest bubble, over a pack directory the row
// keeps. Each row's fetch writes tmp_pack_x every 7 s up to 5 min 29 s, and the pack is whole at
// 5 min 31 s, between the samples at 5 min 30 s and 5 min 35 s (packSampleEvery). A git that
// answers a minute after the pack is whole keeps the read, which then ends a bound after that
// answer. A whole pack nothing answers after ends the read a bound after the sample that found it
// gone, more than a bound after the pack was whole; a pack that stops growing ends it a bound
// after its last write.
func TestTheWatchCountsAPackThatFinishedBetweenTwoSamples(t *testing.T) {
	t.Parallel()
	const bound, write, fetch = 2 * time.Minute, 7 * time.Second, 5*time.Minute + 31*time.Second
	for _, row := range []struct {
		name    string
		renamed bool
		// answer is how long after the pack is whole the git that asked for it answers, and 0
		// where it never does.
		answer time.Duration
	}{
		{"a whole pack, then an answer a minute later", true, time.Minute},
		{"a whole pack nothing answers after", true, 0},
		{"a pack that stops growing", false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				packs := &fakePacks{written: map[string]packFile{}}
				read, stop := watchProgress(context.Background(), bound, packs.arriving(bound))
				defer stop()
				began := time.Now()
				var lastWrite time.Time
				for time.Since(began)+write <= fetch {
					time.Sleep(write)
					if read.Err() != nil {
						t.Fatalf("the watch ended the read %s after it began, while its pack still arrived", time.Since(began))
					}
					lastWrite = time.Now()
					packs.write("tmp_pack_x", lastWrite)
				}
				time.Sleep(fetch - time.Since(began))
				whole := time.Now()
				if row.renamed {
					packs.remove("tmp_pack_x")
				}
				switch {
				case row.answer > 0:
					time.Sleep(row.answer)
					if read.Err() != nil {
						t.Fatalf("the watch ended the read %s after the pack was whole, before the git that asked for it answered %s after", time.Since(whole), row.answer)
					}
					watchOf(read).progressed()
					answered := time.Now()
					testwait.ReceiveWithin(t, testwait.DefaultSpan, "the watch's end of the read", watchNeverEnded, read.Done())
					if quiet := time.Since(answered); quiet != bound {
						t.Errorf("the watch ended the read %s after the answer, want its bound, %s", quiet, bound)
					}
				case row.renamed:
					testwait.ReceiveWithin(t, testwait.DefaultSpan, "the watch's end of the read", watchNeverEnded, read.Done())
					if ended := time.Since(whole); ended <= bound {
						t.Errorf("the watch ended the read %s after the pack was whole, want more than its bound, %s: the sample that finds the pack gone starts the bound again", ended, bound)
					}
				default:
					testwait.ReceiveWithin(t, testwait.DefaultSpan, "the watch's end of the read", watchNeverEnded, read.Done())
					if quiet := time.Since(lastWrite); quiet != bound {
						t.Errorf("the watch ended the read %s after the pack's last write, want its bound, %s", quiet, bound)
					}
				}
			})
		})
	}
}

// A pack whose time is ahead of the clock says nothing (packWatch.arriving): a file written on a
// machine whose clock runs ahead of this one's would otherwise hold the watch until that time.
func TestAPackWrittenAheadOfTheClockIsNoProgress(t *testing.T) {
	t.Parallel()
	now := time.Now()
	remembered := &packWatch{bound: time.Minute}
	if at := remembered.arriving(now, now, map[string]packFile{"tmp_pack_x": {at: now.Add(time.Hour), ours: true}}, false); !at.IsZero() {
		t.Errorf("a pack written an hour ahead of the clock answered %s, want the zero time", at)
	}
}

// A pack that stays without growing is no progress (packWatch.arriving): an ask after it answers
// its last write, not the ask's own time, though the ask before found it written within the bound.
func TestAPackThatStaysWithoutGrowingIsNoProgress(t *testing.T) {
	t.Parallel()
	const bound = 2 * time.Minute
	began := time.Now()
	written := map[string]packFile{"tmp_pack_x": {at: began.Add(-10 * time.Second), ours: true}}
	remembered := &packWatch{bound: bound}
	remembered.arriving(began, began, written, false)
	if at := remembered.arriving(began.Add(bound), began, written, false); !at.Equal(written["tmp_pack_x"].at) {
		t.Errorf("a pack last written at %s and still there answered %s, want its last write", written["tmp_pack_x"].at, at)
	}
}

// index-pack closes a whole pack before it writes the pack's .promisor and renames it, so a sample
// can find a pack of the read's own still there and held by no process (packWatch.arriving): it
// stays the read's, at the last write a sample found it held at, though its file says a later
// time, and the sample that finds it gone answers its own time.
func TestAPackItsWriterClosedBeforeItsRenameStillCounts(t *testing.T) {
	t.Parallel()
	const bound = 2 * time.Minute
	began := time.Now()
	held := began.Add(-time.Second)
	remembered := &packWatch{bound: bound}
	remembered.arriving(began, began, map[string]packFile{"tmp_pack_x": {at: held, ours: true}}, false)
	closed := began.Add(packSampleEvery)
	if at := remembered.arriving(closed, began, map[string]packFile{"tmp_pack_x": {at: closed.Add(-time.Second)}}, false); !at.Equal(held) {
		t.Errorf("a pack of the read's own, closed and still there, answered %s, want the last write a sample found it held at, %s", at, held)
	}
	gone := closed.Add(packSampleEvery)
	if at := remembered.arriving(gone, began, map[string]packFile{}, false); !at.Equal(gone) {
		t.Errorf("the sample that finds the closed pack gone answered %s, want its own time, %s", at, gone)
	}
}

// A sample that cannot tell which packs are the read's, as where /proc cannot be read, counts every
// pack (packWatch.arriving), but makes none the read's own: once a sample can tell, a pack it alone
// counted and no process of the read holds is no progress, and its end gives no credit.
func TestAPackCountedWhileProcCouldNotBeReadIsNotTheReads(t *testing.T) {
	t.Parallel()
	const bound = 2 * time.Minute
	began := time.Now()
	foreign := map[string]packFile{"tmp_pack_foreign": {at: began.Add(-time.Second)}}
	remembered := &packWatch{bound: bound}
	if at := remembered.arriving(began, began, foreign, true); !at.Equal(foreign["tmp_pack_foreign"].at) {
		t.Errorf("a sample that could not tell the read's packs answered %s, want the pack's last write, %s", at, foreign["tmp_pack_foreign"].at)
	}
	if at := remembered.arriving(began.Add(packSampleEvery), began, foreign, false); !at.IsZero() {
		t.Errorf("a sample that could tell, of a pack no process of the read holds, answered %s, want the zero time", at)
	}
	if at := remembered.arriving(began.Add(2*packSampleEvery), began, map[string]packFile{}, false); !at.IsZero() {
		t.Errorf("the sample that finds that pack gone answered %s, want the zero time: the pack was never the read's", at)
	}
}

// A pack of the read's own that keeps growing while a sample cannot tell which packs are the
// read's, as where the open files of a process of the read's cannot be read, counts at its newer
// write at that sample (packWatch.arriving), or the watch would stop a fetch still receiving. Once
// a sample can tell again and no process of the read holds it, it counts at the last write a sample
// found it held at, not the newer one.
func TestAPackOfTheReadsOwnGrowingWhileProcCannotBeReadCountsItsNewWrites(t *testing.T) {
	t.Parallel()
	const bound = 2 * time.Minute
	began := time.Now()
	held := began.Add(-time.Second)
	remembered := &packWatch{bound: bound}
	remembered.arriving(began, began, map[string]packFile{"tmp_pack_x": {at: held, ours: true}}, false)
	fallback := began.Add(packSampleEvery)
	grown := fallback.Add(-time.Second)
	if at := remembered.arriving(fallback, began, map[string]packFile{"tmp_pack_x": {at: grown}}, true); !at.Equal(grown) {
		t.Errorf("a pack of the read's own written at %s, at a sample that could not tell the read's packs, answered %s, want that write", grown, at)
	}
	readable := fallback.Add(packSampleEvery)
	if at := remembered.arriving(readable, began, map[string]packFile{"tmp_pack_x": {at: readable.Add(-time.Second)}}, false); !at.Equal(held) {
		t.Errorf("that pack, held by no process of the read at a sample that could tell, answered %s, want the last write a sample found it held at, %s", at, held)
	}
}

// In an object store several worktrees share, other worktrees' fetches write tmp_pack_* files of
// their own (packsArriving), and none is progress of the read's (packWatch.arriving), however long
// it lives: a read that makes no progress of its own ends its bound after it began. A blobless
// clone of 45 worktrees made 144 such files in 15 minutes, a median life of 0.5 s; one row starts a
// foreign fetch every 6 s that lives 0.5 s, about the instant 6 s after the last, so the samples at
// 30 s, 1 min, 1 min 30 s and 2 min each find one, and the sample after finds it gone. The other
// row's foreign fetch lives 5 minutes, written every 2 s, longer than a pack must live for two
// samples to find it. Each fetch stops at 10 minutes, so a watch that counted it still ends.
func TestAnotherWorktreesFetchHoldsNothingUp(t *testing.T) {
	t.Parallel()
	const bound = 2 * time.Minute
	for _, row := range []struct {
		name string
		// fetch writes foreign fetches into packs until began plus 10 minutes, or read's end.
		fetch func(packs *fakePacks, read context.Context, began time.Time)
	}{
		{"a fetch of 0.5 s every 6 s", func(packs *fakePacks, read context.Context, began time.Time) {
			const every, lives = 6 * time.Second, 500 * time.Millisecond
			for i := 1; time.Since(began) < 10*time.Minute; i++ {
				select {
				case <-read.Done():
					return
				case <-time.After(time.Until(began.Add(time.Duration(i)*every - lives/2))):
				}
				name := fmt.Sprintf("tmp_pack_foreign%d", i)
				packs.writeForeign(name, time.Now())
				time.Sleep(lives)
				packs.remove(name)
			}
		}},
		{"a fetch of 5 minutes", func(packs *fakePacks, read context.Context, began time.Time) {
			for time.Since(began) < 5*time.Minute {
				packs.writeForeign("tmp_pack_foreign", time.Now())
				select {
				case <-read.Done():
					return
				case <-time.After(2 * time.Second):
				}
			}
			packs.remove("tmp_pack_foreign")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				packs := &fakePacks{written: map[string]packFile{}}
				began := time.Now()
				read, stop := watchProgress(context.Background(), bound, packs.arriving(bound))
				defer stop()
				fetched := make(chan struct{})
				go func() {
					defer close(fetched)
					row.fetch(packs, read, began)
				}()
				testwait.ReceiveWithin(t, testwait.DefaultSpan, "the watch's end of the read", watchNeverEnded, read.Done())
				ended := time.Since(began)
				testwait.ReceiveWithin(t, testwait.DefaultSpan, "the foreign fetch's stop once the read ended", "the fetch went on writing after the read's end", fetched)
				if ended != bound {
					t.Errorf("the watch ended the read %s after it began, want its bound, %s: another worktree's fetch is no progress of the read's", ended, bound)
				}
			})
		})
	}
}

// A read whose pack directory holds only tmp_pack_* files written before it began, packs an
// earlier fetch left, ends its bound after it began: an old pack holds nothing up.
func TestTheWatchEndsAReadWhosePacksAreOld(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const bound = 2 * time.Minute
		packs := &fakePacks{written: map[string]packFile{}}
		packs.write("tmp_pack_left", time.Now().Add(-time.Hour))
		began := time.Now()
		read, stop := watchProgress(context.Background(), bound, packs.arriving(bound))
		defer stop()
		testwait.ReceiveWithin(t, testwait.DefaultSpan, "the watch's end of the read", watchNeverEnded, read.Done())
		if quiet := time.Since(began); quiet != bound {
			t.Errorf("the watch ended the read %s after it began, want its bound, %s", quiet, bound)
		}
	})
}

// The packs a sample found arriving are forgotten once the read makes progress of its own
// (packWatch.arriving): a pack gone after that progress finished in the stretch the progress
// ended, and starts no bound again. The row's pack is written every 7 s up to 1 min 59 s, and
// samples find it; at 2 min 31 s, between two samples, the read makes progress and the pack is
// gone; the read ends a bound after that progress, not a bound after the next sample.
func TestTheWatchForgetsAPackOnOtherProgress(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const bound, write = 2 * time.Minute, 7 * time.Second
		packs := &fakePacks{written: map[string]packFile{}}
		began := time.Now()
		read, stop := watchProgress(context.Background(), bound, packs.arriving(bound))
		defer stop()
		for time.Since(began)+write < bound {
			time.Sleep(write)
			packs.write("tmp_pack_x", time.Now())
		}
		time.Sleep(bound + 31*time.Second - time.Since(began))
		if read.Err() != nil {
			t.Fatalf("the watch ended the read %s after it began, while its pack arrived", time.Since(began))
		}
		watchOf(read).progressed()
		progressed := time.Now()
		packs.remove("tmp_pack_x")
		testwait.ReceiveWithin(t, testwait.DefaultSpan, "the watch's end of the read", watchNeverEnded, read.Done())
		if quiet := time.Since(progressed); quiet != bound {
			t.Errorf("the watch ended the read %s after its progress, want its bound, %s", quiet, bound)
		}
	})
}

// The watch samples the pack directory every packSampleEvery while the read runs, not only when
// its bound runs out, so it counts a pack that appears after the read's last progress and is
// whole just before the bound: a lazy fetch that starts a minute after the read began, grows, and
// is whole half a second before the bound, after which the git that asked for it compares what it
// fetched for a second and answers. A watch that sampled only at the bound would find no pack then
// and stop the read half a second before that answer. The read ends a bound after the answer.
func TestTheWatchCountsAPackThatFinishesJustBeforeTheBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const bound, write = 2 * time.Minute, 7 * time.Second
		packs := &fakePacks{written: map[string]packFile{}}
		began := time.Now()
		read, stop := watchProgress(context.Background(), bound, packs.arriving(bound))
		defer stop()
		time.Sleep(time.Minute)
		whole := began.Add(bound - 500*time.Millisecond)
		for time.Now().Before(whole) {
			packs.write("tmp_pack_x", time.Now())
			time.Sleep(min(write, time.Until(whole)))
		}
		packs.remove("tmp_pack_x")
		time.Sleep(time.Second)
		if read.Err() != nil {
			t.Fatalf("the watch ended the read %s after it began, before the git that asked for the pack answered a second after it was whole: %v", time.Since(began), context.Cause(read))
		}
		watchOf(read).progressed()
		answered := time.Now()
		testwait.ReceiveWithin(t, testwait.DefaultSpan, "the watch's end of the read", watchNeverEnded, read.Done())
		if quiet := time.Since(answered); quiet != bound {
			t.Errorf("the watch ended the read %s after the answer, want its bound, %s", quiet, bound)
		}
	})
}

// fakePacks is a pack directory a synctest row keeps, its tmp_pack_* files, when each was last
// written and whether it is the read's own, which arriving reads through a packWatch as a push's
// directory is read (packsArriving).
type fakePacks struct {
	mu      sync.Mutex
	written map[string]packFile
}

// write writes a pack of the read's own, as its fetch's index-pack would.
func (f *fakePacks) write(name string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.written[name] = packFile{at: at, ours: true}
}

// writeForeign writes a pack another worktree's fetch holds.
func (f *fakePacks) writeForeign(name string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.written[name] = packFile{at: at}
}

func (f *fakePacks) remove(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.written, name)
}

func (f *fakePacks) arriving(bound time.Duration) func(progressed time.Time, groups []int) time.Time {
	remembered := &packWatch{bound: bound}
	return func(progressed time.Time, _ []int) time.Time {
		f.mu.Lock()
		written := maps.Clone(f.written)
		f.mu.Unlock()
		return remembered.arriving(time.Now(), progressed, written, false)
	}
}
