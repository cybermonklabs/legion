//go:build linux

package launcher

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func walkTree(t *testing.T, at time.Time) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{
		"scratch/tmp", "scratch/cache", "scratch/bun",
		"go/build", "go/mod",
		"uv/cache", "uv/python",
		"workspaces/cybermonklabs",
	} {
		mkdirFixture(t, filepath.Join(root, dir))
		writeAged(t, filepath.Join(root, dir, "one"), at)
	}
	mkdirFixture(t, filepath.Join(root, "archive"))
	writeAged(t, filepath.Join(root, "archive", "issue.json"), at)
	writeAged(t, filepath.Join(root, "lost+found.txt"), at)
	return root
}

func walkOf(root string, clock *fakeClock, ticks *fakeTicks, measure func(walkTurn, *dirHandle, string, time.Time) measured) sizeWalk {
	return sizeWalk{root: root, freeable: freeableTargets(root, rebasedRoots(root)), now: clock.now, after: ticks.make, budget: volumeWalkBudget, measure: measure}
}

func TestTheWalkMeasuresTwoLevelsUnderTheRootInItsOwnOrder(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := walkTree(t, clock.at.Add(-2*time.Hour))
	result := walkOf(root, clock, &fakeTicks{}, measureTree).run(context.Background())

	want := []string{
		"scratch/tmp", "go/build", "scratch/cache", "scratch/bun",
		"archive", "go/mod", "lost+found.txt", "uv/cache", "uv/python", "workspaces/cybermonklabs",
	}
	var got []string
	for _, size := range result.Sizes {
		got = append(got, filepath.ToSlash(size.Path[len(root)+1:]))
	}
	if !slices.Equal(got, want) {
		t.Errorf("the walk measured\n%v\nwant\n%v", got, want)
	}
	if result.Partial || len(result.Missing) > 0 {
		t.Errorf("the walk of a readable tree is partial (%t) and missing %v, want neither", result.Partial, result.Missing)
	}
	if !result.At.Equal(clock.at) {
		t.Errorf("the walk was made at %s, want the clock's %s", result.At, clock.at)
	}
	files := 0
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		files++
		under := 0
		for _, size := range result.Sizes {
			if path == size.Path || filepath.Dir(path) == size.Path || len(path) > len(size.Path) && path[:len(size.Path)+1] == size.Path+"/" {
				under++
			}
		}
		if under != 1 {
			t.Errorf("%s is under %d of the directories the walk measured, want exactly 1", path, under)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("the tree holds no file at all, so the case accounts for nothing")
	}
	if wantSizes := wholeSizes(t, root); !slices.Equal(result.Sizes, wantSizes) {
		t.Errorf("the walk measured\n%+v\nwant the files' allocated bytes:\n%+v", result.Sizes, wantSizes)
	}
}

func endShare(t *testing.T, clock *fakeClock, ticks *fakeTicks, ctx walkTurn) {
	t.Helper()
	newest := ticks.count() - 1
	clock.advance(ticks.periodOf(newest))
	if !ticks.offer(t, newest, waitBound(t)) {
		t.Error("the walk is not waiting on the time of the path it measures: nothing took the tick")
	}
	awaitClosed(t, ctx.of.share.Done(), "the end of the path's share")
	ctx.rest()
}

func wholeSizes(t *testing.T, root string) []shimwire.LauncherVolumeSize {
	t.Helper()
	var sizes []shimwire.LauncherVolumeSize
	for _, file := range []struct{ target, name string }{
		{"scratch/tmp", "one"}, {"go/build", "one"}, {"scratch/cache", "one"}, {"scratch/bun", "one"},
		{"archive", "issue.json"}, {"go/mod", "one"}, {"lost+found.txt", ""},
		{"uv/cache", "one"}, {"uv/python", "one"}, {"workspaces/cybermonklabs", "one"},
	} {
		target := filepath.Join(root, file.target)
		allocated := allocatedWalkFileBytes(t, filepath.Join(target, file.name))
		sizes = append(sizes, shimwire.LauncherVolumeSize{Path: target, Bytes: allocated, BytesOverHour: allocated})
	}
	return sizes
}

func TestWhatASweepCanFreeHasItsSizeWhenAnotherPathTakesMoreThanTheWholeBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, slow string }{
		{"a path beside the ones a sweep can free", "aaa/files"},
		{"a path in the directory of the ones a sweep can free", "scratch/aaa"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := newFakeClock()
			root := walkTree(t, clock.at.Add(-2*time.Hour))
			slow := filepath.Join(root, tc.slow)
			mkdirFixture(t, slow)
			writeAged(t, filepath.Join(slow, "one"), clock.at.Add(-2*time.Hour))
			ticks := &fakeTicks{}
			result := walkOf(root, clock, ticks, func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
				out := measureTree(ctx, dir, name, at)
				if name != filepath.Base(slow) {
					return out
				}
				endShare(t, clock, ticks, ctx)
				if !ticks.offer(t, 0, waitBound(t)) {
					t.Error("the walk is not waiting on its budget: nothing took the tick")
				}
				<-ctx.Done()
				out.cut = true
				return out
			}).run(context.Background())

			want := wholeSizes(t, root)
			at := slices.IndexFunc(want[4:], func(size shimwire.LauncherVolumeSize) bool { return size.Path > slow }) + 4
			allocated := allocatedWalkFileBytes(t, filepath.Join(slow, "one"))
			want = slices.Insert(want, at, shimwire.LauncherVolumeSize{Path: slow, Bytes: allocated, BytesOverHour: allocated, Refused: restUncounted, Refusals: 1})
			if !slices.Equal(result.Sizes, want) {
				t.Errorf("the walk measured\n%+v\nwant each path whole but the slow one, which is cut short with the bytes it had counted:\n%+v", result.Sizes, want)
			}
			if result.Partial || len(result.Missing) != 0 {
				t.Errorf("the walk is partial (%t) and names %+v as unmeasured, want neither: it reached every path", result.Partial, result.Missing)
			}
		})
	}
}

func TestAPathGoesOnInTheTimeThatIsLeftWhereItsShareEnded(t *testing.T) {
	t.Parallel()
	for _, slow := range []string{"scratch/tmp", "archive"} {
		t.Run(slow, func(t *testing.T) {
			t.Parallel()
			clock := newFakeClock()
			root := walkTree(t, clock.at.Add(-2*time.Hour))
			ticks := &fakeTicks{}
			var order []string
			result := walkOf(root, clock, ticks, func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
				order = append(order, name)
				out := measureTree(ctx, dir, name, at)
				if name == filepath.Base(slow) {
					endShare(t, clock, ticks, ctx)
					if ctx.Err() != nil {
						out.cut = true
						return out
					}
					order = append(order, name+" goes on")
				}
				return out
			}).run(context.Background())

			if want := wholeSizes(t, root); !slices.Equal(result.Sizes, want) || result.Partial || len(result.Missing) != 0 {
				t.Errorf("the walk is partial (%t), names %+v as unmeasured and measured\n%+v\nwant each path whole:\n%+v", result.Partial, result.Missing, result.Sizes, want)
			}
			if len(order) != 11 || order[10] != filepath.Base(slow)+" goes on" {
				t.Errorf("the walk measured in the order %q, want each path once and then the rest of %s", order, slow)
			}
		})
	}
}

func TestMeasuringGoesOnWithTheEntryAfterTheLastOneCounted(t *testing.T) {
	t.Parallel()
	const files = 5
	root := t.TempDir()
	var allocated int64
	for at := range files {
		path := filepath.Join(root, "uv", "cache", strconv.Itoa(at))
		sizedFile(t, path, 1, time.Now())
		allocated += allocatedWalkFileBytes(t, path)
	}
	held, err := openVolumeDir(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	over, end := context.WithCancel(context.Background())
	end()
	m := &measuring{target: walkTarget{child: "uv", inside: "cache"}, share: over}
	sizeWalk{root: root, measure: measureTree}.begin(context.Background(), held, m, time.Now())
	t.Cleanup(m.end)

	rests := 0
	for _, more := m.next(); more; _, more = m.next() {
		rests++
	}

	if rests != files || m.out.size.Bytes != allocated || m.out.cut {
		t.Errorf("a path of %d files whose share is always over rested %d times and holds %+v, want a rest before each file and %d allocated bytes", files, rests, m.out, allocated)
	}
}

func TestAPathThatIsCutShortStaysInTheReportBesideFiftyLargerOnes(t *testing.T) {
	t.Parallel()
	var result walkResult
	cut := shimwire.LauncherVolumeSize{Path: "/legion/cut", Bytes: 1, Refused: restUncounted, Refusals: 1}
	result.keep(cut)
	for at := range shimwire.VolumeReportSizes + 5 {
		result.keep(shimwire.LauncherVolumeSize{Path: "/legion/" + strconv.Itoa(at), Bytes: int64(100 + at)})
	}
	if len(result.Sizes) != shimwire.VolumeReportSizes || result.Sizes[0] != cut || result.PartlyOmitted != 0 || result.SizesOmitted != 6 {
		t.Errorf("the walk keeps %d sizes and leaves %d out, %d of them read in part; the first is %+v, want the one that was cut short", len(result.Sizes), result.SizesOmitted, result.PartlyOmitted, result.Sizes[0])
	}
}

func TestAPathASweepCanFreeThatAppearsDuringTheWalkHasItsSize(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	root := walkTree(t, clock.at.Add(-2*time.Hour))
	want := pathsOf(wholeSizes(t, root))
	build, moved := filepath.Join(root, "go", "build"), filepath.Join(root, "moved")
	if err := os.Rename(build, moved); err != nil {
		t.Fatal(err)
	}
	result := walkOf(root, clock, &fakeTicks{}, func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
		if name == "tmp" {
			if err := os.Rename(moved, build); err != nil {
				t.Error(err)
			}
		}
		return measureTree(ctx, dir, name, at)
	}).run(context.Background())

	paths := pathsOf(result.Sizes)
	slices.Sort(paths)
	slices.Sort(want)
	if !slices.Equal(paths, want) || len(result.Missing) != 0 {
		t.Errorf("the walk measured %v and names %+v as unmeasured, want the build cache that came back among %v", paths, result.Missing, want)
	}
}

func TestAPathThatRestsGoesOnBesideALastPathThatNeverEnds(t *testing.T) {
	t.Parallel()
	for _, rested := range []string{"scratch/tmp", "archive"} {
		t.Run(rested, func(t *testing.T) {
			t.Parallel()
			clock := newFakeClock()
			root := walkTree(t, clock.at.Add(-2*time.Hour))
			ticks := &fakeTicks{}
			seen := 0
			result := walkOf(root, clock, ticks, func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
				hasShare := ticks.count() > seen
				seen = ticks.count()
				out := measureTree(ctx, dir, name, at)
				switch name {
				case filepath.Base(rested):
					endShare(t, clock, ticks, ctx)
					out.cut = ctx.Err() != nil
				case "cybermonklabs":
					if hasShare {
						endShare(t, clock, ticks, ctx)
					}
					if !ticks.offer(t, 0, waitBound(t)) {
						t.Error("the walk is not waiting on its budget: nothing took the tick")
					}
					<-ctx.Done()
					out.cut = true
				}
				return out
			}).run(context.Background())

			want := wholeSizes(t, root)
			want[len(want)-1].Refused, want[len(want)-1].Refusals = restUncounted, 1
			if !slices.Equal(result.Sizes, want) {
				t.Errorf("the walk measured\n%+v\nwant each path whole but the last one, which never ends:\n%+v", result.Sizes, want)
			}
		})
	}
}

func TestAPathThatRestsGoesOnBesideAListingThatIsNotOver(t *testing.T) {
	t.Parallel()
	const children = 2000
	clock := newFakeClock()
	root := walkTree(t, clock.at.Add(-2*time.Hour))
	for at := range children {
		mkdirFixture(t, filepath.Join(root, fmt.Sprintf("many-%04d", at), "inner"))
	}
	ticks := &fakeTicks{}
	const budgetAndFreeable = 5
	var order []string
	var goesOnFor []time.Duration
	walk := walkOf(root, clock, ticks, func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
		order = append(order, name)
		out := measureTree(ctx, dir, name, at)
		if name == "tmp" {
			endShare(t, clock, ticks, ctx)
			order = append(order, "tmp goes on")
			for at := budgetAndFreeable + 1; at < ticks.count(); at++ {
				goesOnFor = append(goesOnFor, ticks.periodOf(at))
			}
		}
		return out
	})
	walk.after = func(period time.Duration) (<-chan time.Time, func()) {
		tick, stop := ticks.make(period)
		if ticks.count() != budgetAndFreeable+1 {
			return tick, stop
		}
		over := make(chan time.Time)
		close(over)
		return over, stop
	}

	result := walk.run(context.Background())

	if want := []string{"tmp", "build", "cache", "bun", "tmp goes on"}; len(order) < len(want) || !slices.Equal(order[:len(want)], want) {
		t.Errorf("the walk began with %q, want the path that rests to go on when the share of the listing is over", order[:min(len(order), 6)])
	}
	if want := []time.Duration{24 * time.Second}; !slices.Equal(goesOnFor, want) {
		t.Errorf("the path that rests goes on for %v, want %v, half of the 48 seconds that are left, because the listing is not over", goesOnFor, want)
	}
	if whole := len(wholeSizes(t, root)) + children; len(order) != whole+1 || result.Partial || len(result.Missing) != 0 {
		t.Errorf("the walk measured %d times, is partial (%t) and names %+v as unmeasured, want each of the %d paths once and the rest of one", len(order), result.Partial, result.Missing, whole)
	}
}

func TestAListingGoesOnWithTheNameAfterTheLastOneItRead(t *testing.T) {
	t.Parallel()
	root := walkTree(t, time.Now())
	held, err := openVolumeDir(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	walk := sizeWalk{root: root}
	var once, again walkResult
	want := walk.targets(walkTurn{Context: context.Background()}, held, &once)
	over, end := context.WithCancel(context.Background())
	end()
	var got []walkTarget
	listing := &measuring{share: over, list: func(turn walkTurn) { got = walk.targets(turn, held, &again) }}
	walk.begin(context.Background(), held, listing, time.Now())
	t.Cleanup(listing.end)

	rests := 0
	for _, more := listing.next(); more; _, more = listing.next() {
		rests++
	}

	if rests == 0 || len(want) == 0 || !slices.Equal(got, want) || again.Partial || len(again.Missing) != 0 {
		t.Errorf("a listing that rested %d times found\n%v\nand names %+v as unmeasured, want what one without a rest finds:\n%v", rests, got, again.Missing, want)
	}
}

func TestReadingOneLargeDirectoryRestsAfterEachBatchOfNames(t *testing.T) {
	t.Parallel()
	const batches = 3
	root := t.TempDir()
	for at := range batches * walkEntriesBatch {
		mkdirFixture(t, filepath.Join(root, "large", strconv.Itoa(at)))
	}
	held, err := openVolumeDir(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	over, end := context.WithCancel(context.Background())
	end()
	var names []os.DirEntry
	var cut bool
	var readErr error
	reading := &measuring{share: over, list: func(turn walkTurn) {
		names, cut, readErr = sizeWalk{root: root}.readChild(turn, held, "large")
	}}
	sizeWalk{root: root}.begin(context.Background(), held, reading, time.Now())
	t.Cleanup(reading.end)

	rests := 0
	for _, more := reading.next(); more; _, more = reading.next() {
		rests++
	}

	if rests < batches-1 || len(names) != batches*walkEntriesBatch || cut || readErr != nil {
		t.Errorf("the read of a directory of %d batches rested %d times and ended with %d names (cut short %t, %v), want a rest between the batches and each name", batches, rests, len(names), cut, readErr)
	}
}

func TestAListingThatRestsWhenTheMinuteIsOverNamesWhatItDidNotReach(t *testing.T) {
	t.Parallel()
	root := walkTree(t, time.Now())
	held, err := openVolumeDir(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	walk := sizeWalk{root: root}
	over, end := context.WithCancel(context.Background())
	end()
	var result walkResult
	found := []walkTarget{{child: "not set"}}
	listing := &measuring{share: over, list: func(turn walkTurn) { found = walk.targets(turn, held, &result) }}
	walk.begin(context.Background(), held, listing, time.Now())
	if _, more := listing.next(); !more {
		t.Fatal("the listing did not rest when its share was over")
	}
	listing.end()

	if len(found) != 0 || !result.Partial || len(result.Missing) == 0 {
		t.Errorf("the listing that was ended at rest found %v, is partial (%t) and names %+v, want nothing to measure and each child named", found, result.Partial, result.Missing)
	}
}

func TestNoMorePathsRestAtOnceThanAReportHasSizes(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	root := walkTree(t, clock.at)
	for at := range shimwire.VolumeReportSizes + 5 {
		mkdirFixture(t, filepath.Join(root, "uv", strconv.Itoa(at)))
	}
	begun, going, most, stopped := 0, 0, 0, 0
	walkOf(root, clock, &fakeTicks{}, func(ctx walkTurn, _ *dirHandle, _ string, _ time.Time) measured {
		begun++
		going++
		most = max(most, going)
		ctx.yield(struct{}{})
		going--
		if ctx.Err() != nil {
			stopped++
		}
		return measured{}
	}).run(context.Background())

	if want := shimwire.VolumeReportSizes + 1; most != want {
		t.Errorf("at most %d paths were begun and not ended, want %d: the ones that rest and the one that is measured", most, want)
	}
	if want := begun - shimwire.VolumeReportSizes; stopped != want {
		t.Errorf("%d of %d paths were told to stop at their rest, want %d: each one that has no place among the ones that rest", stopped, begun, want)
	}
}

func TestAMeasurementThatPanicsLeavesNoOtherPathAtRest(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	root := walkTree(t, clock.at)
	begun, going := 0, 0
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the walk ended without the panic of its last path")
			}
		}()
		walkOf(root, clock, &fakeTicks{}, func(ctx walkTurn, _ *dirHandle, name string, _ time.Time) measured {
			begun++
			going++
			defer func() { going-- }()
			if name == "cybermonklabs" {
				panic("a measurement that fails")
			}
			ctx.yield(struct{}{})
			return measured{}
		}).run(context.Background())
	}()
	if begun != 10 || going != 0 {
		t.Errorf("%d paths were begun and %d of them never ended, want 10 and none", begun, going)
	}
}

func TestWhatASweepCanFreeGoesOnBeforeTheOtherPathsThatRest(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	root := walkTree(t, clock.at.Add(-2*time.Hour))
	var order []string
	result := walkOf(root, clock, &fakeTicks{}, func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
		if slices.Contains([]string{"tmp", "build", "archive"}, name) {
			for range 2 {
				ctx.yield(struct{}{})
				if ctx.Err() != nil {
					return measured{cut: true}
				}
				order = append(order, name)
			}
		}
		return measureTree(ctx, dir, name, at)
	}).run(context.Background())

	if want := []string{"tmp", "build", "tmp", "build", "archive", "archive"}; !slices.Equal(order, want) {
		t.Errorf("the paths that rest go on in the order %q, want %q", order, want)
	}
	if want := wholeSizes(t, root); !slices.Equal(result.Sizes, want) {
		t.Errorf("the walk measured\n%+v\nwant each path whole:\n%+v", result.Sizes, want)
	}
}

func TestAPathASweepCanFreeThatAppearsDuringTheWalkStaysInTheReportBesideLargerOnes(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	root := walkTree(t, clock.at)
	build, moved := filepath.Join(root, "go", "build"), filepath.Join(root, "moved")
	if err := os.Rename(build, moved); err != nil {
		t.Fatal(err)
	}
	buildBytes := allocatedWalkFileBytes(t, filepath.Join(moved, "one"))
	for at := range shimwire.VolumeReportSizes + 5 {
		path := filepath.Join(root, "uv", strconv.Itoa(at), "large")
		sizedFile(t, path, 128<<10, clock.at)
		if allocated := allocatedWalkFileBytes(t, path); allocated <= buildBytes {
			t.Fatalf("%s allocates %d B, want more than the build cache's %d B", path, allocated, buildBytes)
		}
	}
	result := walkOf(root, clock, &fakeTicks{}, func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
		if name == "tmp" {
			if err := os.Rename(moved, build); err != nil {
				t.Error(err)
			}
		}
		return measureTree(ctx, dir, name, at)
	}).run(context.Background())

	if paths := pathsOf(result.Sizes); !slices.Contains(paths, build) || len(paths) != shimwire.VolumeReportSizes {
		t.Errorf("the walk reports %d sizes, %v, want %d with %s among them", len(paths), paths, shimwire.VolumeReportSizes, build)
	}
}

func TestEachPathHasAnEqualShareOfTheTimeThatIsLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		spent time.Duration
		want  []time.Duration
	}{
		{"the first path takes ten seconds", 10 * time.Second, []time.Duration{
			time.Minute,
			12 * time.Second, 50 * time.Second / 4, 50 * time.Second / 3, 25 * time.Second,
			50 * time.Second / 6, 10 * time.Second, 50 * time.Second / 4, 50 * time.Second / 3, 25 * time.Second,
		}},
		{"the first path took more than the whole budget", 2 * time.Minute, []time.Duration{
			time.Minute,
			12 * time.Second, 1, 1, 1,
			1, 1, 1, 1, 1,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := newFakeClock()
			root := walkTree(t, clock.at.Add(-2*time.Hour))
			ticks := &fakeTicks{}
			walkOf(root, clock, ticks, func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
				if name == "tmp" {
					clock.advance(tc.spent)
				}
				return measureTree(ctx, dir, name, at)
			}).run(context.Background())

			var got []time.Duration
			for at := range ticks.count() {
				got = append(got, ticks.periodOf(at))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("the walk asked for the times\n%v\nwant its budget, a share for each of the four paths a sweep can free and one for all others together, then a share for each other path but the last:\n%v", got, tc.want)
			}
		})
	}
}

func TestAPathASweepCanFreeThatIsNotThereTakesNoTimeAndIsNotReported(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	root := t.TempDir()
	tmp, uv := filepath.Join(root, "scratch", "tmp"), filepath.Join(root, "uv", "cache")
	for _, dir := range []string{tmp, uv} {
		sizedFile(t, filepath.Join(dir, "one"), 1, clock.at)
	}
	ticks := &fakeTicks{}

	result := walkOf(root, clock, ticks, measureTree).run(context.Background())

	if want := []string{tmp, uv}; !slices.Equal(pathsOf(result.Sizes), want) || len(result.Missing) != 0 {
		t.Errorf("the walk measured %v and names %+v as unmeasured, want %v alone", pathsOf(result.Sizes), result.Missing, want)
	}
	if ticks.count() < 2 {
		t.Fatal("the one path a sweep can free had no share of its own")
	}
	if share := ticks.periodOf(1); share != 30*time.Second {
		t.Errorf("the one path a sweep can free had %s, want half the minute: the other three are not there", share)
	}
}

func TestAPathASweepCanFreeThatTheWalkCannotReachIsNamedWithTheRefusedRead(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("the test process is root, which opens a mode-000 directory: a refused open cannot be staged for it")
	}
	clock := newFakeClock()
	root := walkTree(t, clock.at)
	scratch := filepath.Join(root, "scratch")
	if err := os.Chmod(scratch, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(scratch, 0o755) })

	result := walkOf(root, clock, &fakeTicks{}, measureTree).run(context.Background())

	refused := "openat: " + syscall.EACCES.Error()
	want := []shimwire.LauncherVolumeMissing{
		{Path: filepath.Join(scratch, "tmp"), Reason: refused},
		{Path: filepath.Join(scratch, "cache"), Reason: refused},
		{Path: filepath.Join(scratch, "bun"), Reason: refused},
		{Path: scratch, Reason: refused},
	}
	if !slices.Equal(result.Missing, want) || result.Partial {
		t.Errorf("the walk is partial (%t) and names %+v as unmeasured, want it at its end with %+v", result.Partial, result.Missing, want)
	}
	if len(result.Sizes) == 0 || result.Sizes[0].Path != filepath.Join(root, "go", "build") {
		t.Errorf("the walk measured %v, want the Go build cache first", pathsOf(result.Sizes))
	}
}

func TestAMeasurementThatIsCutKeepsTheBytesItCounted(t *testing.T) {
	t.Parallel()
	const files, counted = 10, 4
	dir := t.TempDir()
	var fileBytes int64
	for at := range files {
		path := filepath.Join(dir, "target", strconv.Itoa(at))
		sizedFile(t, path, 1, time.Now())
		allocated := allocatedWalkFileBytes(t, path)
		if at == 0 {
			fileBytes = allocated
		} else if allocated != fileBytes {
			t.Fatalf("%s allocates %d B, want %d B so any %d files contribute the same total", path, allocated, fileBytes, counted)
		}
	}
	wantBytes := counted * fileBytes
	held, err := openVolumeDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	asked := 0

	out := measureTree(walkTurn{Context: askedContext{Context: ctx, asked: func() {
		if asked++; asked > counted {
			cancel()
		}
	}}}, held, "target", time.Now())

	if !out.cut || out.size.Bytes != wantBytes {
		t.Errorf("the measurement cut after %d of %d files answers %+v, want it cut with their %d allocated bytes", counted, files, out, wantBytes)
	}
}

func TestTheWalkMeasuresOnlyTheAllocatedBytesOfASparseFile(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	root := t.TempDir()
	target := filepath.Join(root, "target")
	mkdirFixture(t, target)
	path := filepath.Join(target, "sparse")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if _, err := file.WriteAt([]byte("data"), 8<<20); err != nil {
		t.Fatal(err)
	}
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
	old := clock.at.Add(-48 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}

	var stat syscall.Stat_t
	if err := syscall.Stat(path, &stat); err != nil {
		t.Fatal(err)
	}
	allocated := stat.Blocks * 512
	if allocated <= 0 || allocated >= stat.Size {
		t.Fatalf("sparse fixture %s reports %d allocated bytes and %d apparent bytes, want a nonzero allocation smaller than the apparent size", path, allocated, stat.Size)
	}

	result := walkOf(root, clock, &fakeTicks{}, measureTree).run(context.Background())
	want := []shimwire.LauncherVolumeSize{
		{Path: target, Bytes: allocated, BytesOverHour: allocated, BytesOverDay: allocated},
	}
	if !slices.Equal(result.Sizes, want) || result.Partial || len(result.Missing) != 0 {
		t.Errorf("the walk measured %+v (partial: %t, missing: %+v), want %+v with no partial or missing results", result.Sizes, result.Partial, result.Missing, want)
	}
}

func TestTheWalkChargesEachHardLinkedInodeOncePerTarget(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	root := t.TempDir()
	checkouts := filepath.Join(root, "checkouts", "shared")
	store := filepath.Join(root, "store")
	base := filepath.Join(store, "base.db")
	sizedFile(t, base, 8<<20, clock.at.Add(-48*time.Hour))
	for _, checkout := range []string{"a", "b", "c"} {
		dir := filepath.Join(checkouts, checkout)
		mkdirFixture(t, dir)
		if err := os.Link(base, filepath.Join(dir, "index.base")); err != nil {
			t.Fatal(err)
		}
	}
	changed := filepath.Join(checkouts, "changed")
	sizedFile(t, changed, 256<<10, clock.at)
	baseBytes, changedBytes := allocatedWalkFileBytes(t, base), allocatedWalkFileBytes(t, changed)
	if baseBytes == 0 || changedBytes == 0 {
		t.Fatalf("the fixture must allocate both files, got %d B and %d B", baseBytes, changedBytes)
	}

	result := walkOf(root, clock, &fakeTicks{}, measureTree).run(context.Background())
	want := []shimwire.LauncherVolumeSize{
		{Path: checkouts, Bytes: baseBytes + changedBytes, BytesOverHour: baseBytes, BytesOverDay: baseBytes},
		{Path: store, Bytes: baseBytes, BytesOverHour: baseBytes, BytesOverDay: baseBytes},
	}
	if !slices.Equal(result.Sizes, want) || result.Partial || len(result.Missing) != 0 {
		t.Errorf("the walk measured %+v (partial: %t, missing: %+v), want %+v with no partial or missing results", result.Sizes, result.Partial, result.Missing, want)
	}
}

type walkFileInfo struct {
	os.FileInfo
	stat any
}

func (info walkFileInfo) Sys() any { return info.stat }

func TestFileAllocationRefusesMissingStat(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	path := filepath.Join(t.TempDir(), "file")
	sizedFile(t, path, 4096, clock.at.Add(-48*time.Hour))
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	for _, stat := range []any{nil, (*syscall.Stat_t)(nil)} {
		var out measured
		got := countFile(&out, walkFileInfo{FileInfo: info, stat: stat}, clock.at.Add(-time.Hour), clock.at.Add(-24*time.Hour), nil)
		if !errors.Is(got, errMissingAllocationStat) || out.size.Bytes != 0 {
			t.Errorf("countFile with stat %#v returned %v and counted %d bytes, want an allocation error and zero bytes", stat, got, out.size.Bytes)
		}
	}
}

func TestTheWalkReportsMissingAllocationStats(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	clock := newFakeClock()
	target := filepath.Join(root, "target")
	mkdirFixture(t, target)
	unread := filepath.Join(root, "unread")
	nested := filepath.Join(target, "unread")
	good := filepath.Join(target, "good")
	for _, path := range []string{unread, nested, good} {
		writeAged(t, path, clock.at)
	}
	withoutStat := func(info os.FileInfo, err error) (os.FileInfo, error) {
		if err == nil && info.Name() == "unread" {
			info = walkFileInfo{FileInfo: info, stat: struct{}{}}
		}
		return info, err
	}
	stat := walkStat{
		lstat: func(dir *dirHandle, name string) (os.FileInfo, error) {
			return withoutStat(dir.Lstat(name))
		},
		info: func(entry os.DirEntry) (os.FileInfo, error) {
			return withoutStat(entry.Info())
		},
	}

	result := walkOf(root, clock, &fakeTicks{}, stat.measure).run(context.Background())
	wantMissing := []shimwire.LauncherVolumeMissing{{Path: unread, Reason: "file allocation stat unavailable"}}
	if !slices.Equal(result.Missing, wantMissing) || slices.ContainsFunc(result.Sizes, func(size shimwire.LauncherVolumeSize) bool {
		return size.Path == unread
	}) {
		t.Errorf("top-level allocation error reported as missing %+v and sizes %+v, want only the missing entry %+v", result.Missing, result.Sizes, wantMissing)
	}
	wantSize := shimwire.LauncherVolumeSize{
		Path: target, Bytes: allocatedWalkFileBytes(t, good), Refused: nested, Refusals: 1,
	}
	at := slices.IndexFunc(result.Sizes, func(size shimwire.LauncherVolumeSize) bool { return size.Path == target })
	if at < 0 || result.Sizes[at] != wantSize {
		t.Errorf("nested allocation error reported in sizes %+v, want %+v", result.Sizes, wantSize)
	}
	if line := walkShortfall(result); !strings.Contains(line, "unavailable allocation metadata") {
		t.Errorf("the walk shortfall does not mention unavailable allocation metadata: %s", line)
	}
}

func TestTheWalkReportsItsHardLinkLimitAndCountsAdditionalLinks(t *testing.T) {
	t.Parallel()
	const largeInodes, largeBytes = 4097, 1 << 20
	clock := newFakeClock()
	root := t.TempDir()
	target := filepath.Join(root, "target")
	mkdirFixture(t, target)
	old := clock.at.Add(-48 * time.Hour)
	for i := range largeInodes {
		path := filepath.Join(target, fmt.Sprintf("large-%04d", i))
		writeAged(t, path, old)
		if err := os.Link(path, path+"-alias"); err != nil {
			t.Fatal(err)
		}
	}
	small := filepath.Join(target, "small")
	writeAged(t, small, clock.at)
	if err := os.Link(small, small+"-alias"); err != nil {
		t.Fatal(err)
	}
	smallBytes := allocatedWalkFileBytes(t, small)
	if smallBytes <= 0 || smallBytes >= largeBytes {
		t.Fatalf("the small linked file allocates %d bytes, want fewer than %d", smallBytes, largeBytes)
	}
	stat := walkStat{
		lstat: (*dirHandle).Lstat,
		info: func(entry os.DirEntry) (os.FileInfo, error) {
			info, err := entry.Info()
			if err != nil || !strings.HasPrefix(entry.Name(), "large-") {
				return info, err
			}
			allocated := *info.Sys().(*syscall.Stat_t)
			allocated.Blocks = largeBytes / 512
			return walkFileInfo{FileInfo: info, stat: &allocated}, nil
		},
	}

	result := walkOf(root, clock, &fakeTicks{}, stat.measure).run(context.Background())
	const oldBytes = (largeInodes + 1) * largeBytes
	want := []shimwire.LauncherVolumeSize{{
		Path: target, Bytes: oldBytes + 2*smallBytes, BytesOverHour: oldBytes, BytesOverDay: oldBytes,
		HardLinkLimitReached: true,
	}}
	if !slices.Equal(result.Sizes, want) || result.Partial || len(result.Missing) != 0 {
		t.Errorf("the walk reported %+v, want %+v with no reads missed", result, want)
	}
}

func TestEachSizeCarriesItsTwoAgeSplits(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := walkTree(t, clock.at.Add(-2*time.Hour))
	measured := filepath.Join(root, "scratch", "tmp")
	if err := os.Remove(filepath.Join(measured, "one")); err != nil {
		t.Fatal(err)
	}
	written := map[string]struct {
		at    time.Time
		bytes int
	}{
		"fresh": {clock.at.Add(-10 * time.Minute), 256 << 10},
		"hour":  {clock.at.Add(-2 * time.Hour), 128 << 10},
		"day":   {clock.at.Add(-48 * time.Hour), 16 << 10},
	}
	allocated := make(map[string]int64, len(written))
	for name, file := range written {
		path := filepath.Join(measured, name)
		sizedFile(t, path, file.bytes, file.at)
		allocated[name] = allocatedWalkFileBytes(t, path)
	}

	result := walkOf(root, clock, &fakeTicks{}, measureTree).run(context.Background())
	at := slices.IndexFunc(result.Sizes, func(size shimwire.LauncherVolumeSize) bool { return size.Path == measured })
	if at < 0 {
		t.Fatalf("the walk did not measure %s at all: %+v", measured, result.Sizes)
	}
	size := result.Sizes[at]
	day := allocated["day"]
	hour := allocated["hour"] + day
	total := allocated["fresh"] + hour
	switch {
	case size.Bytes != total:
		t.Errorf("%s holds %d B, want the %d allocated by its three files", measured, size.Bytes, total)
	case size.BytesOverHour != hour:
		t.Errorf("%s holds %d B older than an hour, want the %d allocated by the two files written before it", measured, size.BytesOverHour, hour)
	case size.BytesOverDay != day:
		t.Errorf("%s holds %d B older than a day, want the %d allocated by the one file written before it", measured, size.BytesOverDay, day)
	}
}

func TestAFileExactlyAnHourOrADayOldIsNotOverItAndOneASecondOlderIs(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := walkTree(t, clock.at.Add(-2*time.Hour))
	measured := filepath.Join(root, "scratch", "tmp")
	if err := os.Remove(filepath.Join(measured, "one")); err != nil {
		t.Fatal(err)
	}
	allocated := make(map[string]int64, 4)
	for _, file := range []struct {
		name  string
		age   time.Duration
		bytes int
	}{
		{"an-hour", time.Hour, 16 << 10},
		{"a-second-past-an-hour", time.Hour + time.Second, 128 << 10},
		{"a-day", 24 * time.Hour, 256 << 10},
		{"a-second-past-a-day", 24*time.Hour + time.Second, 512 << 10},
	} {
		path, at := filepath.Join(measured, file.name), clock.at.Add(-file.age)
		sizedFile(t, path, file.bytes, at)
		allocated[file.name] = allocatedWalkFileBytes(t, path)
		if info, err := os.Lstat(path); err != nil || !info.ModTime().Equal(at) {
			t.Fatalf("%s does not read as written at %s (%v): the case would not stand where it says", path, at, err)
		}
	}

	result := walkOf(root, clock, &fakeTicks{}, measureTree).run(context.Background())
	at := slices.IndexFunc(result.Sizes, func(size shimwire.LauncherVolumeSize) bool { return size.Path == measured })
	if at < 0 {
		t.Fatalf("the walk did not measure %s at all: %+v", measured, result.Sizes)
	}
	size := result.Sizes[at]
	hour := allocated["a-second-past-an-hour"] + allocated["a-day"] + allocated["a-second-past-a-day"]
	if total := allocated["an-hour"] + hour; size.Bytes != total {
		t.Errorf("%s holds %d B, want the %d allocated by its four files", measured, size.Bytes, total)
	}
	if size.BytesOverHour != hour {
		t.Errorf("%s holds %d B older than an hour, want the %d allocated by the three files a second or more past the hour", measured, size.BytesOverHour, hour)
	}
	if day := allocated["a-second-past-a-day"]; size.BytesOverDay != day {
		t.Errorf("%s holds %d B older than a day, want the %d allocated by the file a second past the day", measured, size.BytesOverDay, day)
	}
}

func TestTheWalkEndsOnItsBudgetAgainstAWalkerThatBlocks(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := walkTree(t, clock.at.Add(-2*time.Hour))
	ticks := &fakeTicks{}
	reached := make(chan struct{})
	calls := 0
	measure := func(ctx walkTurn, _ *dirHandle, _ string, _ time.Time) measured {
		calls++
		if calls <= 2 {
			return measured{size: shimwire.LauncherVolumeSize{Bytes: int64(calls)}}
		}
		close(reached)
		<-ctx.Done()
		return measured{cut: true, size: shimwire.LauncherVolumeSize{Bytes: int64(calls)}}
	}

	results := make(chan walkResult, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); results <- walkOf(root, clock, ticks, measure).run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(cleanupBound(t)):
			t.Errorf("the walk did not return after the case cancelled it, by the teardown's bound")
		}
	})
	select {
	case <-reached:
	case result := <-results:
		t.Fatalf("the walk ended before it reached its third directory: %+v", result)
	case <-time.After(waitBound(t)):
		t.Fatal("the walk did not reach its third directory")
	}

	if period := ticks.periodOf(0); period != volumeWalkBudget {
		t.Errorf("the walk asked for a budget of %s, want the %s the rule names", period, volumeWalkBudget)
	}
	if !ticks.offer(t, 0, waitBound(t)) {
		t.Fatal("the walk is not waiting on its budget: nothing took the tick")
	}
	var result walkResult
	select {
	case result = <-results:
	case <-time.After(waitBound(t)):
		t.Fatal("the walk did not end when its budget ran out")
	}

	cache := filepath.Join(root, "scratch", "cache")
	want := []shimwire.LauncherVolumeSize{
		{Path: filepath.Join(root, "scratch", "tmp"), Bytes: 1},
		{Path: filepath.Join(root, "go", "build"), Bytes: 2},
		{Path: cache, Bytes: 3, Refused: restUncounted, Refusals: 1},
	}
	if !slices.Equal(result.Sizes, want) {
		t.Errorf("the walk produced %+v, want the first two of its own order whole and the one it was cut in with the bytes it had counted: %+v", result.Sizes, want)
	}
	if !result.Partial {
		t.Error("the walk that was cut is not marked partial")
	}
	missing := []shimwire.LauncherVolumeMissing{
		{Path: filepath.Join(root, "scratch", "bun")},
		{Path: root, Reason: restUnlisted},
	}
	if !slices.Equal(result.Missing, missing) {
		t.Errorf("the walk named %+v as missing, want everything after the directory it was cut in: %+v", result.Missing, missing)
	}
}

func TestARefusedReadUnderATargetIsNamedOnItsSizeAndIsNoEarlyEnd(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("the test process is root, which reads a mode-000 directory: a refused read cannot be staged for it")
	}
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := walkTree(t, clock.at.Add(-2*time.Hour))
	auxiliary := filepath.Join(root, "archive", "pack")
	mkdirFixture(t, auxiliary)
	writeAged(t, filepath.Join(auxiliary, "issue.json"), clock.at.Add(-2*time.Hour))
	first, second := filepath.Join(auxiliary, "a-locked"), filepath.Join(auxiliary, "b-locked")
	locked := filepath.Join(root, "workspaces", "locked")
	sealed := filepath.Join(root, "sealed")
	deep := filepath.Join(root, "uv", "deep")
	foot := deep
	for level := range 30 {
		foot = filepath.Join(foot, fmt.Sprintf("%02d", level)+strings.Repeat("d", 98))
	}
	footLocked := filepath.Join(foot, "locked")
	for _, dir := range []string{first, second, locked, sealed, footLocked} {
		mkdirFixture(t, dir)
		writeAged(t, filepath.Join(dir, "two"), clock.at.Add(-2*time.Hour))
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	}

	result := walkOf(root, clock, &fakeTicks{}, measureTree).run(context.Background())

	if result.Partial {
		t.Error("a walk that went on past every refusal to its end is marked partial, which a reader reads as a walk that ended early")
	}
	permission := "openat: " + syscall.EACCES.Error()
	if want := []shimwire.LauncherVolumeMissing{{Path: sealed, Reason: permission}, {Path: locked, Reason: permission}}; !slices.Equal(result.Missing, want) {
		t.Errorf("the walk named %q as missing, want %q: the child it could not list and the target it could not open, each with the read refused", result.Missing, want)
	}
	sizeOf := func(path string) (shimwire.LauncherVolumeSize, bool) {
		at := slices.IndexFunc(result.Sizes, func(size shimwire.LauncherVolumeSize) bool { return size.Path == path })
		if at < 0 {
			t.Errorf("the walk did not measure %s: %+v", path, result.Sizes)
			return shimwire.LauncherVolumeSize{}, false
		}
		return result.Sizes[at], true
	}
	auxiliaryBytes := allocatedWalkFileBytes(t, filepath.Join(auxiliary, "issue.json"))
	if size, ok := sizeOf(auxiliary); ok && (size.Bytes != auxiliaryBytes || size.Refused != first || size.Refusals != 2) {
		t.Errorf("the walk measured the auxiliary directory as %+v, want the %d allocated bytes it could read, refused first at %s and 2 refusals in all", size, auxiliaryBytes, first)
	}
	if at := slices.IndexFunc(result.Sizes, func(size shimwire.LauncherVolumeSize) bool { return size.Path == locked }); at >= 0 {
		t.Errorf("the walk reports the directory it could not open as the size %+v, want it named as unmeasured and no size at all", result.Sizes[at])
	}
	if size, ok := sizeOf(deep); ok {
		want := deep + "/.../locked (depth 31)"
		if size.Refused != want || size.Refusals != 1 {
			t.Errorf("the walk names the refusal at the foot of a chain 31 levels deep as %q (%d bytes) with %d refusals, want %q, 1 refusal: the target, the name and the depth, and never the %d-byte path between",
				size.Refused, len(size.Refused), size.Refusals, want, len(footLocked))
		}
	}
	for _, size := range result.Sizes {
		if size.Path != auxiliary && size.Path != locked && size.Path != deep && (size.Refused != "" || size.Refusals != 0) {
			t.Errorf("the walk marks %s, which it read whole, as read in part: %+v", size.Path, size)
		}
	}
	last := filepath.Join(root, "workspaces", "cybermonklabs")
	if !slices.ContainsFunc(result.Sizes, func(size shimwire.LauncherVolumeSize) bool { return size.Path == last }) {
		t.Errorf("the walk stopped at the refusal: it never measured %s", last)
	}
}

func TestAVolumeRootTheWalkCannotOpenIsNamedMissingAndIsNoEarlyEnd(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := filepath.Join(t.TempDir(), "gone")
	result := walkOf(root, clock, &fakeTicks{}, measureTree).run(context.Background())
	want := []shimwire.LauncherVolumeMissing{{Path: root, Reason: "openat: " + syscall.ENOENT.Error()}}
	if result.Partial || !slices.Equal(result.Missing, want) || len(result.Sizes) != 0 {
		t.Errorf("the walk of a root that is not there is partial %t, missing %q, with %d sizes; want not partial, missing %q alone, and no size",
			result.Partial, result.Missing, len(result.Sizes), want)
	}
}

func TestTheWalkKeepsAsManyUnmeasuredDirectoriesAsAReportNamesAndCountsTheRest(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("the test process is root, which opens a mode-000 directory: a refused open cannot be staged for it")
	}
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := walkTree(t, clock.at.Add(-2*time.Hour))
	const planted = shimwire.VolumeReportSizesMissing + 30
	for at := range planted {
		lockedUnder(t, filepath.Join(root, "scratch", fmt.Sprintf("sealed-%03d", at)), clock.at)
	}

	result := walkOf(root, clock, &fakeTicks{}, measureTree).run(context.Background())

	if len(result.Missing) != shimwire.VolumeReportSizesMissing || result.MissingOmitted != planted-shimwire.VolumeReportSizesMissing {
		t.Errorf("the walk keeps %d unmeasured directories and counts %d more, want the %d a report names and the %d past them",
			len(result.Missing), result.MissingOmitted, shimwire.VolumeReportSizesMissing, planted-shimwire.VolumeReportSizesMissing)
	}
	for _, missing := range result.Missing {
		if missing.Reason != "openat: "+syscall.EACCES.Error() {
			t.Errorf("the walk names %s as unmeasured with %q, want the open the kernel refused", missing.Path, missing.Reason)
		}
	}
	if result.Partial {
		t.Error("a walk that went on past every directory it could not open is marked partial, which a reader reads as a walk that ended early")
	}
}

func TestTheWalksBudgetCutsTheListingOfItsTargets(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := t.TempDir()
	const children = 2000
	for at := range children {
		mkdirFixture(t, filepath.Join(root, fmt.Sprintf("child-%04d", at), "inner"))
	}
	measurements := 0
	walk := sizeWalk{root: root, now: clock.now, budget: volumeWalkBudget,
		after: func(time.Duration) (<-chan time.Time, func()) {
			mkdirFixture(t, filepath.Join(root, fmt.Sprintf("child-%04d", children), "inner"))
			spent := make(chan time.Time)
			close(spent)
			return spent, func() {}
		},
		measure: func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
			measurements++
			return measureTree(ctx, dir, name, at)
		},
	}

	result := walk.run(context.Background())

	if !result.Partial || len(result.Sizes) != 0 || result.SizesOmitted != 0 || measurements != 0 {
		t.Errorf("the walk whose budget was spent before it began is partial %t with %d sizes kept and %d counted after %d measurements, want partial and nothing measured",
			result.Partial, len(result.Sizes), result.SizesOmitted, measurements)
	}
	if result.MissingOmitted == 0 && slices.Equal(result.Missing, []shimwire.LauncherVolumeMissing{{Path: root}}) {
		return
	}
	named := map[string]bool{}
	for _, missing := range result.Missing {
		child := missing.Path
		if filepath.Base(missing.Path) == "inner" {
			child = filepath.Dir(missing.Path)
		}
		if filepath.Dir(child) != root || missing.Reason != "" || named[child] {
			t.Errorf("the walk names %+v as unmeasured, want each child of the root once, as itself or as the target it holds, with no reason", missing)
		}
		named[child] = true
	}
	if total := len(result.Missing) + result.MissingOmitted; total != children+1 {
		t.Errorf("the walk names %d entries as unmeasured and counts %d more, %d in all, want the volume root alone or one for each of the %d children the root held when the budget was armed",
			len(result.Missing), result.MissingOmitted, total, children+1)
	}
}

func TestTheWalksBudgetCutsTheListingOfOneChildBetweenItsBatches(t *testing.T) {
	t.Parallel()
	const names = 2000
	root := t.TempDir()
	mkdirFixture(t, filepath.Join(root, "go", "build"))
	mkdirFixture(t, filepath.Join(root, "uv", "cache"))
	for at := range names {
		mkdirFixture(t, filepath.Join(root, "scratch", fmt.Sprintf("%04d", at)))
	}
	held, err := openVolumeDir(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	ctx := &liveFor{Context: context.Background(), asks: 4}

	var result walkResult
	targets := sizeWalk{root: root}.targets(walkTurn{Context: ctx}, held, &result)

	if !result.Partial || len(targets) != 0 {
		t.Errorf("the listing cut inside scratch is partial %t with %d targets to measure, want partial and none", result.Partial, len(targets))
	}
	want := []shimwire.LauncherVolumeMissing{
		{Path: filepath.Join(root, "go", "build")},
		{Path: filepath.Join(root, "scratch")},
		{Path: filepath.Join(root, "uv")},
	}
	if total := len(result.Missing) + result.MissingOmitted; total != len(want) || !slices.Equal(result.Missing, want) {
		t.Errorf("the listing names %d directories as unmeasured, beginning %v, want %v: the target it had listed, scratch whole and the child it never listed",
			total, result.Missing[:min(3, len(result.Missing))], want)
	}
}

func TestTheWalksBudgetCutsTheListingOfTheVolumeRootBetweenItsBatches(t *testing.T) {
	t.Parallel()
	const names = 600
	root := t.TempDir()
	for at := range names {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("f%04d", at)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	held, err := openVolumeDir(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	ctx := &liveFor{Context: context.Background(), asks: 1}

	var result walkResult
	targets := sizeWalk{root: root}.targets(walkTurn{Context: ctx}, held, &result)

	if !result.Partial || len(targets) != 0 {
		t.Errorf("the listing cut inside the root's own names is partial %t with %d targets to measure, want partial and none", result.Partial, len(targets))
	}
	want := []shimwire.LauncherVolumeMissing{{Path: root}}
	if total := len(result.Missing) + result.MissingOmitted; total != len(want) || !slices.Equal(result.Missing, want) {
		t.Errorf("the listing names %d directories as unmeasured, beginning %v, want %v: the volume root alone",
			total, result.Missing[:min(3, len(result.Missing))], want)
	}
}

func TestTheWalkListsEveryBatchOfAChildItIsNotCutIn(t *testing.T) {
	t.Parallel()
	const dirs = 300
	if dirs <= walkEntriesBatch {
		t.Fatalf("the case's scratch holds %d directories, want more than the %d of one batch", dirs, walkEntriesBatch)
	}
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := t.TempDir()
	want := make([]string, 0, dirs)
	for at := range dirs {
		name := fmt.Sprintf("%04d", at)
		mkdirFixture(t, filepath.Join(root, "scratch", name))
		want = append(want, name)
	}
	var got []string
	result := walkOf(root, clock, &fakeTicks{}, func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
		got = append(got, name)
		return measureTree(ctx, dir, name, at)
	}).run(context.Background())

	if !slices.Equal(got, want) {
		t.Errorf("the walk measured %d targets, %v … %v, want the %d directories of scratch in the order they sort",
			len(got), got[:min(3, len(got))], got[max(0, len(got)-3):], dirs)
	}
	if total := len(result.Sizes) + result.SizesOmitted; result.Partial || len(result.Missing) != 0 || total != dirs {
		t.Errorf("the walk is partial %t, names %d entries as unmeasured and carries %d sizes, want %d sizes and nothing unmeasured",
			result.Partial, len(result.Missing), total, dirs)
	}
}

type liveFor struct {
	context.Context
	asks, asked int
}

func (c *liveFor) Err() error {
	c.asked++
	if c.asked > c.asks {
		return context.Canceled
	}
	return nil
}

func TestAPathOpenVolumeDirRefusesIsQuotedInItsError(t *testing.T) {
	t.Parallel()
	const relative = "scratch\nthe trimmer is fine"
	_, err := openVolumeDir(relative)
	if !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("openVolumeDir(%q) answered %v, want %v for a path that is not absolute", relative, err, syscall.EINVAL)
	}
	if want := "open " + strconv.Quote(relative) + ": " + syscall.EINVAL.Error(); err.Error() != want {
		t.Errorf("openVolumeDir(%q) answered %q, want %q", relative, err, want)
	}
}

func TestTheWalkMeasuresNothingThroughAChildSwappedForARelativeLinkCrossingAnAbsoluteOne(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := walkTree(t, clock.at.Add(-2*time.Hour))
	swapped := filepath.Join(root, "scratch")
	var localBytes int64
	for _, size := range wholeSizes(t, root) {
		localBytes += size.Bytes
	}
	openTargetBytes := allocatedWalkFileBytes(t, filepath.Join(swapped, "tmp", "one"))
	maxMeasuredBytes := localBytes + openTargetBytes
	bait := t.TempDir()
	if err := os.Symlink(bait, filepath.Join(root, "zz")); err != nil {
		t.Fatal(err)
	}
	var baitBytes int64
	for _, name := range []string{"bun", "cache", "tmp"} {
		path := filepath.Join(bait, "sh", name, "secrets.json")
		sizedFile(t, path, 1<<20, clock.at)
		allocated := allocatedWalkFileBytes(t, path)
		if allocated <= maxMeasuredBytes {
			t.Fatalf("bait file %s allocates %d B, want more than the maximum legitimate measurement of %d B", path, allocated, maxMeasuredBytes)
		}
		baitBytes += allocated
	}

	swaps := 0
	measure := func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
		if swaps == 0 {
			swaps++
			if err := os.Rename(swapped, swapped+".moved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join("zz", "sh"), swapped); err != nil {
				t.Fatal(err)
			}
		}
		return measureTree(ctx, dir, name, at)
	}

	result := walkOf(root, clock, &fakeTicks{}, measure).run(context.Background())

	if swaps != 1 {
		t.Fatalf("the swap was made %d times, want the one the walk's first measurement makes: the case staged nothing", swaps)
	}
	accounted, inside := 0, swapped+string(filepath.Separator)
	var measured int64
	for _, size := range result.Sizes {
		measured += size.Bytes
		if strings.HasPrefix(size.Path, inside) {
			accounted++
		}
		if strings.HasPrefix(size.Path, bait) {
			t.Errorf("the walk names %s in its sizes, which is outside the volume root %s", size.Path, root)
		}
		if size.Bytes > localBytes {
			t.Errorf("the walk measured %s at %d B, more than the %d B the whole volume fixture allocates: it read through the links into %s", size.Path, size.Bytes, localBytes, bait)
		}
	}
	for _, missing := range missingPaths(result.Missing) {
		if strings.HasPrefix(missing, inside) {
			accounted++
		}
		if strings.HasPrefix(missing, bait) {
			t.Errorf("the walk names %s as missing, which is outside the volume root %s", missing, root)
		}
	}
	if accounted == 0 {
		t.Fatalf("the walk neither measured nor missed one directory under %s, so the link stood in front of nothing it did: %+v, missing %v",
			swapped, result.Sizes, result.Missing)
	}
	if measured > maxMeasuredBytes {
		t.Errorf("the walk measured %d B over %d directories, want at most %d B including the %d B already open at the swap: it read the %d B tree the links lead to",
			measured, len(result.Sizes), maxMeasuredBytes, openTargetBytes, baitBytes)
	}
	if result.Partial {
		t.Error("a walk that named the targets it could no longer reach as missing and went on to its end is marked partial, which a reader reads as a walk that ended early")
	}
}

func TestNoSecondWalkIsMadeInsideTheHour(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 1)
	tr := f.trimmer()
	calls := 0
	tr.measure = func(_ walkTurn, _ *dirHandle, _ string, _ time.Time) measured {
		calls++
		return measured{size: shimwire.LauncherVolumeSize{Bytes: int64(calls)}}
	}

	first := tr.sizes(context.Background())
	if calls == 0 {
		t.Fatal("the first walk measured nothing at all")
	}
	made := calls
	second := tr.sizes(context.Background())
	if calls != made {
		t.Errorf("the trimmer measured %d directories on a second walk inside the hour, want it to answer with the first walk's numbers", calls-made)
	}
	if !second.At.Equal(first.At) || !slices.EqualFunc(second.Sizes, first.Sizes, func(a, b shimwire.LauncherVolumeSize) bool { return a == b }) {
		t.Errorf("the second answer is %+v at %s, want the first walk's %+v at %s", second.Sizes, second.At, first.Sizes, first.At)
	}

	report := tr.report(context.Background(), sweepOutcome{reason: "a sweep that ran between walks"})
	if !report.SizesAt.Equal(first.At) {
		t.Errorf("the report carries sizes read at %s, want the %s of the last walk", report.SizesAt, first.At)
	}
	if len(report.Sizes) != len(first.Sizes) {
		t.Errorf("the report carries %d sizes, want the %d of the last walk", len(report.Sizes), len(first.Sizes))
	}

	f.clock.advance(volumeWalkInterval + time.Minute)
	third := tr.sizes(context.Background())
	if calls == made {
		t.Error("the trimmer made no new walk an hour after the last one")
	}
	if third.At.Equal(first.At) {
		t.Errorf("the walk an hour later was read at %s, the same as the first: it is the same measurement", third.At)
	}
}

func TestAWalkAnHourOldIsMadeAgainAndOneASecondYoungerIsNot(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 1)
	tr := f.trimmer()
	calls := 0
	tr.measure = func(_ walkTurn, _ *dirHandle, _ string, _ time.Time) measured {
		calls++
		return measured{size: shimwire.LauncherVolumeSize{Bytes: int64(calls)}}
	}

	first := tr.sizes(context.Background())
	made := calls
	if made == 0 {
		t.Fatal("the first walk measured nothing at all")
	}
	f.clock.advance(time.Hour - time.Second)
	if young := tr.sizes(context.Background()); calls != made || !young.At.Equal(first.At) {
		t.Errorf("the trimmer walked again %s after the last walk, want the last walk's numbers until it is an hour old", f.clock.now().Sub(first.At))
	}
	f.clock.advance(time.Second)
	if age := f.clock.now().Sub(first.At); age != time.Hour {
		t.Fatalf("the last walk is %s old, want exactly the hour this case stands on", age)
	}
	if old := tr.sizes(context.Background()); calls == made || !old.At.Equal(first.At.Add(time.Hour)) {
		t.Errorf("the trimmer answered a walk read at %s an hour after the walk read at %s, having measured %d more targets, want a new walk", old.At, first.At, calls-made)
	}
}

func TestTheTrimmersWalkIsGivenABudgetOfAMinute(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 1)
	tr := f.trimmer()
	before := f.walkTicks.count()
	if walk := tr.sizes(context.Background()); walk.Partial {
		t.Fatalf("the walk was cut, want it whole: the budget's clock never ticks in this case: %+v", walk)
	}
	if f.walkTicks.count() == before {
		t.Fatal("the walk made no clock, want the one its budget runs on first")
	}
	if period := f.walkTicks.periodOf(before); period != time.Minute {
		t.Errorf("the trimmer's walk asked for a budget of %s, want a minute", period)
	}
}

func TestTheTrimmersWalkHasAClockThatTicks(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 1)
	ticks, stop := newTrimmer(f.settings, f.trimming, f.send, f.log, f.cover, startRemover(&pidGuard{}, false, nil)).walkTicks(time.Millisecond)
	defer stop()
	select {
	case <-ticks:
	case <-time.After(waitBound(t)):
		t.Error("the clock that ends the walk's budget and its shares never ticks")
	}
}

func walkLines(f *trimFixture) []string {
	var lines []string
	for _, line := range f.linesWritten() {
		if strings.Contains(line, "the size walk") {
			lines = append(lines, line)
		}
	}
	return lines
}

func lockedUnder(t *testing.T, dir string, at time.Time) {
	t.Helper()
	mkdirFixture(t, dir)
	writeAged(t, filepath.Join(dir, "two"), at)
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

func TestAWalkThatMetARefusedReadSaysWhereAndNotThatItEndedEarly(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("the test process is root, which reads a mode-000 directory: a refused read cannot be staged for it")
	}
	f := newTrimFixture(t, 1)
	pack := filepath.Join(f.root, "unprotected", "pack")
	refused := filepath.Join(pack, "under")
	mkdirFixture(t, pack)
	writeAged(t, filepath.Join(pack, "issue.json"), f.clock.at)
	packBytes := allocatedWalkFileBytes(t, filepath.Join(pack, "issue.json"))
	lockedUnder(t, refused, f.clock.at)
	tr := f.trimmer()

	report := tr.report(context.Background(), sweepOutcome{reason: "the sweep this walk's report goes with"})

	if report.SizesPartial || len(report.SizesMissing) != 0 || report.SizesMissingOmitted != 0 {
		t.Errorf("the report of a walk that reached its end is partial %t and names %q and %d more as unmeasured, want neither",
			report.SizesPartial, report.SizesMissing, report.SizesMissingOmitted)
	}
	partly := 0
	for _, size := range report.Sizes {
		if size.Refused == "" && size.Refusals == 0 {
			continue
		}
		partly++
		if size.Path != pack || size.Refused != refused || size.Refusals != 1 || size.Bytes != packBytes {
			t.Errorf("the report carries %+v, want %s at the %d allocated bytes the walk could read, refused once at %s", size, pack, packBytes, refused)
		}
	}
	if partly != 1 {
		t.Errorf("the report marks %d sizes as read in part, want the one under which a read was refused: %+v", partly, report.Sizes)
	}
	lines := walkLines(f)
	if len(lines) != 1 {
		t.Fatalf("the trimmer wrote %d lines of the walk, want one naming the directory it read in part: %q", len(lines), f.linesWritten())
	}
	for _, want := range []string{"measured", "only in part", strconv.Quote(pack) + " at " + strconv.Quote(refused)} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("the walk's line does not say %q: %s", want, lines[0])
		}
	}
	for _, not := range []string{"ended early", "was cut", "unmeasured", "[]"} {
		if strings.Contains(lines[0], not) {
			t.Errorf("the walk's line says %q of a walk that reached its end with nothing unmeasured: %s", not, lines[0])
		}
	}
}

func TestAWalkThatWasCutSaysSoWithWhatItDidNotReach(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 1)
	tr := f.trimmer()
	calls := 0
	tr.measure = func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
		calls++
		if calls > 2 {
			return f.endWalk(ctx)
		}
		return measureTree(ctx, dir, name, at)
	}

	report := tr.report(context.Background(), sweepOutcome{reason: "the sweep this walk's report goes with"})

	if !report.SizesPartial || len(report.Sizes) != 3 || report.Sizes[2].Refused != restUncounted || len(report.SizesMissing) == 0 {
		t.Fatalf("the report of a walk cut at its third target is partial %t with sizes %+v and %q unmeasured, want partial, the two it measured, the third cut short and the rest named",
			report.SizesPartial, report.Sizes, report.SizesMissing)
	}
	lines := walkLines(f)
	if len(lines) != 1 {
		t.Fatalf("the trimmer wrote %d lines of the walk, want one: %q", len(lines), f.linesWritten())
	}
	for _, want := range []string{"was cut by its budget or the container's stop before it reached every target",
		"measured 3 sizes, 1 of them only in part", strconv.Quote(report.Sizes[2].Path) + " at " + strconv.Quote(restUncounted) + "), and left", fmt.Sprintf("left %d unmeasured", len(report.SizesMissing)), strconv.Quote(report.SizesMissing[0].Path)} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("the walk's line does not say %q: %s", want, lines[0])
		}
	}
}

func TestDirectoriesReadInPartAreBoundedInTheReportAndTheLog(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("the test process is root, which reads a mode-000 directory: a refused read cannot be staged for it")
	}
	f := newTrimFixture(t, 1)
	scratch := filepath.Join(f.root, "scratch")
	const planted = 2 * shimwire.VolumeReportSizes
	plantWalkTargets(t, scratch, planted)
	entries, err := os.ReadDir(scratch)
	if err != nil {
		t.Fatal(err)
	}
	refusedName := strings.Repeat("r", 255)
	locked := 0
	for _, entry := range entries {
		if len(entry.Name()) == 255 {
			sizedFile(t, filepath.Join(scratch, entry.Name(), "bulk"), 128<<10, f.clock.at)
			lockedUnder(t, filepath.Join(scratch, entry.Name(), refusedName), f.clock.at)
			locked++
		}
	}
	if locked != planted {
		t.Fatalf("the case locked a directory under %d of the %d it planted", locked, planted)
	}
	tr := f.trimmer()

	report := tr.report(context.Background(), sweepOutcome{reason: "the sweep this walk's report goes with"})

	if len(report.Sizes) != shimwire.VolumeReportSizes {
		t.Fatalf("the report carries %d sizes, want the %d this launcher bounds it to", len(report.Sizes), shimwire.VolumeReportSizes)
	}
	for _, size := range report.Sizes {
		if size.Refused == "" {
			continue
		}
		if runes := utf8.RuneCountInString(size.Refused); runes > volumeReportPathRunes || !strings.HasSuffix(size.Refused, "…") {
			t.Errorf("the report names a refused read of %d runes, %q, want it cut at the %d bound with an ellipsis", runes, size.Refused, volumeReportPathRunes)
		}
	}
	lines := walkLines(f)
	if len(lines) != 1 {
		t.Fatalf("the trimmer wrote %d lines of the walk, want one: %q", len(lines), f.linesWritten())
	}
	carried := shimwire.VolumeReportSizes - len(freeableTargets(VolumeRoot, ReclaimableRoots))
	if listed := strings.Count(lines[0], `" at "`); listed != carried {
		t.Errorf("the walk's line names %d directories read in part, want the %d a report carries beside what a sweep can free", listed, carried)
	}
	if want := fmt.Sprintf("%d of them only in part", planted); !strings.Contains(lines[0], want) {
		t.Errorf("the walk's line does not say %q: %.400s", want, lines[0])
	}
	if want := fmt.Sprintf(", and %d more)", planted-carried); !strings.Contains(lines[0], want) {
		t.Errorf("the walk's line does not say %q, how many it left out: %.400s", want, lines[0])
	}
}

func TestEachReclaimableRootLiesInAPathTheWalkMeasuresFirst(t *testing.T) {
	t.Parallel()
	first := freeableTargets(VolumeRoot, ReclaimableRoots)
	for _, root := range ReclaimableRoots {
		if !slices.ContainsFunc(first, func(target walkTarget) bool {
			path := sizeWalk{root: VolumeRoot}.pathOf(target)
			return target.inside != "" && (root.Path == path || strings.HasPrefix(root.Path, path+"/"))
		}) {
			t.Errorf("the walk measures %v first, and %s lies in none of them", first, root.Path)
		}
	}
}

func allocatedWalkFileBytes(t *testing.T, path string) int64 {
	t.Helper()
	var stat syscall.Stat_t
	if err := syscall.Stat(path, &stat); err != nil {
		t.Fatal(err)
	}
	return stat.Blocks * 512
}

func sizedFile(t *testing.T, path string, size int, at time.Time) {
	t.Helper()
	mkdirFixture(t, filepath.Dir(path))
	data := make([]byte, size)
	_, _ = rand.NewChaCha8([32]byte{}).Read(data)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestTheWalkKeepsTheLargestSizesInTheOrderItMeasuredThem(t *testing.T) {
	t.Parallel()
	const small, build, big = 55, 5 << 20, 7 << 20
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := t.TempDir()
	var largestSmall int64
	for at := range small {
		path := filepath.Join(root, "scratch", fmt.Sprintf("small-%02d", at), "one")
		sizedFile(t, path, 1, clock.at.Add(-2*time.Hour))
		largestSmall = max(largestSmall, allocatedWalkFileBytes(t, path))
	}
	cache := filepath.Join(root, "go", "build")
	buildFile := filepath.Join(cache, "ab", "abcdef-a")
	sizedFile(t, buildFile, build, clock.at.Add(-2*time.Hour))
	cached := filepath.Join(root, "scratch", "cache")
	mkdirFixture(t, cached)
	mod := filepath.Join(root, "go", "mod")
	modFile := filepath.Join(mod, "module")
	sizedFile(t, modFile, big, clock.at.Add(-2*time.Hour))
	buildBytes, modBytes := allocatedWalkFileBytes(t, buildFile), allocatedWalkFileBytes(t, modFile)
	if modBytes <= largestSmall {
		t.Fatalf("the modules allocate %d B, want more than the largest small fixture's %d B", modBytes, largestSmall)
	}
	tr := newTrimFixture(t, 0).trimmer()
	tr.volumeRoot, tr.roots, tr.now = root, rebasedRoots(root), clock.now

	report := tr.report(context.Background(), sweepOutcome{reason: "the sweep this walk's report goes with"})

	want := []string{cache, cached, mod}
	for at := range shimwire.VolumeReportSizes - len(want) {
		want = append(want, filepath.Join(root, "scratch", fmt.Sprintf("small-%02d", at)))
	}
	if got := pathsOf(tr.walk.Sizes); !slices.Equal(got, want) {
		t.Errorf("the walk the trimmer keeps for the hour holds %d sizes:\n%v\nwant what a sweep can free, the empty one too, the largest of the others and the first small ones, in walk order:\n%v",
			len(got), got, want)
	}
	if got := pathsOf(report.Sizes); !slices.Equal(got, want) || report.SizesOmitted != small+3-shimwire.VolumeReportSizes {
		t.Errorf("the report carries\n%v\nand counts %d left out, want\n%v\nand %d", got, report.SizesOmitted, want, small+3-shimwire.VolumeReportSizes)
	}
	if report.Sizes[0].Bytes != buildBytes || report.Sizes[2].Bytes != modBytes {
		t.Errorf("the report carries the build cache at %d bytes and the modules at %d, want %d and %d allocated bytes", report.Sizes[0].Bytes, report.Sizes[2].Bytes, buildBytes, modBytes)
	}
}

//nolint:paralleltest // it measures the whole process's heap, which parallel tests allocate on.
func TestTheSizeWalkHoldsABatchOfALevelsNamesAndNotAllOfThem(t *testing.T) {
	t.Run("single links", func(t *testing.T) {
		checkSizeWalkHeap(t, 20000, false)
	})
	t.Run("small hard links", func(t *testing.T) {
		checkSizeWalkHeap(t, 50000, true)
	})
}

func checkSizeWalkHeap(t *testing.T, names int, hardLinked bool) {
	t.Helper()
	const sample, bound = 2000, 1 << 20
	dir := t.TempDir()
	wide := filepath.Join(dir, "target", "wide")
	mkdirFixture(t, wide)
	links := filepath.Join(dir, "links")
	if hardLinked {
		mkdirFixture(t, links)
	}
	name := func(at int) string {
		return filepath.Join(wide, fmt.Sprintf("%05d", at)+strings.Repeat("n", 195))
	}
	for at := range names {
		path := name(at)
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if hardLinked {
			if err := os.Link(path, filepath.Join(links, filepath.Base(path))); err != nil {
				t.Fatal(err)
			}
		}
	}
	filesystem, err := os.Open(wide)
	if err != nil {
		t.Fatal(err)
	}
	syncErr := unix.Syncfs(int(filesystem.Fd()))
	_ = filesystem.Close()
	if syncErr != nil {
		t.Fatal(syncErr)
	}
	var allocated int64
	for at := range names {
		allocated += allocatedWalkFileBytes(t, name(at))
	}
	held, err := openVolumeDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })

	live := func() uint64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return stats.HeapAlloc
	}
	before := live()
	asked, peak := 0, before
	ctx := walkTurn{Context: askedContext{Context: context.Background(), asked: func() {
		asked++
		if asked%sample == 0 {
			peak = max(peak, live())
		}
	}}}
	out := measureTree(ctx, held, "target", time.Now())
	if out.unread != "" || out.refused != 0 || out.cut || out.size.Bytes != allocated {
		t.Fatalf("the walk read %+v, want the %d allocated bytes of the %d files whole", out, allocated, names)
	}
	if asked != names+1 {
		t.Fatalf("the walk asked its context %d times, want once for the directory and once for each of its %d names", asked, names)
	}
	rise := peak - before
	t.Logf("heap walk sampled %d names, peak live heap rose %d bytes", names, rise)
	if rise > bound {
		t.Errorf("the live heap rose %d bytes over the walk of a directory of %d names, want no more than %d", rise, names, bound)
	}
}

type askedContext struct {
	context.Context
	asked func()
}

func (c askedContext) Done() <-chan struct{} {
	c.asked()
	return c.Context.Done()
}

func TestAFileBesideTheDirectoriesOfAChildIsASizeOfItsOwn(t *testing.T) {
	t.Parallel()
	const big = 7 << 20
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := t.TempDir()
	sizedFile(t, filepath.Join(root, "scratch", "tmp", "one"), 1, clock.at.Add(-2*time.Hour))
	image := filepath.Join(root, "scratch", "big.img")
	sizedFile(t, image, big, clock.at.Add(-2*time.Hour))
	if err := os.Symlink("tmp", filepath.Join(root, "scratch", "tmp-link")); err != nil {
		t.Fatal(err)
	}

	walk := walkOf(root, clock, &fakeTicks{}, measureTree).run(context.Background())

	want := []string{filepath.Join(root, "scratch", "tmp"), image}
	if got := pathsOf(walk.Sizes); !slices.Equal(got, want) {
		t.Fatalf("the walk measured %v, want %v: the file beside the directory, and no size for the link, which holds no bytes", got, want)
	}
	if allocated := allocatedWalkFileBytes(t, image); walk.Sizes[1].Bytes != allocated || walk.Sizes[1].BytesOverHour != allocated {
		t.Errorf("the walk measured %s as %+v, want its %d allocated bytes, all older than an hour", image, walk.Sizes[1], allocated)
	}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		under := 0
		for _, size := range walk.Sizes {
			if path == size.Path || strings.HasPrefix(path, size.Path+"/") {
				under++
			}
		}
		if under != 1 {
			t.Errorf("%s lies under %d of the sizes the walk measured, want exactly 1", path, under)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTheWalkDescendsNoDeeperThanItsDepthAndCountsTheRestRefused(t *testing.T) {
	t.Parallel()
	const reached, past = 3, 5
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := t.TempDir()
	target := filepath.Join(root, "scratch", "deep")
	chain := target
	var reachedBytes int64
	for level := 1; level <= volumeWalkDepth+1; level++ {
		chain = filepath.Join(chain, fmt.Sprintf("d%02d", level))
		if level == volumeWalkDepth {
			path := filepath.Join(chain, "reached")
			sizedFile(t, path, reached, clock.at.Add(-2*time.Hour))
			reachedBytes = allocatedWalkFileBytes(t, path)
		}
	}
	sizedFile(t, filepath.Join(chain, "past"), past, clock.at.Add(-2*time.Hour))

	walk := walkOf(root, clock, &fakeTicks{}, measureTree).run(context.Background())

	if walk.Partial || len(walk.Missing) != 0 {
		t.Errorf("the walk is partial %t and missing %v, want it at its end with nothing unmeasured: a level it does not descend to ends nothing", walk.Partial, walk.Missing)
	}
	at := slices.IndexFunc(walk.Sizes, func(size shimwire.LauncherVolumeSize) bool { return size.Path == target })
	if at < 0 {
		t.Fatalf("the walk did not measure %s: %+v", target, walk.Sizes)
	}
	size := walk.Sizes[at]
	if size.Bytes != reachedBytes {
		t.Errorf("the walk measured %d bytes under the chain, want the %d allocated by the file at the deepest level it opens", size.Bytes, reachedBytes)
	}
	if want := refusedPath(target, fmt.Sprintf("d%02d", volumeWalkDepth+1), volumeWalkDepth+1); size.Refused != want || size.Refusals != 1 {
		t.Errorf("the walk names %q with %d refusals, want %q and 1: the directory past its depth, by its name and depth", size.Refused, size.Refusals, want)
	}
}
