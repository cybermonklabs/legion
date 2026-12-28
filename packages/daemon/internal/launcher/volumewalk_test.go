//go:build linux

package launcher

import (
	"context"
	"errors"
	"fmt"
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

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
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

func walkOf(root string, clock *fakeClock, ticks *fakeTicks, measure func(context.Context, *dirHandle, string, time.Time) measured) sizeWalk {
	return sizeWalk{root: root, now: clock.now, after: ticks.make, budget: volumeWalkBudget, measure: measure}
}

func TestTheWalkMeasuresTwoLevelsUnderTheRootInItsOwnOrder(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := walkTree(t, clock.at.Add(-2*time.Hour))
	result := walkOf(root, clock, &fakeTicks{}, measureTree).run(context.Background())

	want := []string{
		"scratch/bun", "scratch/cache", "scratch/tmp",
		"go/build", "go/mod",
		"archive", "lost+found.txt", "uv/cache", "uv/python", "workspaces/cybermonklabs",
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
	for _, size := range result.Sizes {
		if size.Bytes == 0 {
			t.Errorf("the walk measured %s at no bytes, want the file this tree puts under every one", size.Path)
		}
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
		"fresh": {clock.at.Add(-10 * time.Minute), 100},
		"hour":  {clock.at.Add(-2 * time.Hour), 20},
		"day":   {clock.at.Add(-48 * time.Hour), 3},
	}
	for name, file := range written {
		path := filepath.Join(measured, name)
		if err := os.WriteFile(path, make([]byte, file.bytes), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, file.at, file.at); err != nil {
			t.Fatal(err)
		}
	}

	result := walkOf(root, clock, &fakeTicks{}, measureTree).run(context.Background())
	at := slices.IndexFunc(result.Sizes, func(size shimwire.LauncherVolumeSize) bool { return size.Path == measured })
	if at < 0 {
		t.Fatalf("the walk did not measure %s at all: %+v", measured, result.Sizes)
	}
	size := result.Sizes[at]
	switch {
	case size.Bytes != 123:
		t.Errorf("%s holds %d B, want the 123 of the three files in it", measured, size.Bytes)
	case size.BytesOverHour != 23:
		t.Errorf("%s holds %d B older than an hour, want the 23 of the two files written before it", measured, size.BytesOverHour)
	case size.BytesOverDay != 3:
		t.Errorf("%s holds %d B older than a day, want the 3 of the one file written before it", measured, size.BytesOverDay)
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
	for _, file := range []struct {
		name  string
		age   time.Duration
		bytes int
	}{
		{"an-hour", time.Hour, 1},
		{"a-second-past-an-hour", time.Hour + time.Second, 10},
		{"a-day", 24 * time.Hour, 100},
		{"a-second-past-a-day", 24*time.Hour + time.Second, 1000},
	} {
		path, at := filepath.Join(measured, file.name), clock.at.Add(-file.age)
		if err := os.WriteFile(path, make([]byte, file.bytes), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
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
	if size.Bytes != 1111 {
		t.Errorf("%s holds %d B, want the 1111 of the four files in it", measured, size.Bytes)
	}
	if size.BytesOverHour != 1110 {
		t.Errorf("%s holds %d B older than an hour, want the 1110 of the three files a second or more past the hour: the file exactly an hour old is not more than an hour old", measured, size.BytesOverHour)
	}
	if size.BytesOverDay != 1000 {
		t.Errorf("%s holds %d B older than a day, want the 1000 of the file a second past the day: the file exactly a day old is not more than a day old", measured, size.BytesOverDay)
	}
}

func TestTheWalkEndsOnItsBudgetAgainstAWalkerThatBlocks(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := walkTree(t, clock.at.Add(-2*time.Hour))
	ticks := &fakeTicks{}
	reached := make(chan struct{})
	calls := 0
	measure := func(ctx context.Context, _ *dirHandle, _ string, _ time.Time) measured {
		calls++
		if calls <= 2 {
			return measured{size: shimwire.LauncherVolumeSize{Bytes: int64(calls)}}
		}
		close(reached)
		<-ctx.Done()
		return measured{cut: true}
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

	want := []string{filepath.Join(root, "scratch", "bun"), filepath.Join(root, "scratch", "cache")}
	var got []string
	for _, size := range result.Sizes {
		got = append(got, size.Path)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the walk produced %v, want the first two of its own order %v", got, want)
	}
	if !result.Partial {
		t.Error("the walk that was cut is not marked partial")
	}
	missing := missingPaths(result.Missing)
	if len(missing) == 0 || missing[0] != filepath.Join(root, "scratch", "tmp") {
		t.Errorf("the walk named %v as missing, want the directory it was cut in and everything after it", missing)
	}
	if slices.Contains(missing, want[0]) {
		t.Errorf("the walk named %s both measured and missing", want[0])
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
	if size, ok := sizeOf(auxiliary); ok && (size.Bytes != 1 || size.Refused != first || size.Refusals != 2) {
		t.Errorf("the walk measured the auxiliary directory as %+v, want the 1 B it could read, refused first at %s and 2 refusals in all", size, first)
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
		measure: func(ctx context.Context, dir *dirHandle, name string, at time.Time) measured {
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

	targets, result := sizeWalk{root: root}.targets(ctx, held)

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

	targets, result := sizeWalk{root: root}.targets(ctx, held)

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
	result := walkOf(root, clock, &fakeTicks{}, func(ctx context.Context, dir *dirHandle, name string, at time.Time) measured {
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
	bait := t.TempDir()
	if err := os.Symlink(bait, filepath.Join(root, "zz")); err != nil {
		t.Fatal(err)
	}
	const baitFileBytes = 64 * 1024
	baitBytes := int64(0)
	for _, name := range []string{"bun", "cache", "tmp"} {
		under := filepath.Join(bait, "sh", name)
		mkdirFixture(t, under)
		if err := os.WriteFile(filepath.Join(under, "secrets.json"), make([]byte, baitFileBytes), 0o600); err != nil {
			t.Fatal(err)
		}
		baitBytes += baitFileBytes
	}
	if baitBytes == 0 {
		t.Fatal("the bait tree holds no bytes at all, so a walk that read it whole would look like one that read none of it")
	}

	swapped := filepath.Join(root, volumeScratchDir)
	swaps := 0
	measure := func(ctx context.Context, dir *dirHandle, name string, at time.Time) measured {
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
		if size.Bytes >= baitFileBytes {
			t.Errorf("the walk measured %s at %d B, and no directory of this volume holds a file over one byte: it read through the relative link and across the absolute one, into %s", size.Path, size.Bytes, bait)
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
	if measured >= baitFileBytes {
		t.Errorf("the walk measured %d B over %d directories, and every file the volume itself holds is one byte: it read the %d B tree the links lead to",
			measured, len(result.Sizes), baitBytes)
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
	tr.measure = func(_ context.Context, _ *dirHandle, _ string, _ time.Time) measured {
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
	tr.measure = func(_ context.Context, _ *dirHandle, _ string, _ time.Time) measured {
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
	before := f.ticks.count()
	if walk := tr.sizes(context.Background()); walk.Partial {
		t.Fatalf("the walk was cut, want it whole: the budget's clock never ticks in this case: %+v", walk)
	}
	if made := f.ticks.count() - before; made != 1 {
		t.Fatalf("the walk made %d clocks, want the one its budget runs on", made)
	}
	if period := f.ticks.periodOf(before); period != time.Minute {
		t.Errorf("the trimmer's walk asked for a budget of %s, want a minute", period)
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
		if size.Path != pack || size.Refused != refused || size.Refusals != 1 || size.Bytes != 1 {
			t.Errorf("the report carries %+v, want %s at the 1 B the walk could read, refused once at %s", size, pack, refused)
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
	tr.measure = func(ctx context.Context, dir *dirHandle, name string, at time.Time) measured {
		calls++
		if calls > 2 {
			return measured{cut: true}
		}
		return measureTree(ctx, dir, name, at)
	}

	report := tr.report(context.Background(), sweepOutcome{reason: "the sweep this walk's report goes with"})

	if !report.SizesPartial || len(report.Sizes) != 2 || len(report.SizesMissing) == 0 {
		t.Fatalf("the report of a walk cut at its third target is partial %t with %d sizes and %q unmeasured, want partial, the two it measured and the rest named",
			report.SizesPartial, len(report.Sizes), report.SizesMissing)
	}
	lines := walkLines(f)
	if len(lines) != 1 {
		t.Fatalf("the trimmer wrote %d lines of the walk, want one: %q", len(lines), f.linesWritten())
	}
	for _, want := range []string{"was cut by its budget or the container's stop before it reached every target",
		"measured 2 sizes", fmt.Sprintf("left %d unmeasured", len(report.SizesMissing)), strconv.Quote(report.SizesMissing[0].Path)} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("the walk's line does not say %q: %s", want, lines[0])
		}
	}
	if strings.Contains(lines[0], "only in part") {
		t.Errorf("the walk's line says a directory was read in part, and no read was refused: %s", lines[0])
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
			sizedFile(t, filepath.Join(scratch, entry.Name(), "bulk"), 1<<20, f.clock.at)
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
	if listed := strings.Count(lines[0], `" at "`); listed != shimwire.VolumeReportSizes {
		t.Errorf("the walk's line names %d directories read in part, want the %d a report carries", listed, shimwire.VolumeReportSizes)
	}
	if want := fmt.Sprintf("%d of them only in part", planted); !strings.Contains(lines[0], want) {
		t.Errorf("the walk's line does not say %q: %.400s", want, lines[0])
	}
	if want := fmt.Sprintf(", and %d more)", planted-shimwire.VolumeReportSizes); !strings.Contains(lines[0], want) {
		t.Errorf("the walk's line does not say %q, how many it left out: %.400s", want, lines[0])
	}
}

func TestTheWalksFirstTwoChildrenAreTheOnesTheReclaimableRootsLieUnder(t *testing.T) {
	t.Parallel()
	under := map[string]int{}
	for _, root := range ReclaimableRoots {
		relative := root.Path[len(VolumeRoot)+1:]
		child, _, _ := strings.Cut(relative, "/")
		under[child]++
	}
	for _, want := range []string{volumeScratchDir, volumeGoDir} {
		if under[want] == 0 {
			t.Errorf("no reclaimable root lies under %s/%s, which the walk measures first: %v", VolumeRoot, want, ReclaimableRoots)
		}
	}
	if len(under) != 2 {
		t.Errorf("the reclaimable roots lie under %v, want the two children the walk measures first", under)
	}
}

func sizedFile(t *testing.T, path string, size int64, at time.Time) {
	t.Helper()
	mkdirFixture(t, filepath.Dir(path))
	writeAged(t, path, at)
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestTheWalkKeepsTheLargestSizesInTheOrderItMeasuredThem(t *testing.T) {
	t.Parallel()
	const empty, build = 55, 5 << 20
	clock := &fakeClock{at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	root := t.TempDir()
	for at := range empty {
		mkdirFixture(t, filepath.Join(root, "scratch", fmt.Sprintf("empty-%02d", at)))
	}
	cache := filepath.Join(root, "go", "build")
	sizedFile(t, filepath.Join(cache, "ab", "abcdef-a"), build, clock.at.Add(-2*time.Hour))
	tr := newTrimFixture(t, 0).trimmer()
	tr.volumeRoot, tr.now = root, clock.now

	report := tr.report(context.Background(), sweepOutcome{reason: "the sweep this walk's report goes with"})

	var want []string
	for at := range shimwire.VolumeReportSizes - 1 {
		want = append(want, filepath.Join(root, "scratch", fmt.Sprintf("empty-%02d", at)))
	}
	want = append(want, cache)
	if got := pathsOf(tr.walk.Sizes); !slices.Equal(got, want) {
		t.Errorf("the walk the trimmer keeps for the hour holds %d sizes:\n%v\nwant the build cache and the first %d empty directories, in walk order:\n%v",
			len(got), got, shimwire.VolumeReportSizes-1, want)
	}
	if got := pathsOf(report.Sizes); !slices.Equal(got, want) || report.SizesOmitted != empty+1-shimwire.VolumeReportSizes {
		t.Errorf("the report carries\n%v\nand counts %d left out, want\n%v\nand %d", got, report.SizesOmitted, want, empty+1-shimwire.VolumeReportSizes)
	}
	if last := report.Sizes[len(report.Sizes)-1]; last.Bytes != build {
		t.Errorf("the report carries the build cache at %d bytes, want %d", last.Bytes, build)
	}
}

//nolint:paralleltest // it measures the whole process's heap, which parallel tests allocate on.
func TestTheSizeWalkHoldsABatchOfALevelsNamesAndNotAllOfThem(t *testing.T) {
	const names, sample, bound = 20000, 2000, 1 << 20
	dir := t.TempDir()
	wide := filepath.Join(dir, "target", "wide")
	mkdirFixture(t, wide)
	for at := range names {
		if err := os.WriteFile(filepath.Join(wide, fmt.Sprintf("%05d", at)+strings.Repeat("n", 195)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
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
	ctx := askedContext{Context: context.Background(), asked: func() {
		asked++
		if asked%sample == 0 {
			peak = max(peak, live())
		}
	}}
	out := measureTree(ctx, held, "target", time.Now())
	if out.unread != "" || out.refused != 0 || out.cut || out.size.Bytes != names {
		t.Fatalf("the walk read %+v, want the %d bytes of the %d files whole", out, names, names)
	}
	if asked != names+1 {
		t.Fatalf("the walk asked its context %d times, want once for the directory and once for each of its %d names", asked, names)
	}
	if rise := peak - before; rise > bound {
		t.Errorf("the live heap rose %d bytes over the walk of a directory of %d names, want no more than %d: the walk held the level whole", rise, names, bound)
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

	want := []string{image, filepath.Join(root, "scratch", "tmp")}
	if got := pathsOf(walk.Sizes); !slices.Equal(got, want) {
		t.Fatalf("the walk measured %v, want %v: the file beside the directory, and no size for the link, which holds no bytes", got, want)
	}
	if walk.Sizes[0].Bytes != big || walk.Sizes[0].BytesOverHour != big {
		t.Errorf("the walk measured %s as %+v, want its %d bytes, all older than an hour", image, walk.Sizes[0], big)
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
	for level := 1; level <= volumeWalkDepth+1; level++ {
		chain = filepath.Join(chain, fmt.Sprintf("d%02d", level))
		if level == volumeWalkDepth {
			sizedFile(t, filepath.Join(chain, "reached"), reached, clock.at.Add(-2*time.Hour))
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
	if size.Bytes != reached {
		t.Errorf("the walk measured %d bytes under the chain, want the %d of the file at the deepest level it opens and not the %d past it", size.Bytes, reached, past)
	}
	if want := refusedPath(target, fmt.Sprintf("d%02d", volumeWalkDepth+1), volumeWalkDepth+1); size.Refused != want || size.Refusals != 1 {
		t.Errorf("the walk names %q with %d refusals, want %q and 1: the directory past its depth, by its name and depth", size.Refused, size.Refusals, want)
	}
}
