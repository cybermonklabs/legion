//go:build linux

package launcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func TestABudgetThatRunsOutInsideAnEntrysWalkCutsTheListingThere(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	bun := f.roots[3]
	if bun.Entry != ImmediateChildren {
		t.Fatalf("the fourth reclaimable root is %+v, want bun's install cache", bun)
	}
	old := f.clock.at.Add(-3 * time.Hour)
	entry := filepath.Join(bun.Path, "deep-tool")
	levels := []string{entry}
	for at := range 10 {
		levels = append(levels, filepath.Join(levels[len(levels)-1], fmt.Sprintf("level-%02d", at)))
	}
	mkdirFixture(t, levels[len(levels)-1])
	writeAged(t, filepath.Join(levels[len(levels)-1], "out"), old)
	for _, level := range slices.Backward(levels) {
		if err := os.Chtimes(level, old, old); err != nil {
			t.Fatal(err)
		}
	}
	f.clock.step = time.Minute
	f.useVolume(steady(90))
	f.setSettings(trimSettings())

	out := f.trimmer().sweep(context.Background(), *trimSettings(), steady(90)(0))

	if !f.exists(entry) {
		t.Errorf("the sweep deleted %s, whose walk ran past the budget: the listing read its age after the budget had run out", entry)
	}
	if out.deletions != 0 {
		t.Errorf("the sweep deleted %d entries, want none: the budget ran out inside the listing", out.deletions)
	}
	if !strings.Contains(out.reason, "budget") {
		t.Errorf("the sweep stopped because %q, want the budget named", out.reason)
	}
}

func TestOnlyADirectoryNamedAsGoNamesAShardIsOpenedAsOne(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	cache := f.roots[1]
	if cache.Entry != GoCacheEntries {
		t.Fatalf("the second reclaimable root is %+v, want the Go build cache", cache)
	}
	const others = 300
	names := []string{"AB", "abc", "0g"}
	for at := len(names); at < others; at++ {
		names = append(names, fmt.Sprintf("made-by-a-role-%03d", at))
	}
	for _, name := range names {
		mkdirFixture(t, filepath.Join(cache.Path, name))
	}
	entry := filepath.Join(cache.Path, "ab", fmt.Sprintf("%064x-a", 0xab))
	mkdirFixture(t, filepath.Dir(entry))
	writeAged(t, entry, f.clock.at.Add(-3*time.Hour))
	f.useVolume(steady(90))
	f.setSettings(trimSettings())

	tr := f.trimmer()
	var shards []string
	tr.removals = func(cover RoleCover, dirs []*sweepDir) (entryRemover, error) {
		for _, dir := range dirs {
			if dir.shard != "" {
				shards = append(shards, dir.shard)
			}
		}
		return inProcessRemovals(cover, dirs)
	}
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	if want := []string{"00", "ab"}; !slices.Equal(shards, want) {
		t.Errorf("the sweep held %d shard directories open, want %v alone: %d of them were named by a role; held %v",
			len(shards), want, len(shards)-len(want), shards[:min(len(shards), 10)])
	}
	if f.exists(entry) {
		t.Errorf("the cache entry %s is still there, want it deleted: %s", entry, out.reason)
	}
	for _, name := range names {
		if !f.exists(filepath.Join(cache.Path, name)) {
			t.Errorf("the directory %s is gone, want a directory the sweep passed over left alone", name)
		}
	}
	if said := f.logged(fmt.Sprintf("holds %d directories not named as a shard is", others)); said != 1 {
		t.Errorf("the sweep said %d times that the root holds %d directories that are no shard, want once", said, others)
	}
	f.assertPrefixed()
}

func TestTheUsedPathSetKeepsOnlyPathsUnderTheRoots(t *testing.T) {
	t.Parallel()
	const (
		mapped = "/legion/scratch/cache/ms-playwright/chromium-1200/chrome-linux/chrome"
		held   = "/legion/go/build/ab/abcdefabcdefabcdefabcdefabcdefab-a"
	)
	process := fixtureProcess{pid: 101, cwd: "/legion/workspaces/acme/widgets", exe: "/usr/bin/node", root: "/"}
	for at := range 400 {
		process.maps = append(process.maps, fmt.Sprintf("/usr/lib/x86_64-linux-gnu/lib%03d.so.1", at))
	}
	process.maps = append(process.maps, mapped, "/legion/scratch/cache-other/lib.so", "/legion/go/buildx/lib.so")
	for at := range 300 {
		process.fds = append(process.fds, fmt.Sprintf("/legion/workspaces/acme/widgets/src/file-%03d.go", at))
	}
	process.fds = append(process.fds, held)
	proc, _ := writeProcFixture(t, process)

	used := readUsedPaths(proc, reclaimableRootPaths(), os.Getpid())

	if len(used.Refused) > 0 {
		t.Fatalf("the fixture was refused: %v", used.Refused)
	}
	if want := []string{held, mapped}; !slices.Equal(used.paths, want) {
		t.Errorf("the set holds %d paths, want %v alone; the first of them are %v", len(used.paths), want, used.paths[:min(len(used.paths), 5)])
	}
	if !used.Covers("/legion/scratch/cache/ms-playwright") || !used.Covers("/legion/go/build/ab/abcdefabcdefabcdefabcdefabcdefab-a") {
		t.Errorf("Covers answers no for the two entries the process uses; the set holds %v", used.paths)
	}
}

func TestAMapsLineLongerThanTheBufferStillMarksItsEntryUsed(t *testing.T) {
	t.Parallel()
	const (
		entry = "/legion/scratch/cache/deep-tool"
		after = "/legion/go/build/cd/cdefabcdefabcdefabcdefabcdefabcd-d"
	)
	long := entry + "/" + strings.Repeat("d/", procMapsReadBytes) + "lib.so"
	outside := "/usr/lib/" + strings.Repeat("d/", procMapsReadBytes) + "lib.so"
	proc, _ := writeProcFixture(t, fixtureProcess{pid: 102, maps: []string{outside, long, after}})

	used := readUsedPaths(proc, reclaimableRootPaths(), os.Getpid())

	if len(used.Refused) > 0 {
		t.Fatalf("the fixture was refused: %v", used.Refused)
	}
	if !used.Covers(entry) {
		t.Errorf("Covers(%s) = false, want the entry a process maps a file deep under to count as used", entry)
	}
	if !used.Covers(after) {
		t.Errorf("Covers(%s) = false, want the line after the long one read", after)
	}
	if used.Holds("/legion/scratch/cache") {
		t.Error("Holds(/legion/scratch/cache) = true, want the cut path to be no hold of the root it lies under")
	}
	for _, path := range used.paths {
		if len(path) > procMapsReadBytes {
			t.Errorf("the set holds a path of %d bytes, want none longer than the %d-byte buffer", len(path), procMapsReadBytes)
		}
		if strings.HasPrefix(path, "/usr/") {
			t.Errorf("the set holds %.60s…, a path outside every root", path)
		}
	}
}

func TestASweepsReasonNamesAtMostTwentyFiveRefusals(t *testing.T) {
	t.Parallel()
	const refusedProcesses = 40
	f := newTrimFixture(t, 1)
	for at := range refusedProcesses {
		placeRefusedProcess(t, f.proc, 6000+at, filepath.Join(f.root, "scratch"))
	}
	f.useVolume(steady(90))
	f.setSettings(trimSettings())

	tr := f.trimmer()
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	if carried := len(tr.refusedReads) + tr.refusedDropped; carried != refusedProcesses {
		t.Fatalf("the sweep handed the trimmer %d refusals, kept or counted, want the %d processes this case made unreadable", carried, refusedProcesses)
	}
	if named := strings.Count(out.reason, "process "); named != 25 {
		t.Errorf("the reason names %d refused processes, want 25: %q", named, out.reason)
	}
	if !strings.Contains(out.reason, "; and 15 more)") {
		t.Errorf("the reason does not say how many more there were: %q", out.reason)
	}
}

func TestASweepsReasonNamesTwentyFiveRefusalsWholeAndSaysOfATwentySixth(t *testing.T) {
	t.Parallel()
	const most = 25
	refusals := make([]string, most+1)
	for at := range refusals {
		refusals[at] = fmt.Sprintf("process %d: fd: permission denied", 6000+at)
	}
	if said := refusalsSaid(refusals[:most]); said != strings.Join(refusals[:most], "; ") {
		t.Errorf("the reason names %d refusals as %q, want all %d of them joined and nothing said of more", most, said, most)
	}
	said := refusalsSaid(refusals)
	if want := strings.Join(refusals[:most], "; ") + "; and 1 more"; said != want {
		t.Errorf("the reason names %d refusals as %q, want the first %d and one more counted: %q", most+1, said, most, want)
	}
}

func TestASweepNamesTenEntriesOfARootItPassesOverAndCountsTheRest(t *testing.T) {
	t.Parallel()
	const links = 50
	f := newTrimFixture(t, 0)
	bun := f.roots[3]
	if bun.Entry != ImmediateChildren {
		t.Fatalf("the fourth reclaimable root is %+v, want bun's install cache", bun)
	}
	target := t.TempDir()
	for at := range links {
		if err := os.Symlink(target, filepath.Join(bun.Path, fmt.Sprintf("link-%02d", at))); err != nil {
			t.Fatal(err)
		}
	}
	f.useVolume(steady(90))
	f.setSettings(trimSettings())

	f.trimmer().sweep(context.Background(), *trimSettings(), steady(90)(0))

	if named := f.logged("is passed over: "); named != 10 {
		t.Errorf("the sweep named %d links it passed over, want the first 10", named)
	}
	if said := f.logged(fmt.Sprintf("%d more entries of the reclaimable root %s were passed over in this sweep", links-10, bun.Path)); said != 1 {
		t.Errorf("the sweep said %d times how many more it passed over, want once; it wrote %d lines", said, len(f.linesWritten()))
	}
	f.assertPrefixed()
}

func TestASweepNamesTenPassedOverEntriesWithNoCountAndCountsAnEleventh(t *testing.T) {
	t.Parallel()
	const named = 10
	for _, links := range []int{named, named + 1} {
		t.Run(fmt.Sprintf("%d links", links), func(t *testing.T) {
			f := newTrimFixture(t, 0)
			bun := f.roots[3]
			if bun.Entry != ImmediateChildren {
				t.Fatalf("the fourth reclaimable root is %+v, want bun's install cache", bun)
			}
			target := t.TempDir()
			for at := range links {
				if err := os.Symlink(target, filepath.Join(bun.Path, fmt.Sprintf("link-%02d", at))); err != nil {
					t.Fatal(err)
				}
			}
			f.useVolume(steady(90))
			f.setSettings(trimSettings())

			f.trimmer().sweep(context.Background(), *trimSettings(), steady(90)(0))

			if said := f.logged("is passed over: "); said != named {
				t.Errorf("the sweep named %d of the %d links it passed over, want %d", said, links, named)
			}
			counted := f.logged("more entries of the reclaimable root")
			switch {
			case links == named && counted != 0:
				t.Errorf("the sweep that passed over %d links wrote %d lines counting more, want none: it named every one; it wrote %q", links, counted, f.linesWritten())
			case links > named && (counted != 1 || f.logged(fmt.Sprintf("1 more entries of the reclaimable root %s were passed over", bun.Path)) != 1):
				t.Errorf("the sweep that passed over %d links wrote %d lines counting more, want one counting the one past the %d named; it wrote %q", links, counted, named, f.linesWritten())
			}
			f.assertPrefixed()
		})
	}
}

func TestAnAgeThatCannotBeReadIsLoggedAtASizeItsDepthDoesNotSet(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("the test process is root, which reads a mode-000 directory: an age read that fails cannot be staged for it")
	}
	line := func(depth int) string {
		f := newTrimFixture(t, 0)
		entry := filepath.Join(f.roots[3].Path, "chain-tool")
		chain := entry
		for level := range depth {
			chain = filepath.Join(chain, fmt.Sprintf("%04d-level", level))
		}
		locked := filepath.Join(chain, "locked")
		mkdirFixture(t, locked)
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
		f.useVolume(steady(90))
		f.setSettings(trimSettings())

		f.trimmer().sweep(context.Background(), *trimSettings(), steady(90)(0))
		var said []string
		for _, written := range f.linesWritten() {
			if strings.Contains(written, "chain-tool") && strings.Contains(written, "could not be read") {
				said = append(said, written)
			}
		}
		if len(said) != 1 {
			t.Fatalf("the sweep wrote %d lines of the entry %s whose age it could not read at %d deep, want one: %q", len(said), entry, depth, f.linesWritten())
		}
		if !strings.Contains(said[0], "locked") {
			t.Errorf("the line at %d deep does not name locked, the directory the read failed on: %.300s", depth, said[0])
		}
		return said[0]
	}

	shallow, deep := line(2), line(volumeWalkDepth-1)
	if grown := len(deep) - len(shallow); grown > 16 {
		t.Errorf("the line for an entry %d deep is %d bytes, %d more than the %d of one 2 deep: its size is set by the depth a role made, not by the names in it: %.200s…",
			volumeWalkDepth-1, len(deep), grown, len(shallow), deep)
	}
}

func TestTheGuardWalkDescendsNoDeeperThanTheWalkDepthAndTheEntryIsPassedOver(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	bun := f.roots[3]
	if bun.Entry != ImmediateChildren {
		t.Fatalf("the fourth reclaimable root is %+v, want bun's install cache", bun)
	}
	old := f.clock.at.Add(-3 * time.Hour)
	chain := func(name string, depth int) string {
		levels := []string{filepath.Join(bun.Path, name)}
		for level := 1; level <= depth; level++ {
			levels = append(levels, filepath.Join(levels[len(levels)-1], fmt.Sprintf("d%02d", level)))
		}
		mkdirFixture(t, levels[len(levels)-1])
		writeAged(t, filepath.Join(levels[len(levels)-1], "out"), old)
		for _, level := range slices.Backward(levels) {
			if err := os.Chtimes(level, old, old); err != nil {
				t.Fatal(err)
			}
		}
		return levels[0]
	}
	reached, past := chain("reached-tool", volumeWalkDepth), chain("past-tool", volumeWalkDepth+1)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())

	f.trimmer().sweep(context.Background(), *trimSettings(), steady(90)(0))

	if f.exists(reached) {
		t.Errorf("the sweep left %s, %d levels deep and every time in it old: the walk must reach its foot", reached, volumeWalkDepth)
	}
	if !f.exists(past) {
		t.Errorf("the sweep deleted %s, a level deeper than the guards' walk descends: its age was never read whole", past)
	}
	failed := fmt.Sprintf("walk %q (depth %d): %v", fmt.Sprintf("past-tool/.../d%02d", volumeWalkDepth+1), volumeWalkDepth+1, errWalkTooDeep)
	if said := f.logged(fmt.Sprintf("the age of %q could not be read and it is passed over: %s", past, failed)); said != 1 {
		t.Errorf("the sweep wrote %d lines passing %s over for the directory past the depth, want one ending %q: %q", said, past, failed, f.linesWritten())
	}
}

func TestEveryReportTheTrimmerBoundsIsOneTheDaemonTakes(t *testing.T) {
	t.Parallel()
	const past = 7
	tr := newTrimFixture(t, 0).trimmer()
	over := shimwire.LauncherVolumeReport{
		Trimmer: tr.id, Episode: 1, RaisedBy: shimwire.VolumeEpisodeFirst,
		Sizes:        make([]shimwire.LauncherVolumeSize, shimwire.VolumeReportSizes+past),
		SizesMissing: make([]shimwire.LauncherVolumeMissing, shimwire.VolumeReportSizesMissing+past),
		Faults:       make([]string, shimwire.VolumeReportFaults+past),
	}
	for at := range shimwire.VolumeReportRefusedReads + past {
		over.RefusedReads = append(over.RefusedReads, fmt.Sprintf("process %d: /proc/%d/fd: permission denied", at, at))
	}
	if err := over.Validate(); err == nil {
		t.Fatal("the daemon takes a report holding every list past its cap, so the bound below is held to nothing")
	}

	bounded := tr.bound(over)

	if err := bounded.Validate(); err != nil {
		t.Errorf("the daemon refuses the report this launcher bounded: %v", err)
	}
	for _, list := range []struct {
		name            string
		held, cap, left int
	}{
		{"sizes", len(bounded.Sizes), shimwire.VolumeReportSizes, bounded.SizesOmitted},
		{"unmeasured directories", len(bounded.SizesMissing), shimwire.VolumeReportSizesMissing, bounded.SizesMissingOmitted},
		{"refused reads", len(bounded.RefusedReads), shimwire.VolumeReportRefusedReads, bounded.RefusedReadsOmitted},
		{"faults", len(bounded.Faults), shimwire.VolumeReportFaults, bounded.FaultsOmitted},
	} {
		if list.held != list.cap || list.left != past {
			t.Errorf("the bounded report holds %d %s and counts %d left out, want the cap of %d and the %d past it", list.held, list.name, list.left, list.cap, past)
		}
	}
}

func TestEveryListOfAReportOneEntryPastItsCapIsCutToItAndOneAtItIsCarriedWhole(t *testing.T) {
	t.Parallel()
	const sizes, missing, refused, faults = 50, 50, 25, 3
	tr := newTrimFixture(t, 0).trimmer()
	for _, past := range []int{0, 1} {
		report := tr.bound(shimwire.LauncherVolumeReport{
			Trimmer: tr.id, Episode: 1, RaisedBy: shimwire.VolumeEpisodeFirst,
			Sizes:        make([]shimwire.LauncherVolumeSize, sizes+past),
			SizesMissing: make([]shimwire.LauncherVolumeMissing, missing+past),
			RefusedReads: make([]string, refused+past),
			Faults:       make([]string, faults+past),
		})
		for _, list := range []struct {
			name            string
			held, cap, left int
		}{
			{"sizes", len(report.Sizes), sizes, report.SizesOmitted},
			{"unmeasured paths", len(report.SizesMissing), missing, report.SizesMissingOmitted},
			{"refused reads", len(report.RefusedReads), refused, report.RefusedReadsOmitted},
			{"faults", len(report.Faults), faults, report.FaultsOmitted},
		} {
			if list.held != list.cap || list.left != past {
				t.Errorf("a report of %d %s is bounded to %d of them with %d counted left out, want the cap of %d and the %d past it counted", list.cap+past, list.name, list.held, list.left, list.cap, past)
			}
		}
		if err := report.Validate(); err != nil {
			t.Errorf("the daemon refuses the report this launcher bounded from lists %d past their caps: %v", past, err)
		}
	}
}

func TestTheTrimmerHoldsTheNewestThreeFaultsAndCountsAFourth(t *testing.T) {
	t.Parallel()
	const most = 3
	tr := newTrimFixture(t, 0).trimmer()
	for at := range most + 1 {
		if off := tr.fault(fmt.Sprintf("panic %d", at), []byte("the stack")); off {
			t.Fatalf("fault %d switched the trimmer off, want it on: no two of them are in a row", at+1)
		}
		tr.ran(readingRow)
		held, dropped := min(at+1, most), max(0, at+1-most)
		if len(tr.faults) != held || tr.faultsDropped != dropped {
			t.Errorf("after %d faults the trimmer holds %d and counts %d more, want %d held and %d counted", at+1, len(tr.faults), tr.faultsDropped, held, dropped)
		}
	}
	if !strings.HasPrefix(tr.faults[0], "panic 1\n") {
		t.Errorf("the trimmer holds %q first, want the newest three of the four, from the second on", tr.faults[0])
	}
}
