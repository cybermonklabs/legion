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

const watchNeverEnded = "the watch never ended the read, and its timer, armed again each time it fires, ran the bubble's clock on"

func TestTheWatchEndsAReadItsBoundAfterItsLastProgress(t *testing.T) {
	t.Parallel()
	const bound, step = 2 * time.Minute, 70 * time.Second
	for _, row := range []struct {
		name     string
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

func TestTheWatchCountsAPackThatFinishedBetweenTwoSamples(t *testing.T) {
	t.Parallel()
	const bound, write, fetch = 2 * time.Minute, 7 * time.Second, 5*time.Minute + 31*time.Second
	for _, row := range []struct {
		name    string
		renamed bool
		answer  time.Duration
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

func TestAPackWrittenAheadOfTheClockIsNoProgress(t *testing.T) {
	t.Parallel()
	now := time.Now()
	remembered := &packWatch{bound: time.Minute}
	if at := remembered.arriving(now, now, map[string]packFile{"tmp_pack_x": {at: now.Add(time.Hour), ours: true}}, false); !at.IsZero() {
		t.Errorf("a pack written an hour ahead of the clock answered %s, want the zero time", at)
	}
}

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

func TestAnotherWorktreesFetchHoldsNothingUp(t *testing.T) {
	t.Parallel()
	const bound = 2 * time.Minute
	for _, row := range []struct {
		name  string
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

type fakePacks struct {
	mu      sync.Mutex
	written map[string]packFile
}

func (f *fakePacks) write(name string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.written[name] = packFile{at: at, ours: true}
}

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
