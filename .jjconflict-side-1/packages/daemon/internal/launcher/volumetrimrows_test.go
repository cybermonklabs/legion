//go:build linux

package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAReadingThatPanicsNowAndThenWithReadingsBetweenLeavesTheTrimmerOn(t *testing.T) {
	t.Parallel()
	const every, panics = 3, 4
	f := newTrimFixture(t, 0)
	f.setOnRead(func(call int) {
		if call%every == 0 {
			panic(fmt.Sprintf("the volume reader fell over on call %d", call))
		}
	})
	f.useVolume(steady(50))
	f.setSettings(trimSettings())
	_, done := f.start(f.trimmer())

	for fault := 1; fault <= panics; fault++ {
		for range every - 1 {
			f.tick("nothing to sweep")
		}
		f.tick("recovered a panic")
		if first := f.logged("(1 in a row"); first != fault {
			t.Fatalf("after reading panic %d the trimmer wrote %q, want each counted as the first in a row: %d readings ran to their end before it",
				fault, f.linesWritten(), every-1)
		}
		if f.logged("off for the life of this launcher process") != 0 {
			t.Fatalf("the trimmer switched itself off at reading panic %d, want it on: no two of them were in a row", fault)
		}
	}
	if row := f.logged("(1 in a row of readings)"); row != panics {
		t.Errorf("the trimmer wrote %q, want each of the %d panics counted as the first of the reading row", f.linesWritten(), panics)
	}
	f.tick("nothing to sweep")
	select {
	case <-done:
		t.Fatal("the trimmer's loop returned, want it still reading the volume")
	default:
	}
	if sent := len(f.reports()); sent != 0 {
		t.Errorf("the trimmer sent %d reports, want none: it never swept and never switched itself off", sent)
	}
}

func TestThreeReadingPanicsInARowSwitchTheTrimmerOffApartFromTheSweepRow(t *testing.T) {
	t.Parallel()
	const fell = "the connection fell over sending the report"
	f := newTrimFixture(t, 0)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	readings := 2 * (1 + volumeQuietIntervals)
	f.setOnRead(func(call int) {
		if call > readings {
			panic(fmt.Sprintf("the volume reader fell over on call %d", call))
		}
	})
	tr := f.trimmer()
	tr.send = func(report shimwire.LauncherVolumeReport) error {
		if !report.SwitchedOff {
			panic(fell)
		}
		return f.send(report)
	}
	_, done := f.start(tr)

	sweepsAndPauses(f, 2)
	if f.logged("(2 in a row") != 1 {
		t.Fatalf("the trimmer wrote %q, want the second report's panic counted as the second in a row: the case would stand no row of the sweeps", f.linesWritten())
	}
	const faultLimit = 3
	for fault := 1; fault < faultLimit; fault++ {
		f.tick("recovered a panic")
		if row := fmt.Sprintf("(%d in a row of readings)", fault); f.logged(row) != 1 {
			t.Fatalf("after reading panic %d the trimmer wrote %q, want it counted %s: the two panics of the sweep row before it are not of its row",
				fault, f.linesWritten(), row)
		}
		if f.logged("off for the life of this launcher process") != 0 {
			t.Fatalf("the trimmer switched itself off at reading panic %d, want it on until the %dth", fault, faultLimit)
		}
	}
	f.tick("recovered a panic")
	awaitClosed(t, done, "the trimmer's loop to return once the third reading panic switched it off and its last report was sent")

	reports := f.reports()
	if len(reports) != 1 {
		t.Fatalf("the trimmer sent %d reports, want the one last report of a trimmer that switched itself off", len(reports))
	}
	report := reports[0]
	switch {
	case !report.SwitchedOff:
		t.Error("the last report does not say the trimmer switched itself off")
	case !strings.Contains(report.StopReason, fmt.Sprintf("%d panics in a row of readings", faultLimit)):
		t.Errorf("the last report's stop reason is %q, want the %d panics of the reading row that stopped it", report.StopReason, faultLimit)
	case len(report.Faults) != faultLimit || report.FaultsOmitted != 2:
		t.Errorf("the last report carries the faults %q and counts %d more, want the %d reading panics and the 2 of the reports counted", report.Faults, report.FaultsOmitted, faultLimit)
	}
	for at, fault := range report.Faults {
		if !strings.HasPrefix(fault, "the volume reader fell over") {
			t.Errorf("fault %d of the last report is %q, want a panic of the reading", at+1, fault)
		}
	}
	if err := report.Validate(); err != nil {
		t.Errorf("the daemon would refuse the last report: %v", err)
	}
}

func TestTwoReadingPanicsAfterAReportsPanicAreCountedInTheReadingRow(t *testing.T) {
	t.Parallel()
	const fell = "the connection fell over sending the report"
	f := newTrimFixture(t, 0)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	f.setOnRead(func(call int) {
		if call == 2 || call == 3 {
			panic(fmt.Sprintf("the volume reader fell over on call %d", call))
		}
	})
	tr := f.trimmer()
	tr.send = func(report shimwire.LauncherVolumeReport) error {
		if !report.SwitchedOff {
			panic(fell)
		}
		return f.send(report)
	}
	_, done := f.start(tr)

	for at, row := range []string{"(1 in a row of sweeps and reports)", "(1 in a row of readings)", "(2 in a row of readings)"} {
		f.tick("recovered a panic")
		if f.logged(row) != 1 {
			t.Fatalf("after panic %d the trimmer wrote %q, want it counted %s: a reading's panic after the report's adds to the reading row",
				at+1, f.linesWritten(), row)
		}
		if f.logged("off for the life of this launcher process") != 0 {
			t.Fatalf("the trimmer switched itself off at panic %d, want it on: neither row holds three", at+1)
		}
	}
	f.tick("no sweep for another")
	select {
	case <-done:
		t.Fatal("the trimmer's loop returned, want it still reading the volume")
	default:
	}
	if sent := len(f.reports()); sent != 0 {
		t.Errorf("the trimmer sent %d reports, want none: its one report panicked and it never switched itself off", sent)
	}
}

func TestAReadingPanicAfterAReportsPanicCountsInTheReadingRowThoughEveryFaultLinePanics(t *testing.T) {
	t.Parallel()
	const fell = "the connection fell over sending the report"
	f := newTrimFixture(t, 0)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	f.setOnRead(func(call int) {
		if call == 2 {
			panic(fmt.Sprintf("the volume reader fell over on call %d", call))
		}
	})
	tr := f.trimmer()
	tr.send = func(report shimwire.LauncherVolumeReport) error {
		if !report.SwitchedOff {
			panic(fell)
		}
		return f.send(report)
	}
	tr.logf = func(format string, args ...any) {
		f.log(format, args...)
		if strings.Contains(format, "recovered a panic") {
			panic("the log fell over writing the line of a fault")
		}
	}
	_, done := f.start(tr)
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the interval loop to start", func() bool { return f.logged("started:") == 1 })

	f.tick("started:")
	for _, row := range []string{"(1 in a row of sweeps and reports)", "(2 in a row of sweeps and reports)"} {
		if f.logged(row) != 1 {
			t.Fatalf("after the report's panic the trimmer wrote %q, want it or its line's panic counted %s", f.linesWritten(), row)
		}
	}

	f.tick("recovered a panic")
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the loop to start again or the trimmer to switch itself off", func() bool {
		return f.logged("started:") == 3 || f.logged("off for the life of this launcher process") != 0
	})
	for _, row := range []string{"(1 in a row of readings)", "(2 in a row of readings)"} {
		if f.logged(row) != 1 {
			t.Fatalf("after the reading's panic the trimmer wrote %q, want it or its line's panic counted %s: run puts the readings' work back after a fault whose line panicked",
				f.linesWritten(), row)
		}
	}
	if f.logged("off for the life of this launcher process") != 0 {
		t.Fatalf("the trimmer switched itself off, want its loop started again from the wait for settings: neither row holds three")
	}
	f.tick("no sweep for another")
	select {
	case <-done:
		t.Fatal("the trimmer's loop returned, want it still reading the volume")
	default:
	}
	if sent := len(f.reports()); sent != 0 {
		t.Errorf("the trimmer sent %d reports, want none: its one report panicked and it never switched itself off", sent)
	}
}

func TestASweepTheSettingsStoppedEndsTheSweepRow(t *testing.T) {
	t.Parallel()
	const fell = "the connection fell over sending the report"
	f := newTrimFixture(t, 0)
	for _, root := range f.roots {
		if root.Entry == ImmediateChildren {
			mkdirFixture(t, filepath.Join(root.Path, "tool-fresh"))
		}
	}
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	var stopping atomic.Bool
	f.clock.setHook(func(*fakeClock) {
		if stopping.CompareAndSwap(true, false) {
			f.setSettings(nil)
		}
	})
	tr := f.trimmer()
	tr.send = func(report shimwire.LauncherVolumeReport) error {
		if !report.SwitchedOff {
			panic(fell)
		}
		return f.send(report)
	}
	f.start(tr)
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the interval loop to start", func() bool { return f.logged("started:") == 1 })

	sweepsAndPauses(f, 2)
	if f.logged("(2 in a row") != 1 {
		t.Fatalf("the trimmer wrote %q, want the second report's panic counted as the second in a row: the case would stand no row of the sweeps", f.linesWritten())
	}

	waited, started := f.logged("no settings are in force, so the trimmer stays off"), f.logged("started:")
	stopping.Store(true)
	f.tick("the settings stopped the trimmer")
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to wait for settings it can run", func() bool {
		return f.logged("no settings are in force, so the trimmer stays off") == waited+1
	})
	f.setSettings(trimSettings())
	offerSettingsTicksUntil(t, f, "the interval loop to start again", func() bool { return f.logged("started:") == started+1 })

	f.tick("the sweep ended")
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the panic of the report after the stopped sweep to be recovered", func() bool {
		return f.logged("recovered a panic") == 3
	})
	if first := f.logged("(1 in a row of sweeps and reports)"); first != 2 {
		t.Fatalf("the trimmer wrote %q, want the panic of the report after the stopped sweep counted as the first of a new sweep row, as the first report's was", f.linesWritten())
	}
	f.tick("no sweep for another")
	if f.logged("off for the life of this launcher process") != 0 {
		t.Errorf("the trimmer switched itself off, want it on: the sweep the settings stopped ended the row of the two report panics before it")
	}
}

type closeFallsOver struct {
	inProcessRemover
	falling *atomic.Bool
}

func (r closeFallsOver) close() {
	if r.falling.CompareAndSwap(true, false) {
		panic("the sweep's deleter fell over as it was closed")
	}
}

func TestARefusedProcReadReachesTheNextReportThoughItsSweepPanicsAfterIt(t *testing.T) {
	t.Parallel()
	whileSweeping := func(t *testing.T, f *trimFixture) func() string {
		t.Helper()
		first := f.oldestFirst()[0]
		var placed string
		f.clock.setHook(func(clock *fakeClock) {
			if placed != "" || f.exists(first.path) {
				return
			}
			placed = strconv.Itoa(placeRefusedProcess(t, f.proc, 5404, filepath.Join(f.root, "scratch")))
			clock.advance(volumeUsedPathsMaxAge + time.Millisecond)
		})
		return func() string {
			t.Helper()
			if placed == "" {
				t.Fatal("the case never reached the moment it stages")
			}
			return placed
		}
	}
	nextReportNames := func(t *testing.T, f *trimFixture, tr *trimmer, refused string) {
		t.Helper()
		if f.logged("recovered a panic") != 1 || len(f.reports()) != 0 {
			t.Fatalf("the trimmer wrote %q and sent %d reports, want the panic recovered and no report", f.linesWritten(), len(f.reports()))
		}
		if err := os.RemoveAll(filepath.Join(f.proc, refused)); err != nil {
			t.Fatal(err)
		}
		tr.procRoot = f.proc
		tr.pause = 0
		set := *trimSettings()
		tr.tick(context.Background(), &set)
		sent := f.reports()
		if len(sent) != 1 {
			t.Fatalf("the trimmer sent %d reports from the sweep after the one that panicked, want one", len(sent))
		}
		if named := strings.Join(sent[0].RefusedReads, "; "); !strings.Contains(named, "process "+refused+" \"") {
			t.Errorf("the report names the refused reads %q and counts %d more, want the refusal of process %s the sweep before met: the panic after it lost it",
				sent[0].RefusedReads, sent[0].RefusedReadsOmitted, refused)
		}
		if strings.Contains(sent[0].StopReason, "refused") {
			t.Errorf("the second sweep stopped because %q, want it to have read /proc in full", sent[0].StopReason)
		}
	}

	t.Run("in the sweep's last reading", func(t *testing.T) {
		f := newTrimFixture(t, 6)
		placed := whileSweeping(t, f)
		f.useVolume(steady(90))
		f.setOnRead(func(call int) {
			if call == 2 {
				panic("the volume reader fell over on the sweep's last reading")
			}
		})
		f.setSettings(trimSettings())
		tr := f.trimmer()
		set := *trimSettings()
		if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
			t.Fatalf("the interval whose sweep panicked ended the trimmer (%v), want it passed over", ending)
		}
		refused := placed()
		if f.logged("a /proc read the kernel refused while the sweep ran") != 0 || !strings.Contains(strings.Join(f.linesWritten(), "\n"), "the sweep's last reading") {
			t.Fatalf("the trimmer wrote %q, want the sweep stopped on the refusal and its last reading fallen over before any line of the interval", f.linesWritten())
		}
		nextReportNames(t, f, tr, refused)
	})

	t.Run("in the close of the sweep's deleter", func(t *testing.T) {
		f := newTrimFixture(t, 6)
		placed := whileSweeping(t, f)
		f.useVolume(steady(90))
		f.setSettings(trimSettings())
		tr := f.trimmer()
		var falling atomic.Bool
		falling.Store(true)
		tr.removals = func(RoleCover, []*sweepDir) (entryRemover, error) {
			return closeFallsOver{falling: &falling}, nil
		}
		set := *trimSettings()
		if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
			t.Fatalf("the interval whose sweep panicked ended the trimmer (%v), want it passed over", ending)
		}
		refused := placed()
		if !strings.Contains(strings.Join(f.linesWritten(), "\n"), "the sweep's deleter fell over as it was closed") {
			t.Fatalf("the trimmer wrote %q, want the panic of the deleter's close recovered", f.linesWritten())
		}
		nextReportNames(t, f, tr, refused)
	})

	t.Run("in the first line after the sweep", func(t *testing.T) {
		f := newTrimFixture(t, 0)
		f.useVolume(steady(90))
		f.setSettings(trimSettings())
		tr := f.trimmer()
		refusing, pids := writeProcFixture(t, fixtureProcess{pid: 4242, fdIsFile: true})
		tr.procRoot = refusing
		var falling atomic.Bool
		falling.Store(true)
		tr.logf = func(format string, args ...any) {
			if strings.Contains(format, "the sweep ended") && falling.CompareAndSwap(true, false) {
				panic("the log fell over writing the line of the sweep")
			}
			f.log(format, args...)
		}
		set := *trimSettings()
		if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
			t.Fatalf("the interval whose line panicked ended the trimmer (%v), want it passed over", ending)
		}
		nextReportNames(t, f, tr, strconv.Itoa(pids[0]))
	})
}

func TestAReportedSweepWhoseFirstLineAfterItPanicsHasBeenReadForARise(t *testing.T) {
	t.Parallel()
	const fell = "the log fell over writing the line of a sweep"
	f := newTrimFixture(t, 0)
	f.useVolume(script(86, 91, 92))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	var falling atomic.Bool
	tr.logf = func(format string, args ...any) {
		if strings.Contains(format, "the sweep ended") && falling.CompareAndSwap(true, false) {
			panic(fell)
		}
		f.log(format, args...)
	}
	set := *trimSettings()
	for sweep := range 3 {
		falling.Store(sweep == 1)
		tr.pause = 0
		if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
			t.Fatalf("sweep %d ended the trimmer (%v), want it passed over at worst", sweep+1, ending)
		}
	}
	if faults := f.logged("recovered a panic"); faults != 1 || !strings.Contains(strings.Join(f.linesWritten(), "\n"), fell) {
		t.Fatalf("the trimmer wrote %q, want the line of the second sweep fallen over and recovered", f.linesWritten())
	}

	assertReportEpisodes(t, f, []reportEpisode{
		{1, shimwire.VolumeEpisodeFirst},
		{2, shimwire.VolumeEpisodeRise},
	})
	assertRises(t, f, "the floor of the last two reported sweep starts, 91.0% and 92.0%, is 91.0%, 5.0 points above the 86.0%")
	if faults := f.reports()[1].Faults; len(faults) != 1 || !strings.HasPrefix(faults[0], fell) {
		t.Errorf("the report carries the faults %q, want the panic of the second sweep's line", faults)
	}
}

func TestARiseWhoseLinePanicsHasRecordedItsStartForTheNextRise(t *testing.T) {
	t.Parallel()
	const fell = "the log fell over writing the line of a rise"
	f := newTrimFixture(t, 0)
	f.useVolume(script(86, 91, 97, 97, 97))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	var fallen atomic.Bool
	tr.logf = func(format string, args ...any) {
		if strings.Contains(format, "the floor of the last two reported sweep starts") && fallen.CompareAndSwap(false, true) {
			panic(fell)
		}
		f.log(format, args...)
	}
	set := *trimSettings()
	for sweep := range 5 {
		tr.pause = 0
		if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
			t.Fatalf("sweep %d ended the trimmer (%v), want it passed over at worst", sweep+1, ending)
		}
	}
	if faults := f.logged("recovered a panic"); faults != 1 || !strings.Contains(strings.Join(f.linesWritten(), "\n"), fell) {
		t.Fatalf("the trimmer wrote %q, want the rise line of the third sweep fallen over and recovered", f.linesWritten())
	}

	assertReportEpisodes(t, f, []reportEpisode{
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{3, shimwire.VolumeEpisodeRise},
		{3, shimwire.VolumeEpisodeRise},
	})
	assertRises(t, f, "the floor of the last two reported sweep starts, 97.0% and 97.0%, is 97.0%, 6.0 points above the 91.0%")
	if faults := f.reports()[2].Faults; len(faults) != 1 || !strings.HasPrefix(faults[0], fell) {
		t.Errorf("the report carries the faults %q, want the panic of the third sweep's rise line", faults)
	}
}

func TestASweepWhoseLinePanicsStillPausesTheNextTenIntervals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		line   string
		volume func(int) volumeUsage
		before int
	}{
		{"its sweep ended line", "the sweep ended", steady(90), 0},
		{"its rise line", "the floor of the last two reported sweep starts", script(86, 91, 97), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fell := "the log fell over writing " + tc.name
			f := newTrimFixture(t, 0)
			f.useVolume(tc.volume)
			f.setSettings(trimSettings())
			tr := f.trimmer()
			var falling atomic.Bool
			tr.logf = func(format string, args ...any) {
				if strings.Contains(format, tc.line) && falling.CompareAndSwap(true, false) {
					panic(fell)
				}
				f.log(format, args...)
			}
			set := *trimSettings()
			interval := func(what string) {
				t.Helper()
				if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
					t.Fatalf("%s ended the trimmer (%v), want it passed over at worst", what, ending)
				}
			}
			for range tc.before {
				interval("a sweep before the one whose line panics")
				tr.pause = 0
			}
			falling.Store(true)
			interval("the sweep whose line panics")
			if falling.Load() || f.logged("recovered a panic") != 1 || !strings.Contains(strings.Join(f.linesWritten(), "\n"), fell) {
				t.Fatalf("the trimmer wrote %q, want the line fallen over and recovered", f.linesWritten())
			}

			const pause = 10
			swept, paused := f.logged("sweeping"), f.logged("no sweep for another")
			for reading := 1; reading <= pause; reading++ {
				interval("a reading of the pause")
				if f.logged("sweeping") != swept || f.logged("no sweep for another") != paused+reading {
					t.Fatalf("reading %d after the sweep whose line panicked did not pause, want each of the %d readings after it to pause: %q",
						reading, pause, f.linesWritten())
				}
			}
			interval("the reading after the pause")
			if f.logged("sweeping") != swept+1 {
				t.Errorf("the reading after the pause wrote %q, want it to sweep: the pause is ten intervals and no more", f.linesWritten())
			}
		})
	}
}

func TestAPanicOfTheFirstEpisodesLineLeavesALaterFallARecovery(t *testing.T) {
	t.Parallel()
	const fell = "the log fell over writing the line of the first episode"
	f := newTrimFixture(t, 0)
	f.useVolume(script(90, 65))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	var fallen atomic.Bool
	tr.logf = func(format string, args ...any) {
		if strings.Contains(format, "the volume reached the high mark") && fallen.CompareAndSwap(false, true) {
			panic(fell)
		}
		f.log(format, args...)
	}
	set := *trimSettings()
	for reading := range 2 {
		if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
			t.Fatalf("reading %d ended the trimmer (%v), want it passed over at worst", reading+1, ending)
		}
	}
	if !fallen.Load() || f.logged("recovered a panic") != 1 {
		t.Fatalf("the trimmer wrote %q, want the line of the first episode fallen over and recovered", f.linesWritten())
	}
	if tr.episode != 2 || tr.raisedBy != shimwire.VolumeEpisodeRecovery {
		t.Errorf("after the fall to 65%% the trimmer is in episode %d raised by %q, want 2 by %q: the first reading at the high mark marks the volume above it before its line",
			tr.episode, tr.raisedBy, shimwire.VolumeEpisodeRecovery)
	}
}

func TestASweepWhoseLinePanicsOnceItsOutcomeIsSettledStillPausesOrRecovers(t *testing.T) {
	t.Parallel()
	const fell = "the log fell over writing a line of a sweep whose outcome is settled"
	passOver := func(t *testing.T, f *trimFixture, _ *trimmer) {
		t.Helper()
		bun := f.roots[3]
		if bun.Entry != ImmediateChildren {
			t.Fatalf("the fourth reclaimable root is %+v, want bun's install cache", bun)
		}
		target := t.TempDir()
		for at := range 11 {
			if err := os.Symlink(target, filepath.Join(bun.Path, fmt.Sprintf("link-%02d", at))); err != nil {
				t.Fatal(err)
			}
		}
	}
	dies := func(after int) func(*testing.T, *trimFixture, *trimmer) {
		return func(_ *testing.T, _ *trimFixture, tr *trimmer) {
			closed := 0
			tr.removals = func(RoleCover, []*sweepDir) (entryRemover, error) {
				return &dyingRemover{after: after, err: fmt.Errorf("%w: read its answer: EOF", errRemoverGone), closed: &closed}, nil
			}
		}
	}
	for _, tc := range []struct {
		name     string
		line     string
		perRoot  int
		volume   func(int) volumeUsage
		stage    func(*testing.T, *trimFixture, *trimmer)
		recovery bool
	}{
		{"the passed-over count of a sweep that pauses", "more entries of the reclaimable root", 0, steady(90), passOver, false},
		{"the passed-over count of a sweep that recovers", "more entries of the reclaimable root", 1, script(90, 65), passOver, true},
		{"the deleter that could not be started", volumeTrimLog + "the sweep's deleter could not be started", 1, steady(90), func(_ *testing.T, _ *trimFixture, tr *trimmer) {
			tr.removals = func(RoleCover, []*sweepDir) (entryRemover, error) {
				return nil, errors.New("start the sweep's deleter in a mount namespace of its own: operation not permitted")
			}
		}, false},
		{"the deleter that ended in a sweep that pauses", volumeTrimLog + "the sweep's deleter ended", 1, steady(90), dies(0), false},
		{"the deleter that ended in a sweep that recovers", volumeTrimLog + "the sweep's deleter ended", 1, script(90, 65), dies(1), true},
		{"the last reading that failed", "the volume could not be read at the end of the sweep", 1, steady(90), func(_ *testing.T, _ *trimFixture, tr *trimmer) {
			fixture, reads := tr.readUsage, 0
			tr.readUsage = func(path string) (volumeUsage, error) {
				if reads++; reads == 2 {
					return volumeUsage{}, errors.New("launcher: statfs " + path + ": input/output error")
				}
				return fixture(path)
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrimFixture(t, tc.perRoot)
			f.useVolume(tc.volume)
			f.setSettings(trimSettings())
			tr := f.trimmer()
			var falling atomic.Bool
			falling.Store(true)
			tr.logf = func(format string, args ...any) {
				if strings.Contains(fmt.Sprintf(format, args...), tc.line) && falling.CompareAndSwap(true, false) {
					panic(fell)
				}
				f.log(format, args...)
			}
			tc.stage(t, f, tr)
			set := *trimSettings()
			interval := func(what string) {
				t.Helper()
				if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
					t.Fatalf("%s ended the trimmer (%v), want it to go on", what, ending)
				}
			}
			interval("the sweep whose line panics")
			if falling.Load() || f.logged("sweeping") != 1 {
				t.Fatalf("the trimmer wrote %q, want one sweep, whose line fell over", f.linesWritten())
			}

			if tc.recovery {
				if tr.episode != 2 || tr.raisedBy != shimwire.VolumeEpisodeRecovery {
					t.Errorf("after the sweep that left 65%% the trimmer is in episode %d raised by %q, want 2 by %q: its last reading is read for a recovery though its line panicked; it wrote %q",
						tr.episode, tr.raisedBy, shimwire.VolumeEpisodeRecovery, f.linesWritten())
				}
				if sent := len(f.reports()); sent != 0 {
					t.Errorf("the trimmer sent %d reports, want none: the sweep reached the low mark", sent)
				}
			} else {
				const pause = 10
				swept, paused := f.logged("sweeping"), f.logged("no sweep for another")
				for reading := 1; reading <= pause; reading++ {
					interval("a reading of the pause")
					if f.logged("sweeping") != swept || f.logged("no sweep for another") != paused+reading {
						t.Fatalf("reading %d after the sweep whose line panicked did not pause, want each of the %d readings after it to pause: %q",
							reading, pause, f.linesWritten())
					}
				}
				interval("the reading after the pause")
				if f.logged("sweeping") != swept+1 {
					t.Errorf("the reading after the pause wrote %q, want it to sweep: the pause is ten intervals and no more", f.linesWritten())
				}
				if sent := len(f.reports()); sent != 2 {
					t.Errorf("the trimmer sent %d reports, want 2: the sweep whose line panicked and the one after its pause, each ended above the low mark", sent)
				}
			}
			if faults := f.logged("recovered a panic"); faults != 0 {
				t.Errorf("the trimmer recovered %d panics, want the line's dropped: it comes once the sweep's outcome is settled, and is counted in no row; it wrote %q", faults, f.linesWritten())
			}
		})
	}
}

func TestAHeldReportWhoseResendPanicsLeavesTheSwitchedOffReportSent(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 10)
	f.useVolume(f.modelled(90))
	f.setSettings(trimSettings())
	f.refuseSends(errors.New("no daemon connection is up to carry it"))
	tr := f.trimmer()
	const fell = "the connection fell over resending the held report"
	var falling atomic.Bool
	tr.send = func(report shimwire.LauncherVolumeReport) error {
		if falling.Load() && !report.SwitchedOff {
			panic(fell)
		}
		return f.send(report)
	}
	_, done := f.start(tr)
	f.tick("the sweep ended")
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to hold the report its send refused", func() bool {
		return f.logged("holding it for the next attempt") == 1
	})

	falling.Store(true)
	f.refuseSends(nil)
	for range volumeFaultLimit {
		f.tick("recovered a panic")
	}
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to switch itself off", func() bool {
		return f.logged("in a row of sweeps and reports: the trimmer is off") == 1
	})
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the switched-off report to be sent, or the trimmer to end", func() bool {
		for _, report := range f.reports() {
			if report.SwitchedOff {
				return true
			}
		}
		select {
		case <-done:
			return true
		default:
			return f.logged("the last report of the switched-off trimmer panicked") > 0
		}
	})
	var last *shimwire.LauncherVolumeReport
	for _, report := range f.reports() {
		if report.SwitchedOff {
			last = &report
		}
	}
	switch {
	case last == nil:
		t.Fatalf("the trimmer sent %d reports and none was the switched-off report, want the last report saying it switched itself off: the held report's resend took its send", len(f.reports()))
	case !strings.Contains(last.StopReason, "in a row of sweeps and reports"):
		t.Errorf("the switched-off report says %q, want the sweep row named", last.StopReason)
	case len(last.Faults) != volumeFaultLimit || !strings.HasPrefix(last.Faults[0], fell):
		t.Errorf("the switched-off report carries the faults %q, want the %d panics of the resend", last.Faults, volumeFaultLimit)
	}
}

func TestAReadingPanicAfterAHeldReportsResendCountsInTheReadingRow(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	f.setOnRead(func(call int) {
		if call == 2 {
			panic(fmt.Sprintf("the volume reader fell over on call %d", call))
		}
	})
	f.refuseSends(errors.New("no daemon connection is up to carry it"))
	tr := f.trimmer()
	_, done := f.start(tr)
	f.tick("holding it for the next attempt")

	f.refuseSends(nil)
	f.tick("recovered a panic")
	if f.logged("(1 in a row of readings)") != 1 || f.logged("in a row of sweeps and reports") != 0 {
		t.Fatalf("the trimmer wrote %q, want the reading's panic after the held report's resend counted as the first of the reading row", f.linesWritten())
	}
	if sent := len(f.reports()); sent != 1 {
		t.Errorf("the trimmer sent %d reports, want the held one, sent before the reading", sent)
	}
	select {
	case <-done:
		t.Fatal("the trimmer's loop returned, want it still reading the volume")
	default:
	}
}

func TestARefusalWhoseLinePanicsIsWrittenAgainAndTriesTheHeldReport(t *testing.T) {
	t.Parallel()
	refused := *trimSettings()
	refused.HighPercent, refused.LowPercent = 70, 80
	const refusal = "refusing the settings: low_percent is 80 and high_percent is 70"
	const fell = "the log fell over writing a refusal"

	t.Run("one panic of its first line", func(t *testing.T) {
		f := newTrimFixture(t, 25)
		f.useVolume(f.modelled(90))
		f.setSettings(trimSettings())
		f.refuseSends(errors.New("no daemon connection is up to carry it"))
		tr := f.trimmer()
		var falling atomic.Bool
		tr.logf = func(format string, args ...any) {
			if strings.Contains(format, "refusing the settings") && falling.CompareAndSwap(true, false) {
				panic(fell)
			}
			f.log(format, args...)
		}
		_, done := f.start(tr)
		f.tick("the sweep ended")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to hold the report the outage refused", func() bool {
			return f.logged("holding it for the next attempt") == 1
		})

		falling.Store(true)
		f.refuseSends(nil)
		f.setSettings(&refused)
		f.tick("recovered a panic")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to wait for settings again after the panic", func() bool {
			_, waiting := f.ticks.live(volumeSettingsWait)
			return waiting
		})
		if falling.Load() || f.logged("(1 in a row of readings)") != 1 {
			t.Fatalf("the trimmer wrote %q, want the refusal line fallen over and counted as the first of the reading row", f.linesWritten())
		}
		if said := f.logged(refusal); said != 1 {
			t.Errorf("the trimmer wrote %d lines holding %q, want the refusal written once in the wait after the panic: %q", said, refusal, f.linesWritten())
		}
		sent := f.reports()
		switch {
		case len(sent) != 1:
			t.Errorf("the trimmer sent %d reports, want the held one, tried in the wait after the panic", len(sent))
		case sent[0].UsedBytes != int64(percentBytes(80)):
			t.Errorf("the report sent carries %d used bytes, want the %d of the sweep that was held", sent[0].UsedBytes, percentBytes(80))
		}
		select {
		case <-done:
			t.Error("the trimmer's loop returned after one fault, want it waiting for settings it can run")
		default:
		}
	})

	t.Run("a logger that panics on every refusal line", func(t *testing.T) {
		f := newTrimFixture(t, 0)
		f.setSettings(&refused)
		tr := f.trimmer()
		var refusals atomic.Int32
		tr.logf = func(format string, args ...any) {
			if strings.Contains(format, "refusing the settings") {
				refusals.Add(1)
				panic(fell)
			}
			f.log(format, args...)
		}
		_, done := f.start(tr)
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to end, or to wait for settings", func() bool {
			select {
			case <-done:
				return true
			default:
			}
			_, waiting := f.ticks.live(volumeSettingsWait)
			return waiting
		})
		if asked := refusals.Load(); asked != 3 {
			t.Fatalf("the logger was asked for %d refusal lines, want 3: each wait run starts again after a panic of one writes the refusal again, and the third panic switches the trimmer off; it wrote %q",
				asked, f.linesWritten())
		}
		awaitClosed(t, done, "the trimmer's loop to return once the third panic switched it off and its last report was sent")
		sent := f.reports()
		if len(sent) != 1 {
			t.Fatalf("the trimmer sent %d reports, want the one last report of a trimmer that switched itself off", len(sent))
		}
		switch report := sent[0]; {
		case !report.SwitchedOff:
			t.Error("the last report does not say the trimmer switched itself off")
		case !strings.Contains(report.StopReason, "3 panics in a row of readings"):
			t.Errorf("the last report's stop reason is %q, want the three panics of the reading row that stopped it", report.StopReason)
		case len(report.Faults) != 3 || !strings.HasPrefix(report.Faults[2], fell):
			t.Errorf("the last report carries the faults %q, want the three panics of the refusal line", report.Faults)
		}
	})
}

func TestAHeldReportWhoseResendPanicsInTheWaitIsTriedOnceOverOneRefusal(t *testing.T) {
	t.Parallel()
	refused := *trimSettings()
	refused.HighPercent, refused.LowPercent = 70, 80
	const refusal = "refusing the settings: low_percent is 80 and high_percent is 70"
	const fell = "the connection fell over resending the held report"
	f := newTrimFixture(t, 25)
	f.useVolume(f.modelled(90))
	f.setSettings(trimSettings())
	f.refuseSends(errors.New("no daemon connection is up to carry it"))
	tr := f.trimmer()
	var falling atomic.Bool
	tr.send = func(report shimwire.LauncherVolumeReport) error {
		if falling.Load() && !report.SwitchedOff {
			panic(fell)
		}
		return f.send(report)
	}
	stop, done := f.start(tr)
	f.tick("the sweep ended")
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to hold the report the outage refused", func() bool {
		return f.logged("holding it for the next attempt") == 1
	})

	falling.Store(true)
	f.refuseSends(nil)
	f.setSettings(&refused)
	f.tick("recovered a panic")
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to wait for settings again after the panic, or to end", func() bool {
		select {
		case <-done:
			return true
		default:
		}
		_, waiting := f.ticks.live(volumeSettingsWait)
		return waiting
	})
	select {
	case <-done:
		t.Fatalf("the trimmer's loop returned, want it waiting for settings it can run: one refusal tries the held report once; it wrote %q", f.linesWritten())
	default:
	}
	if faults := f.logged("recovered a panic"); faults != 1 || f.logged("(1 in a row of sweeps and reports)") != 1 {
		t.Errorf("the trimmer recovered %d panics, want the one resend's, counted as the first of the sweep row: %q", faults, f.linesWritten())
	}
	if said := f.logged(refusal); said != 1 {
		t.Errorf("the trimmer wrote %d lines holding %q, want the refusal written once: %q", said, refusal, f.linesWritten())
	}
	if f.logged("off for the life of this launcher process") != 0 {
		t.Errorf("the trimmer switched itself off over one refusal: %q", f.linesWritten())
	}
	stop()
	awaitClosed(t, done, "the trimmer's loop to return once the case stopped it")
	if tr.held == nil {
		t.Error("the trimmer holds no report, want the one whose resend panicked held for the first interval of settings it can run")
	}
	if sent := len(f.reports()); sent != 0 {
		t.Errorf("the trimmer sent %d reports, want none: the one it holds panicked on its resend", sent)
	}
}

func TestASwitchOffWhoseLinePanicsStillSendsTheLastReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refused bool
	}{
		{"the connection takes the report", false},
		{"the connection refuses it at first", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrimFixture(t, 0)
			f.setOnRead(func(call int) { panic(fmt.Sprintf("the volume reader fell over on call %d", call)) })
			f.useVolume(steady(50))
			f.setSettings(trimSettings())
			if tc.refused {
				f.refuseSends(errors.New("no daemon connection is up to carry it"))
			}
			tr := f.trimmer()
			const fell = "the log fell over writing the line of the switch-off"
			var fallen atomic.Bool
			tr.logf = func(format string, args ...any) {
				if strings.Contains(format, "the trimmer is off") && fallen.CompareAndSwap(false, true) {
					panic(fell)
				}
				f.log(format, args...)
			}
			_, done := f.start(tr)
			for range 3 {
				f.tick("recovered a panic")
			}
			if tc.refused {
				testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to hold its last report, or to end", func() bool {
					select {
					case <-done:
						return true
					default:
					}
					return f.logged("holding it for the next attempt") == 1
				})
				f.refuseSends(nil)
				select {
				case <-done:
				default:
					offerSettingsTick(t, f)
				}
			}
			awaitClosed(t, done, "the trimmer's loop to return once its last report was sent")

			sent := f.reports()
			if len(sent) != 1 {
				t.Fatalf("the trimmer sent %d reports, want the one last report of a trimmer that switched itself off: the panic of its line lost it; it wrote %q",
					len(sent), f.linesWritten())
			}
			switch report := sent[0]; {
			case !report.SwitchedOff:
				t.Error("the last report does not say the trimmer switched itself off")
			case !strings.Contains(report.StopReason, "3 panics in a row of readings"):
				t.Errorf("the last report's stop reason is %q, want the three panics of the reading row that stopped it", report.StopReason)
			}
			if !fallen.Load() || f.logged("the trimmer is off") != 0 {
				t.Errorf("the trimmer wrote %q, want the line that says it is off fallen over", f.linesWritten())
			}
			if said := f.logged("the last report of the switched-off trimmer panicked"); said != 0 {
				t.Errorf("the trimmer wrote %q, want no panic of the last report: only its line fell over", f.linesWritten())
			}
		})
	}
}

func TestASwitchedOffReportWhoseLinePanicsOnceItIsHeldIsStillSent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		line string
	}{
		{"the line that holds it", "holding it for the next attempt"},
		{"the line of what it leaves out", "leaves out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrimFixture(t, 0)
			f.setOnRead(func(call int) {
				if call != 2 {
					panic(fmt.Sprintf("the volume reader fell over on call %d", call))
				}
			})
			f.useVolume(steady(50))
			f.setSettings(trimSettings())
			f.refuseSends(errors.New("no daemon connection is up to carry it"))
			tr := f.trimmer()
			const fell = "the log fell over writing a line of the held last report"
			var fallen atomic.Bool
			tr.logf = func(format string, args ...any) {
				if strings.Contains(format, tc.line) && fallen.CompareAndSwap(false, true) {
					panic(fell)
				}
				f.log(format, args...)
			}
			_, done := f.start(tr)
			f.tick("recovered a panic")
			f.tick("nothing to sweep")
			for range 3 {
				f.tick("recovered a panic")
			}
			testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the line of the held last report to fall over, and the trimmer to wait to send that report or to end", func() bool {
				if !fallen.Load() {
					return false
				}
				select {
				case <-done:
					return true
				default:
				}
				_, waiting := f.ticks.live(volumeSettingsWait)
				return waiting
			})
			f.refuseSends(nil)
			select {
			case <-done:
			default:
				offerSettingsTick(t, f)
			}
			awaitClosed(t, done, "the trimmer's loop to return once its last report was sent")

			sent := f.reports()
			if len(sent) != 1 || tr.held != nil {
				t.Fatalf("the trimmer ended with held=%t reports=%d, want held=false reports=1: the last report held before its line fell over is sent once the connection takes it; it wrote %q",
					tr.held != nil, len(sent), f.linesWritten())
			}
			switch report := sent[0]; {
			case !report.SwitchedOff:
				t.Error("the last report does not say the trimmer switched itself off")
			case !strings.Contains(report.StopReason, "3 panics in a row of readings"):
				t.Errorf("the last report's stop reason is %q, want the three panics of the reading row that stopped it", report.StopReason)
			case len(report.Faults) != 3 || report.FaultsOmitted != 1:
				t.Errorf("the last report carries the faults %q and counts %d more, want the newest three of the four and the oldest counted", report.Faults, report.FaultsOmitted)
			}
			if f.logged("the report is still tried") != 1 || f.logged(fell) != 1 {
				t.Errorf("the trimmer wrote %q, want one line saying the line of the held report fell over and the report is still tried", f.linesWritten())
			}
			if said := f.logged("ends here without trying it again"); said != 0 {
				t.Errorf("the trimmer wrote %q, want no line ending it without trying the held report", f.linesWritten())
			}
			if said := f.logged("the last report of the switched-off trimmer was sent"); said != 1 {
				t.Errorf("the trimmer wrote %d lines saying its last report was sent, want one: %q", said, f.linesWritten())
			}
		})
	}
}

func TestASwitchedOffReportWhoseFailedAttemptsLinePanicsIsStillSent(t *testing.T) {
	t.Parallel()
	const failed = "the last report of the switched-off trimmer could not be sent"
	const fell = "the log fell over writing a failed attempt of the last report"
	f := newTrimFixture(t, 0)
	f.setOnRead(func(call int) { panic(fmt.Sprintf("the volume reader fell over on call %d", call)) })
	f.useVolume(steady(50))
	f.setSettings(trimSettings())
	f.refuseSends(errors.New("no daemon connection is up to carry it"))
	tr := f.trimmer()
	var fallen atomic.Bool
	tr.logf = func(format string, args ...any) {
		if strings.Contains(format, failed) && fallen.CompareAndSwap(false, true) {
			panic(fell)
		}
		f.log(format, args...)
	}
	_, done := f.start(tr)
	for range 3 {
		f.tick("recovered a panic")
	}
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to hold its last report and wait to try it again", func() bool {
		_, waiting := f.ticks.live(volumeSettingsWait)
		return waiting && f.logged("holding it for the next attempt") == 1
	})
	ended := func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	offerSettingsTicksUntil(t, f, "the line of a failed attempt to fall over and a later failed attempt to write it, or the trimmer to end", func() bool {
		return ended() || fallen.Load() && f.logged(failed) == 1
	})
	if ended() {
		t.Fatalf("the trimmer ended with held=%t reports=%d once the line of a failed attempt fell over, want it holding its last report for the next attempt; it wrote %q",
			tr.held != nil, len(f.reports()), f.linesWritten())
	}
	f.refuseSends(nil)
	offerSettingsTicksUntil(t, f, "the trimmer to send its last report and end", ended)
	awaitClosed(t, done, "the trimmer's loop to return once its last report was sent")

	sent := f.reports()
	if len(sent) != 1 || tr.held != nil {
		t.Fatalf("the trimmer ended with held=%t reports=%d, want held=false reports=1: the last report whose failed attempt's line fell over is sent once the connection takes it; it wrote %q",
			tr.held != nil, len(sent), f.linesWritten())
	}
	if !sent[0].SwitchedOff {
		t.Error("the last report does not say the trimmer switched itself off")
	}
	if said := f.logged("ends here without trying it again"); said != 0 {
		t.Errorf("the trimmer wrote %q, want no line ending it without trying the held report", f.linesWritten())
	}
	if said := f.logged(failed); said != 1 {
		t.Errorf("the trimmer wrote %d lines holding %q, want the line that fell over written once, at a later failed attempt: %q", said, failed, f.linesWritten())
	}
	if said := f.logged("the last report of the switched-off trimmer was sent"); said != 1 {
		t.Errorf("the trimmer wrote %d lines saying its last report was sent, want one: %q", said, f.linesWritten())
	}
}

func TestAPauseLineThatPanicsStillSpendsItsReading(t *testing.T) {
	t.Parallel()
	const fell = "the log fell over writing a line of the pause"
	f := newTrimFixture(t, 0)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	var falling atomic.Bool
	tr.logf = func(format string, args ...any) {
		if strings.Contains(format, "no sweep for another") && falling.CompareAndSwap(true, false) {
			panic(fell)
		}
		f.log(format, args...)
	}
	set := *trimSettings()
	interval := func(what string) {
		t.Helper()
		if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
			t.Fatalf("%s ended the trimmer (%v), want it passed over at worst", what, ending)
		}
	}
	interval("the sweep")
	const pause = 10
	for reading := 1; reading <= pause; reading++ {
		falling.Store(reading == 4)
		interval("a reading of the pause")
		if f.logged("sweeping") != 1 {
			t.Fatalf("reading %d after the sweep swept, want each of the %d readings after it to pause: %q", reading, pause, f.linesWritten())
		}
	}
	if falling.Load() || f.logged("recovered a panic") != 1 || !strings.Contains(strings.Join(f.linesWritten(), "\n"), fell) {
		t.Fatalf("the trimmer wrote %q, want the line of the fourth reading of the pause fallen over and recovered", f.linesWritten())
	}
	interval("the eleventh reading after the sweep")
	if f.logged("sweeping") != 2 {
		t.Errorf("the eleventh reading after the sweep wrote %q, want it to sweep: the pause is ten readings, the one whose line fell over among them", f.linesWritten())
	}
	if lines := f.logged("no sweep for another"); lines != pause-1 {
		t.Errorf("the trimmer wrote %d lines of the pause, want %d: ten readings, one of whose lines fell over", lines, pause-1)
	}
	for _, left := range []int{10, 9, 8, 6, 5, 4, 3, 2, 1} {
		if said := f.logged(fmt.Sprintf("no sweep for another %d intervals", left)); said != 1 {
			t.Errorf("the trimmer wrote %d lines saying %d readings of the pause are left, want one: %q", said, left, f.linesWritten())
		}
	}
}

func TestAPauseIsSpentByAnIntervalWhoseReadingFailsOrPanics(t *testing.T) {
	t.Parallel()
	const fell = "the volume reader fell over in the pause"
	f := newTrimFixture(t, 0)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	var failing error
	panicking := false
	f.setOnRead(func(int) {
		if panicking {
			panic(fell)
		}
	})
	tr := f.trimmer()
	fixture := tr.readUsage
	tr.readUsage = func(path string) (volumeUsage, error) {
		if failing != nil {
			return volumeUsage{}, failing
		}
		return fixture(path)
	}
	set := *trimSettings()
	interval := func(what string) {
		t.Helper()
		if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
			t.Fatalf("%s ended the trimmer (%v), want it passed over at worst", what, ending)
		}
	}
	interval("the sweep")
	const pause = 10
	for at := 1; at <= pause; at++ {
		failing, panicking = nil, at == 7
		if at == 3 || at == 5 {
			failing = errors.New("launcher: statfs " + f.root + ": input/output error")
		}
		interval("an interval of the pause")
		if f.logged("sweeping") != 1 {
			t.Fatalf("interval %d after the sweep swept, want each of the %d intervals after it to pause: %q", at, pause, f.linesWritten())
		}
	}
	failing, panicking = nil, false
	if f.logged("could not be read") != 2 || f.logged("recovered a panic") != 1 || !strings.Contains(strings.Join(f.linesWritten(), "\n"), fell) {
		t.Fatalf("the trimmer wrote %q, want the readings of two intervals of the pause failed and that of one fallen over and recovered", f.linesWritten())
	}
	interval("the eleventh interval after the sweep")
	if f.logged("sweeping") != 2 {
		t.Errorf("the eleventh interval after the sweep wrote %q, want it to sweep: the pause is ten intervals, the three whose reading failed or panicked among them", f.linesWritten())
	}
	for _, left := range []int{10, 9, 7, 5, 3, 2, 1} {
		if said := f.logged(fmt.Sprintf("no sweep for another %d intervals", left)); said != 1 {
			t.Errorf("the trimmer wrote %d lines saying %d intervals of the pause are left, want one: %q", said, left, f.linesWritten())
		}
	}
}

func TestAPauseIsSpentByAnIntervalThatPanicsBeforeItsReading(t *testing.T) {
	t.Parallel()
	paused := func(t *testing.T, f *trimFixture, tr *trimmer, fallOver func(), fell string) {
		t.Helper()
		set := *trimSettings()
		interval := func(what string) {
			t.Helper()
			if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
				t.Fatalf("%s ended the trimmer (%v), want it passed over at worst", what, ending)
			}
		}
		interval("the sweep")
		const pause = 10
		for at := 1; at <= pause; at++ {
			if at == 1 {
				fallOver()
			}
			interval("an interval of the pause")
			if f.logged("sweeping") != 1 {
				t.Fatalf("interval %d after the sweep swept, want each of the %d intervals after it to pause: %q", at, pause, f.linesWritten())
			}
		}
		if f.logged("recovered a panic") != 1 || !strings.Contains(strings.Join(f.linesWritten(), "\n"), fell) {
			t.Fatalf("the trimmer wrote %q, want the first interval of the pause fallen over before its reading and recovered", f.linesWritten())
		}
		interval("the eleventh interval after the sweep")
		if f.logged("sweeping") != 2 {
			t.Errorf("the eleventh interval after the sweep wrote %q, want it to sweep: the pause is ten intervals, the one that fell over before its reading among them", f.linesWritten())
		}
		for left := 1; left <= pause; left++ {
			want := 1
			if left == pause {
				want = 0
			}
			if said := f.logged(fmt.Sprintf("no sweep for another %d intervals", left)); said != want {
				t.Errorf("the trimmer wrote %d lines saying %d intervals of the pause are left, want %d: %q", said, left, want, f.linesWritten())
			}
		}
	}

	t.Run("the held report's resend", func(t *testing.T) {
		const fell = "the connection fell over resending the held report"
		f := newTrimFixture(t, 0)
		f.useVolume(steady(90))
		f.setSettings(trimSettings())
		f.refuseSends(errors.New("no daemon connection is up to carry it"))
		tr := f.trimmer()
		var falling atomic.Bool
		tr.send = func(report shimwire.LauncherVolumeReport) error {
			if falling.CompareAndSwap(true, false) {
				panic(fell)
			}
			return f.send(report)
		}
		paused(t, f, tr, func() {
			if f.logged("holding it for the next attempt") != 1 {
				t.Fatalf("the trimmer wrote %q, want the sweep's report held, its send refused", f.linesWritten())
			}
			f.refuseSends(nil)
			falling.Store(true)
		}, fell)
		if sent := len(f.reports()); sent != 2 {
			t.Errorf("the trimmer sent %d reports, want 2: the held one, resent at the second interval of the pause, and the report of the eleventh interval's sweep", sent)
		}
	})

	t.Run("the line of new settings", func(t *testing.T) {
		const fell = "the log fell over writing the line of new settings"
		f := newTrimFixture(t, 0)
		f.useVolume(steady(90))
		f.setSettings(trimSettings())
		tr := f.trimmer()
		var falling atomic.Bool
		tr.logf = func(format string, args ...any) {
			if strings.Contains(format, "new settings") && falling.CompareAndSwap(true, false) {
				panic(fell)
			}
			f.log(format, args...)
		}
		paused(t, f, tr, func() {
			changed := *trimSettings()
			changed.MinAgeMinutes++
			f.setSettings(&changed)
			falling.Store(true)
		}, fell)
	})
}

func TestAnUnreadableVolumesLineThatPanicsIsWrittenAtTheNextInterval(t *testing.T) {
	t.Parallel()
	const fell = "the log fell over writing that the volume could not be read"
	f := newTrimFixture(t, 0)
	f.setSettings(trimSettings())
	tr := f.trimmer()
	tr.readUsage = func(path string) (volumeUsage, error) {
		return volumeUsage{}, errors.New("launcher: statfs " + path + ": input/output error")
	}
	var falling atomic.Bool
	falling.Store(true)
	tr.logf = func(format string, args ...any) {
		if strings.Contains(format, "could not be read") && falling.CompareAndSwap(true, false) {
			panic(fell)
		}
		f.log(format, args...)
	}
	set := *trimSettings()
	const unreadable = "input/output error"
	for at, want := range []int{0, 1, 1} {
		if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
			t.Fatalf("interval %d ended the trimmer (%v), want it passed over at worst", at+1, ending)
		}
		if at == 0 && (falling.Load() || f.logged("recovered a panic") != 1) {
			t.Fatalf("the trimmer wrote %q, want the line of the volume it cannot read fallen over and recovered", f.linesWritten())
		}
		if said := f.logged("could not be read: launcher: statfs"); said != want {
			t.Fatalf("after interval %d the trimmer wrote %d lines naming the %s, want %d: the line that fell over is written at the next interval, and once; it wrote %q",
				at+1, said, unreadable, want, f.linesWritten())
		}
	}
}

func TestATickWhoseLinePanicsKeepsWhatItDecidedBeforeIt(t *testing.T) {
	t.Parallel()
	const fell = "the log fell over writing a line of the interval"
	falls := func(f *trimFixture, tr *trimmer, line string) *atomic.Bool {
		var falling atomic.Bool
		falling.Store(true)
		tr.logf = func(format string, args ...any) {
			if strings.Contains(format, line) && falling.CompareAndSwap(true, false) {
				panic(fell)
			}
			f.log(format, args...)
		}
		return &falling
	}
	recovered := func(t *testing.T, f *trimFixture, falling *atomic.Bool) {
		t.Helper()
		if falling.Load() || f.logged("recovered a panic") != 1 || !strings.Contains(strings.Join(f.linesWritten(), "\n"), fell) {
			t.Fatalf("the trimmer wrote %q, want the line fallen over and recovered", f.linesWritten())
		}
	}

	t.Run("the line of new settings", func(t *testing.T) {
		f := newTrimFixture(t, 0)
		f.useVolume(steady(50))
		shorter := *trimSettings()
		shorter.IntervalSeconds = 10
		f.setSettings(&shorter)
		tr := f.trimmer()
		falling := falls(f, tr, "new settings:")
		set := *trimSettings()
		restart, ending := tr.tick(context.Background(), &set)
		recovered(t, f, falling)
		if ending != trimGoesOn || !restart || set != shorter {
			t.Errorf("the interval whose new settings' line fell over answered restart %t and %v with %+v in force, want the clock made again at %s with %+v in force",
				restart, ending, set, settingsInterval(shorter), shorter)
		}
	})

	t.Run("the line of a sweep that returned", func(t *testing.T) {
		f := newTrimFixture(t, 0)
		f.useVolume(steady(90))
		f.setSettings(trimSettings())
		tr := f.trimmer()
		falling := falls(f, tr, "the sweep ended")
		set := *trimSettings()
		restart, ending := tr.tick(context.Background(), &set)
		recovered(t, f, falling)
		if ending != trimGoesOn || !restart {
			t.Errorf("the interval whose sweep's line fell over answered restart %t and %v, want the clock made again: the next reading comes one interval after the sweep", restart, ending)
		}
	})

	t.Run("a sweep whose own reading panics", func(t *testing.T) {
		f := newTrimFixture(t, 3)
		f.useVolume(steady(90))
		f.setSettings(trimSettings())
		const reader = "the volume reader fell over in the sweep"
		f.setOnRead(func(call int) {
			if call >= 2 {
				panic(reader)
			}
		})
		tr := f.trimmer()
		set := *trimSettings()
		restart, ending := tr.tick(context.Background(), &set)
		if lines := strings.Join(f.linesWritten(), "\n"); f.logged("recovered a panic") != 1 || !strings.Contains(lines, reader) || !strings.Contains(lines, "(*trimmer).sweep(") {
			t.Fatalf("the trimmer wrote %q, want the sweep's own reading fallen over inside the sweep and recovered", f.linesWritten())
		}
		if ending != trimGoesOn || !restart {
			t.Errorf("the interval whose sweep's own reading panicked answered restart %t and %v, want the clock made again: the next reading comes one interval after the sweep, not on the clock it began on", restart, ending)
		}
	})

	t.Run("the line of settings gone", func(t *testing.T) {
		f := newTrimFixture(t, 0)
		f.useVolume(steady(50))
		tr := f.trimmer()
		falling := falls(f, tr, "no settings are in force")
		set := *trimSettings()
		restart, ending := tr.tick(context.Background(), &set)
		recovered(t, f, falling)
		if ending != trimWaits || restart {
			t.Errorf("the interval whose line of settings gone fell over answered restart %t and %v, want %v: the loop ends for the wait", restart, ending, trimWaits)
		}
		if reads := f.readCount(); reads != 0 {
			t.Errorf("the trimmer read the volume %d times with no settings in force, want none", reads)
		}
	})

	t.Run("the line of a sweep the settings stopped", func(t *testing.T) {
		f := newTrimFixture(t, 0)
		for _, root := range f.roots {
			if root.Entry == ImmediateChildren {
				mkdirFixture(t, filepath.Join(root.Path, "tool-fresh"))
			}
		}
		f.useVolume(steady(90))
		f.setSettings(trimSettings())
		var stopping atomic.Bool
		stopping.Store(true)
		f.clock.setHook(func(*fakeClock) {
			if stopping.CompareAndSwap(true, false) {
				f.setSettings(nil)
			}
		})
		tr := f.trimmer()
		falling := falls(f, tr, "the settings stopped the trimmer")
		set := *trimSettings()
		_, ending := tr.tick(context.Background(), &set)
		recovered(t, f, falling)
		if ending != trimWaits {
			t.Errorf("the interval whose line of the sweep the settings stopped fell over answered %v, want %v: the loop ends for the wait", ending, trimWaits)
		}
	})
}

func TestASwitchOffWhoseBoundPanicsSendsNoOlderReportInItsPlace(t *testing.T) {
	t.Parallel()
	const fell = "the bound fell over on the last report"
	f := newTrimFixture(t, 10)
	f.useVolume(f.modelled(90))
	f.setSettings(trimSettings())
	var up atomic.Bool
	tr := f.trimmer()
	previous := tr.boundReport
	tr.boundReport = func(report shimwire.LauncherVolumeReport) shimwire.LauncherVolumeReport {
		if report.SwitchedOff {
			panic(fell)
		}
		return previous(report)
	}
	tr.send = func(report shimwire.LauncherVolumeReport) error {
		if !up.Load() {
			return errors.New("no daemon connection is up to carry it")
		}
		return f.send(report)
	}
	_, done := f.start(tr)
	f.tick("holding it for the next attempt")

	var panics atomic.Int32
	f.setOnRead(func(int) {
		if panics.Add(1) == volumeFaultLimit {
			up.Store(true)
		}
		panic("the volume reader fell over")
	})
	for range volumeFaultLimit {
		f.tick("recovered a panic")
	}
	deadline := time.Now().Add(waitBound(t))
	for ended := false; !ended && time.Now().Before(deadline); {
		select {
		case <-done:
			ended = true
		default:
			if at, waiting := f.ticks.live(volumeSettingsWait); waiting {
				f.ticks.offer(t, at, 200*time.Millisecond)
			}
			time.Sleep(testwait.Poll)
		}
	}
	if sent := f.reports(); len(sent) != 0 {
		t.Errorf("the trimmer sent %d reports after its last report's bound panicked, the first with the stop reason %q, want none: the sweep report it held is no last report", len(sent), sent[0].StopReason)
	}
	if f.logged("the last report of the switched-off trimmer panicked") != 1 || f.logged("the last report of the switched-off trimmer is held") != 0 {
		t.Errorf("the trimmer wrote %q, want the last report's panic written once and no line saying a last report is held", f.linesWritten())
	}
	select {
	case <-done:
	default:
		t.Error("the trimmer's loop still runs after its last report's bound panicked, want it ended")
	}
}
