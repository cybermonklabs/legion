//go:build linux

package launcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

const volumeTrimHandleEnv = "LEGION_LAUNCHER_VOLUME_TRIM_HANDLE"

func init() {
	helperChildVariables = append(helperChildVariables, volumeTrimHandleEnv)
}

const (
	fixtureVolumeBytes = uint64(50_000_000_000)
	fixtureEntryBytes  = fixtureVolumeBytes / 1000
)

func percentBytes(percent float64) uint64 {
	return uint64(float64(fixtureVolumeBytes) * percent / 100)
}

type fixtureEntry struct {
	path  string
	rule  EntryRule
	at    time.Time
	bytes uint64
}

type fixtureFile struct {
	path    string
	content []byte
	at      time.Time
}

var fixtureProtectedFiles = map[string]string{
	"workspaces":                       "cybermonklabs/legion/infra-2009/packages/daemon/go.mod",
	"repos":                            "github.com/cybermonklabs/legion/.jj/repo/store/op_heads",
	"reviews":                          "cybermonklabs/legion/legion-208/.jj/repo/store/op_heads",
	"scratch/state":                    "planner/omp/profile.json",
	"scratch/data":                     "omp/sessions.sqlite",
	"go/mod":                           "github.com/sjawhar/legion@v0.1.0/go.mod",
	"uv/cache":                         "wheels-v1/pkg-1.0-py3-none-any.whl",
	"uv/python":                        "cpython-3.13.1-linux-x86_64/bin/python3",
	"scratch/cache/ms-playwright":      "chromium-1200/chrome-linux/chrome",
	"scratch/cache/legion-claude-code": "node_modules/.package-lock.json",
	"scratch/leak-check":               "public-leak-check.sh",
}

const fixtureRoleWork = "scratch/tmp/role-work/clone/.jj/repo/store/op_heads"

var fixtureKeptFiles = len(ProtectedPaths) + 5

type trimFixture struct {
	t         *testing.T
	root      string
	proc      string
	self      int
	roots     []ReclaimableRoot
	coverRoot string
	cover     RoleCover

	protected  []fixtureFile
	entries    []*fixtureEntry
	namedAfter int

	clock     *fakeClock
	ticks     *fakeTicks
	walkTicks *fakeTicks

	mu      sync.Mutex
	set     *shimwire.LauncherVolumeTrim
	period  time.Duration
	onSet   func()
	reads   int
	reading func(call int) volumeUsage
	onRead  func(call int)
	sent    []shimwire.LauncherVolumeReport
	sendErr error
	lines   []string
}

func newTrimFixture(t *testing.T, perRoot int) *trimFixture {
	t.Helper()
	root := t.TempDir()
	cover := t.TempDir()
	f := &trimFixture{
		t:         t,
		root:      root,
		self:      os.Getpid(),
		roots:     rebasedRoots(root),
		coverRoot: cover,
		cover:     coverUnder(t, cover),
		clock:     newFakeClock(),
		ticks:     &fakeTicks{},
		walkTicks: &fakeTicks{},
		reading: func(int) volumeUsage {
			return volumeUsage{UsedBytes: percentBytes(50), AvailableBytes: fixtureVolumeBytes - percentBytes(50)}
		},
	}
	f.proc, _ = writeProcFixture(t)
	f.buildProtected()
	f.buildRoots(perRoot)
	f.assertKeptBuilt()
	return f
}

func coverUnder(t *testing.T, root string) RoleCover {
	t.Helper()
	var cover RoleCover
	for _, named := range roleCoverFlags {
		if named.optional {
			continue
		}
		dir := filepath.Join(root, named.flag)
		if named.at(&cover) == &cover.HomeLayers {
			dir = filepath.Join(dir, "pod")
		}
		*named.at(&cover) = dir
		mkdirFixture(t, dir)
	}
	for _, path := range cover.requiredUnder(root) {
		mkdirFixture(t, path)
	}
	return cover
}

func rebase(root, path string) string {
	return filepath.Join(root, strings.TrimPrefix(path, VolumeRoot+"/"))
}

func (f *trimFixture) endWalk(ctx context.Context) measured {
	f.t.Helper()
	if at, live := f.walkTicks.live(volumeWalkBudget); !live || !f.walkTicks.offer(f.t, at, waitBound(f.t)) {
		f.t.Error("the walk is not waiting on its budget: nothing took the tick")
	}
	<-ctx.Done()
	return measured{cut: true}
}

func rebasedRoots(root string) []ReclaimableRoot {
	out := make([]ReclaimableRoot, 0, len(ReclaimableRoots))
	for _, reclaimable := range ReclaimableRoots {
		out = append(out, ReclaimableRoot{
			Path:   rebase(root, reclaimable.Path),
			Entry:  reclaimable.Entry,
			Except: reclaimable.Except,
		})
	}
	return out
}

func rebasedOnto(root string, roots []ReclaimableRoot) []ReclaimableRoot {
	out := make([]ReclaimableRoot, 0, len(roots))
	for _, reclaimable := range roots {
		out = append(out, ReclaimableRoot{
			Path:   rebase(root, reclaimable.Path),
			Entry:  reclaimable.Entry,
			Except: reclaimable.Except,
		})
	}
	return out
}

func (f *trimFixture) buildProtected() {
	f.t.Helper()
	at := f.clock.at.Add(-90 * time.Minute)
	for _, protected := range ProtectedPaths {
		relative := strings.TrimPrefix(protected, VolumeRoot+"/")
		under, ok := fixtureProtectedFiles[relative]
		if !ok {
			f.t.Fatalf("the protected path %s has no file in this file's table: add one, or a case here would pass without ever showing the trimmer leaves it alone", protected)
		}
		f.keep(filepath.Join(rebase(f.root, protected), under), at)
	}
	f.keep(filepath.Join(f.root, fixtureRoleWork), at)
}

func (f *trimFixture) keep(path string, at time.Time) {
	f.t.Helper()
	mkdirFixture(f.t, filepath.Dir(path))
	content := []byte("kept: " + path)
	if err := os.WriteFile(path, content, 0o644); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		f.t.Fatal(err)
	}
	f.protected = append(f.protected, fixtureFile{path: path, content: content, at: at})
}

func (f *trimFixture) assertKeptBuilt() {
	f.t.Helper()
	present := 0
	for _, file := range f.protected {
		if f.exists(file.path) {
			present++
		}
	}
	if present != fixtureKeptFiles {
		f.t.Fatalf("before any sweep the fixture holds %d of the files the trimmer must never touch (%d recorded), want the %d every case counts: %v",
			present, len(f.protected), fixtureKeptFiles, f.protected)
	}
	holds := func(under string, kept func(path string) bool) bool {
		return slices.ContainsFunc(f.protected, func(file fixtureFile) bool {
			return strings.HasPrefix(file.path, under+"/") && kept(file.path) && f.exists(file.path)
		})
	}
	for _, protected := range ProtectedPaths {
		if under := rebase(f.root, protected); !holds(under, func(string) bool { return true }) {
			f.t.Fatalf("before any sweep the fixture holds no file under the protected path %s (%s): a case would pass without ever showing the trimmer leaves it alone", protected, under)
		}
	}
	for _, root := range f.roots {
		if root.Entry != GoBuildTrees {
			continue
		}
		outsideGoBuild := func(path string) bool {
			first, _, _ := strings.Cut(strings.TrimPrefix(path, root.Path+"/"), "/")
			return !isGoBuildTree(first)
		}
		if !holds(root.Path, outsideGoBuild) {
			f.t.Fatalf("before any sweep the fixture holds no file in $TMPDIR (%s) outside a go-build directory: a case would pass without ever showing the trimmer leaves a role's own work there alone", root.Path)
		}
	}
}

func (f *trimFixture) buildRoots(perRoot int) {
	f.t.Helper()
	for _, root := range f.roots {
		mkdirFixture(f.t, root.Path)
		switch root.Entry {
		case GoBuildTrees:
			for at := range perRoot {
				f.addTree(filepath.Join(root.Path, fmt.Sprintf("go-build%09d", at)), root.Entry)
			}
			f.keep(filepath.Join(root.Path, "tmp.XXXXscratch", "notes.md"), f.clock.at.Add(-30*24*time.Hour))
		case GoCacheEntries:
			for at := range perRoot {
				shard := filepath.Join(root.Path, fmt.Sprintf("%02x", at%16))
				mkdirFixture(f.t, shard)
				suffix := "-a"
				if at%4 == 3 {
					suffix = "-d"
				}
				name := filepath.Join(shard, fmt.Sprintf("%032x%s", at, suffix))
				if suffix == "-d" && at%8 == 3 {
					f.addTree(name, root.Entry)
					continue
				}
				f.addFile(name, root.Entry)
			}
			for _, own := range []string{"trim.txt", "README"} {
				f.keep(filepath.Join(root.Path, own), f.clock.at.Add(-30*24*time.Hour))
			}
			f.keep(filepath.Join(root.Path, "00", "0123456789abcdef0123456789abcdef"), f.clock.at.Add(-30*24*time.Hour))
		case ImmediateChildren:
			for at := range perRoot {
				f.addTree(filepath.Join(root.Path, fmt.Sprintf("tool-%09d", at)), root.Entry)
			}
		}
	}
}

func (f *trimFixture) addTree(path string, rule EntryRule) *fixtureEntry {
	f.t.Helper()
	at := f.ageOf()
	inside := filepath.Join(path, "b1")
	mkdirFixture(f.t, inside)
	writeAged(f.t, filepath.Join(inside, "out"), at)
	for _, dir := range []string{inside, path} {
		if err := os.Chtimes(dir, at, at); err != nil {
			f.t.Fatal(err)
		}
	}
	return f.record(path, rule, at)
}

func (f *trimFixture) addFile(path string, rule EntryRule) *fixtureEntry {
	f.t.Helper()
	at := f.ageOf()
	writeAged(f.t, path, at)
	return f.record(path, rule, at)
}

func (f *trimFixture) ageOf() time.Time {
	at := f.namedAfter
	f.namedAfter++
	return f.clock.at.Add(-2 * time.Hour).Add(-time.Duration(at*37%1021) * time.Minute)
}

func (f *trimFixture) record(path string, rule EntryRule, at time.Time) *fixtureEntry {
	entry := &fixtureEntry{path: path, rule: rule, at: at, bytes: fixtureEntryBytes}
	f.entries = append(f.entries, entry)
	return entry
}

func (f *trimFixture) oldestFirst() []*fixtureEntry {
	out := slices.Clone(f.entries)
	sort.SliceStable(out, func(a, b int) bool {
		if !out[a].at.Equal(out[b].at) {
			return out[a].at.Before(out[b].at)
		}
		return out[a].path < out[b].path
	})
	return out
}

func (f *trimFixture) byName() []*fixtureEntry {
	out := slices.Clone(f.entries)
	sort.SliceStable(out, func(a, b int) bool { return out[a].path < out[b].path })
	return out
}

func (f *trimFixture) exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func (f *trimFixture) gone() []string {
	var out []string
	for _, entry := range f.entries {
		if !f.exists(entry.path) {
			out = append(out, entry.path)
		}
	}
	return out
}

func (f *trimFixture) modelled(start float64) func(int) volumeUsage {
	var total uint64
	for _, entry := range f.entries {
		total += entry.bytes
	}
	base := percentBytes(start) - total
	return func(int) volumeUsage {
		used := base
		for _, entry := range f.entries {
			if f.exists(entry.path) {
				used += entry.bytes
			}
		}
		return volumeUsage{UsedBytes: used, AvailableBytes: fixtureVolumeBytes - used}
	}
}

func usageAt(percent float64) volumeUsage {
	used := percentBytes(percent)
	return volumeUsage{UsedBytes: used, AvailableBytes: fixtureVolumeBytes - used}
}

func steady(percent float64) func(int) volumeUsage {
	return func(int) volumeUsage { return usageAt(percent) }
}

func (f *trimFixture) useVolume(reading func(call int) volumeUsage) {
	f.mu.Lock()
	f.reading = reading
	f.mu.Unlock()
}

func (f *trimFixture) readUsage(path string) (volumeUsage, error) {
	if path != f.root {
		f.t.Errorf("the trimmer read the volume at %s, want the case's own tree %s", path, f.root)
	}
	f.mu.Lock()
	f.reads++
	call, answer, hook := f.reads, f.reading, f.onRead
	f.mu.Unlock()
	if hook != nil {
		hook(call)
	}
	return answer(call), nil
}

func (f *trimFixture) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func (f *trimFixture) setOnRead(hook func(call int)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onRead = hook
}

func (f *trimFixture) setOnSettings(hook func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onSet = hook
}

func (f *trimFixture) settings() *shimwire.LauncherVolumeTrim {
	f.mu.Lock()
	hook := f.onSet
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.set == nil {
		return nil
	}
	set := *f.set
	return &set
}

func (f *trimFixture) trimming() bool {
	set := f.settings()
	return set != nil && len(refusedTrimSettings(*set)) == 0
}

func (f *trimFixture) setSettings(set *shimwire.LauncherVolumeTrim) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.set = set
	if set != nil {
		f.period = settingsInterval(*set)
	}
}

func (f *trimFixture) interval() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.period
}

func (f *trimFixture) send(report shimwire.LauncherVolumeReport) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return f.sendErr
	}
	f.sent = append(f.sent, report)
	return nil
}

func (f *trimFixture) refuseSends(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendErr = err
}

func (f *trimFixture) reports() []shimwire.LauncherVolumeReport {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}

func (f *trimFixture) log(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	f.mu.Lock()
	f.lines = append(f.lines, line)
	f.mu.Unlock()
	f.t.Log(line)
}

func (f *trimFixture) logged(want string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, line := range f.lines {
		if strings.Contains(line, want) {
			count++
		}
	}
	return count
}

func (f *trimFixture) linesWritten() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.lines)
}

func (f *trimFixture) assertPrefixed() {
	f.t.Helper()
	lines := f.linesWritten()
	if len(lines) == 0 {
		f.t.Fatal("the trimmer wrote no line at all: a person reading the pod's log would see nothing of it")
	}
	for _, line := range lines {
		if !strings.HasPrefix(line, volumeTrimLog) {
			f.t.Errorf("the trimmer wrote %q, want every line behind the prefix %q", line, volumeTrimLog)
		}
	}
}

func (f *trimFixture) trimmer() *trimmer {
	tr := newTrimmer(f.settings, f.trimming, f.send, f.log, f.cover, startRemover(&pidGuard{}, false, nil))
	f.aim(tr)
	tr.roots = rebasedOnto(f.root, tr.roots)
	return tr
}

func (f *trimFixture) aim(tr *trimmer) {
	tr.volumeRoot, tr.procRoot, tr.self, tr.readUsage = f.root, f.proc, f.self, f.readUsage
	tr.now, tr.ticks, tr.walkTicks = f.clock.now, f.ticks.make, f.walkTicks.make
	tr.removals = inProcessRemovals
}

func (f *trimFixture) start(tr *trimmer) (context.CancelFunc, <-chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tr.run(ctx)
	}()
	f.t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(cleanupBound(f.t)):
			f.t.Error("the trimmer's loop did not return after the case cancelled it")
		}
	})
	return cancel, done
}

func (f *trimFixture) tick(ends string) {
	f.t.Helper()
	at, reads := f.tickUntil(ends)
	if f.clock.readings() > reads {
		testwait.WithinPolling(f.t, waitBound(f.t), testwait.Poll, "the interval that swept to end, after its pause's line and its report: its clock stopped", func() bool {
			return f.ticks.stoppedAt(at)
		})
	}
}

func (f *trimFixture) tickUntil(ends string) (int, int) {
	f.t.Helper()
	before := f.logged(ends)
	type tick struct{ at, reads int }
	taken := testwait.Until(f.t, "the trimmer to take a tick on an interval clock", func() (tick, bool) {
		at, running := f.ticks.live(f.interval())
		if !running {
			return tick{}, false
		}
		took, reads := f.handTick(at)
		return tick{at, reads}, took
	})
	testwait.WithinPolling(f.t, waitBound(f.t), testwait.Poll, "the interval to write a line holding "+strconv.Quote(ends), func() bool {
		return f.logged(ends) > before
	})
	return taken.at, taken.reads
}

func (f *trimFixture) handTick(at int) (bool, int) {
	f.ticks.mu.Lock()
	channel := f.ticks.made[at]
	f.ticks.mu.Unlock()
	f.clock.mu.Lock()
	defer f.clock.mu.Unlock()
	select {
	case channel <- time.Time{}:
		return true, f.clock.reads
	default:
		return false, 0
	}
}

type fakeClock struct {
	mu    sync.Mutex
	at    time.Time
	start time.Time
	step  time.Duration
	hook  func(clock *fakeClock)
	reads int
}

func newFakeClock() *fakeClock {
	at := time.Now()
	return &fakeClock{at: at, start: at}
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	hook := c.hook
	c.at = c.at.Add(c.step)
	c.reads++
	c.mu.Unlock()
	if hook != nil {
		hook(c)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *fakeClock) advance(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(by)
}

func (c *fakeClock) readings() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

func (c *fakeClock) moved() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at.Sub(c.start)
}

func (c *fakeClock) setHook(hook func(clock *fakeClock)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hook = hook
}

type fakeTicks struct {
	mu      sync.Mutex
	made    []chan time.Time
	every   []time.Duration
	stopped []bool
}

func (k *fakeTicks) make(every time.Duration) (<-chan time.Time, func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	channel := make(chan time.Time)
	at := len(k.made)
	k.made = append(k.made, channel)
	k.every = append(k.every, every)
	k.stopped = append(k.stopped, false)
	return channel, func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		k.stopped[at] = true
	}
}

func (k *fakeTicks) count() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.made)
}

func (k *fakeTicks) periodOf(at int) time.Duration {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.every[at]
}

func (k *fakeTicks) stoppedAt(at int) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.stopped[at]
}

func (k *fakeTicks) live(period time.Duration) (int, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for at := len(k.made) - 1; at >= 0; at-- {
		if !k.stopped[at] && k.every[at] == period {
			return at, true
		}
	}
	return -1, false
}

func (k *fakeTicks) offer(t *testing.T, at int, within time.Duration) bool {
	t.Helper()
	k.mu.Lock()
	channel := k.made[at]
	k.mu.Unlock()
	select {
	case channel <- time.Time{}:
		return true
	case <-time.After(within):
		return false
	}
}

func trimSettings() *shimwire.LauncherVolumeTrim {
	return &shimwire.LauncherVolumeTrim{HighPercent: 85, LowPercent: 70, MinAgeMinutes: 30, IntervalSeconds: 30}
}

func TestTheTrimmerRefusesSettingsOutsideItsRangesAndStaysOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		set  shimwire.LauncherVolumeTrim
		want []string
	}{
		{"an interval of zero seconds, which panics time.NewTicker",
			shimwire.LauncherVolumeTrim{HighPercent: 85, LowPercent: 70, MinAgeMinutes: 30, IntervalSeconds: 0},
			[]string{"interval_seconds is 0"}},
		{"an interval of a negative number of seconds",
			shimwire.LauncherVolumeTrim{HighPercent: 85, LowPercent: 70, MinAgeMinutes: 30, IntervalSeconds: -5},
			[]string{"interval_seconds is -5"}},
		{"an interval beyond the hour the range allows",
			shimwire.LauncherVolumeTrim{HighPercent: 85, LowPercent: 70, MinAgeMinutes: 30, IntervalSeconds: 3601},
			[]string{"interval_seconds is 3601"}},
		{"a high mark of zero, which would sweep an empty volume",
			shimwire.LauncherVolumeTrim{HighPercent: 0, LowPercent: 0, MinAgeMinutes: 30, IntervalSeconds: 30},
			[]string{"high_percent is 0", "low_percent is 0"}},
		{"a high mark of a hundred, which no reading reaches",
			shimwire.LauncherVolumeTrim{HighPercent: 100, LowPercent: 70, MinAgeMinutes: 30, IntervalSeconds: 30},
			[]string{"high_percent is 100"}},
		{"a low mark at the high mark, which no sweep could reach",
			shimwire.LauncherVolumeTrim{HighPercent: 85, LowPercent: 85, MinAgeMinutes: 30, IntervalSeconds: 30},
			[]string{"low_percent is 85 and high_percent is 85"}},
		{"a low mark above the high mark",
			shimwire.LauncherVolumeTrim{HighPercent: 70, LowPercent: 85, MinAgeMinutes: 30, IntervalSeconds: 30},
			[]string{"low_percent is 85 and high_percent is 70"}},
		{"a minimum age of zero minutes, which would delete a cache being written",
			shimwire.LauncherVolumeTrim{HighPercent: 85, LowPercent: 70, MinAgeMinutes: 0, IntervalSeconds: 30},
			[]string{"min_age_minutes is 0"}},
		{"a minimum age past the maximum, whose cutoff would land after the sweep's own start",
			shimwire.LauncherVolumeTrim{HighPercent: 85, LowPercent: 70, MinAgeMinutes: shimwire.VolumeMinAgeMax + 1, IntervalSeconds: 30},
			[]string{fmt.Sprintf("min_age_minutes is %d", shimwire.VolumeMinAgeMax+1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrimFixture(t, 1)
			f.useVolume(steady(99))
			set := tc.set
			f.setSettings(&set)
			tr := f.trimmer()

			cancel, done := f.start(tr)
			testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to refuse the settings and stay off", func() bool {
				return f.logged("stays off") > 0
			})

			for at := range f.ticks.count() {
				if period := f.ticks.periodOf(at); period != volumeSettingsWait {
					t.Errorf("the trimmer made a clock of %s on refused settings, want none but the %s it waits for settings on: it must not start a ticker it would have to panic on", period, volumeSettingsWait)
				}
			}
			if reads := f.readCount(); reads != 0 {
				t.Errorf("the trimmer read the volume %d times on refused settings, want none", reads)
			}
			for _, want := range tc.want {
				if f.logged(want) == 0 {
					t.Errorf("the trimmer logged no line holding %q; it wrote %q", want, f.linesWritten())
				}
			}
			if f.logged("stays off") == 0 {
				t.Errorf("the trimmer did not log that it stays off; it wrote %q", f.linesWritten())
			}
			cancel()
			select {
			case <-done:
			case <-time.After(waitBound(t)):
				t.Fatal("run did not return when the container's own context ended")
			}
			f.assertPrefixed()
		})
	}

	if refusals := refusedTrimSettings(*trimSettings()); len(refusals) > 0 {
		t.Errorf("the settings a pod runs by were refused: %v", refusals)
	}
	for _, edge := range []shimwire.LauncherVolumeTrim{
		{HighPercent: 99, LowPercent: 1, MinAgeMinutes: 1, IntervalSeconds: 1},
		{HighPercent: 2, LowPercent: 1, MinAgeMinutes: shimwire.VolumeMinAgeMax, IntervalSeconds: 3600},
	} {
		if refusals := refusedTrimSettings(edge); len(refusals) > 0 {
			t.Errorf("the settings at the edge of the ranges %+v were refused: %v", edge, refusals)
		}
	}
}

func TestAnAgeWhoseCutoffWouldOverflowNeverSweepsAnEntryWrittenMomentsAgo(t *testing.T) {
	t.Parallel()
	const overflowingAge = 2147483647
	f := newTrimFixture(t, 2)
	f.useVolume(steady(99))

	fresh := f.addTree(filepath.Join(f.roots[3].Path, "fresh-install-cache-entry"), f.roots[3].Entry)
	for _, path := range []string{filepath.Join(fresh.path, "b1", "out"), filepath.Join(fresh.path, "b1"), fresh.path} {
		if err := os.Chtimes(path, f.clock.at, f.clock.at); err != nil {
			t.Fatal(err)
		}
	}
	fresh.at = f.clock.at

	if len(f.entries) == 0 || !f.exists(fresh.path) {
		t.Fatalf("the fixture holds %d entries and the fresh one at %s is there: %v — the case would read a behaviour nothing staged", len(f.entries), fresh.path, f.exists(fresh.path))
	}
	if age := f.clock.at.Sub(fresh.at); age > 0 {
		t.Fatalf("the fresh entry reads %s old, want the moment the case wrote it", age)
	}

	set := trimSettings()
	set.MinAgeMinutes = overflowingAge
	f.setSettings(set)
	f.start(f.trimmer())

	testwait.Eventually(t, "the trimmer to stay off or end a sweep", func() bool {
		if at, running := f.ticks.live(settingsInterval(*set)); running {
			f.ticks.offer(t, at, 200*time.Millisecond)
		}
		return f.logged("stays off") > 0 || f.logged("the sweep ended") > 0
	})

	if !f.exists(fresh.path) {
		t.Errorf("the trimmer deleted %s, written moments ago, under a minimum age of %d minutes: that age wraps the sweep's cutoff past the sweep's own start, which makes every entry of every root eligible however recently it was written", fresh.path, overflowingAge)
	}
	if gone := f.gone(); len(gone) > 0 {
		t.Errorf("the trimmer deleted %d of the %d entries under an age it must refuse: %v", len(gone), len(f.entries), gone)
	}
	if f.logged("stays off") == 0 {
		t.Errorf("the trimmer did not refuse the settings and stay off; it wrote %q", f.linesWritten())
	}
	if reads := f.readCount(); reads != 0 {
		t.Errorf("the trimmer read the volume %d times on refused settings, want none", reads)
	}
	f.assertProtected()
	f.assertPrefixed()
}

func TestASweepAtTheGreatestMinimumAgeDeletesPastItAndKeepsInsideIt(t *testing.T) {
	t.Parallel()
	const (
		greatest = 7 * 24 * 60
		past     = (greatest + 1) * time.Minute
		inside   = (greatest - 1) * time.Minute
	)
	f := newTrimFixture(t, 1)
	root := f.roots[3]
	if root.Entry != ImmediateChildren {
		t.Fatalf("the fourth reclaimable root is %+v, want bun's install cache, whose entries are its immediate children", root)
	}
	retime := func(entry *fixtureEntry, at time.Time) {
		t.Helper()
		for _, path := range []string{filepath.Join(entry.path, "b1", "out"), filepath.Join(entry.path, "b1"), entry.path} {
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
		}
		entry.at = at
	}
	older := f.addTree(filepath.Join(root.Path, "tool-a-minute-past-the-week"), root.Entry)
	retime(older, f.clock.at.Add(-past))
	younger := f.addTree(filepath.Join(root.Path, "tool-a-minute-inside-the-week"), root.Entry)
	retime(younger, f.clock.at.Add(-inside))

	f.useVolume(steady(90))
	set := trimSettings()
	set.MinAgeMinutes = greatest
	f.setSettings(set)
	f.start(f.trimmer())

	f.tick("the sweep ended")

	if f.exists(older.path) {
		t.Errorf("the sweep kept %s, which read %s old under a minimum age of %d minutes: an entry past the age the settings asked for is the entry this trimmer exists to delete",
			older.path, f.clock.at.Sub(older.at), greatest)
	}
	if !f.exists(younger.path) {
		t.Errorf("the sweep deleted %s, which read %s old under a minimum age of %d minutes: an entry inside the age the settings asked for is one a role may still be using",
			younger.path, f.clock.at.Sub(younger.at), greatest)
	}
	f.assertProtected()
	f.assertPrefixed()
}

func TestAnEntryExactlyTheMinimumAgeOldIsDeletedAndOneASecondInsideItIsKept(t *testing.T) {
	t.Parallel()
	const minAge = 30 * time.Minute
	f := newTrimFixture(t, 0)
	root := f.roots[3]
	if root.Entry != ImmediateChildren {
		t.Fatalf("the fourth reclaimable root is %+v, want bun's install cache, whose entries are its immediate children", root)
	}
	f.clock.advance(f.clock.at.Truncate(time.Second).Add(time.Second).Sub(f.clock.at))
	cutoff := f.clock.at.Add(-minAge)
	retime := func(entry *fixtureEntry, at time.Time) {
		t.Helper()
		for _, path := range []string{filepath.Join(entry.path, "b1", "out"), filepath.Join(entry.path, "b1"), entry.path} {
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
			info, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if !info.ModTime().Equal(at) {
				t.Fatalf("%s reads as written at %s, want the %s the case wrote: the case would not stand where it says", path, info.ModTime(), at)
			}
		}
		entry.at = at
	}
	exactly := f.addTree(filepath.Join(root.Path, "tool-exactly-the-minimum-age"), root.Entry)
	retime(exactly, cutoff)
	inside := f.addTree(filepath.Join(root.Path, "tool-a-second-inside-the-minimum-age"), root.Entry)
	retime(inside, cutoff.Add(time.Second))

	f.useVolume(steady(90))
	set := trimSettings()
	set.MinAgeMinutes = int(minAge / time.Minute)
	f.setSettings(set)
	out := f.trimmer().sweep(context.Background(), *set, steady(90)(0))

	if f.exists(exactly.path) {
		t.Errorf("the sweep kept %s, whose newest time is exactly %s before the sweep began under a minimum age of %s: that entry is not inside the age, and R3 keeps only the entries that are (%s)",
			exactly.path, minAge, minAge, out.reason)
	}
	if !f.exists(inside.path) {
		t.Errorf("the sweep deleted %s, whose newest time is a second inside the minimum age of %s: an entry inside the age is one a role may still be using", inside.path, minAge)
	}
	if out.deletions != 1 {
		t.Errorf("the sweep deleted %d entries, want the one at the minimum age: %s", out.deletions, out.reason)
	}
	f.assertProtected()
}

func TestAnAgeAMinutePastTheGreatestIsRefusedAndSweepsNothing(t *testing.T) {
	t.Parallel()
	const pastGreatest = 10081
	f := newTrimFixture(t, 2)
	f.useVolume(steady(99))

	root := f.roots[3]
	stale := f.addTree(filepath.Join(root.Path, "tool-past-the-week"), root.Entry)
	aged := f.clock.at.Add(-(pastGreatest + 1) * time.Minute)
	for _, path := range []string{filepath.Join(stale.path, "b1", "out"), filepath.Join(stale.path, "b1"), stale.path} {
		if err := os.Chtimes(path, aged, aged); err != nil {
			t.Fatal(err)
		}
	}
	stale.at = aged

	if len(f.entries) == 0 || !f.exists(stale.path) {
		t.Fatalf("the fixture holds %d entries and the staged one at %s is there: %v — the case would read a behaviour nothing staged", len(f.entries), stale.path, f.exists(stale.path))
	}
	if age := f.clock.at.Sub(stale.at); age <= pastGreatest*time.Minute {
		t.Fatalf("the staged entry reads %s old, want more than the %d minutes these settings ask for: a sweep running by them must have it to delete", age, pastGreatest)
	}

	refusals := refusedTrimSettings(shimwire.LauncherVolumeTrim{HighPercent: 85, LowPercent: 70, MinAgeMinutes: pastGreatest, IntervalSeconds: 30})
	if !slices.ContainsFunc(refusals, func(refusal string) bool { return strings.Contains(refusal, "min_age_minutes is 10081") }) {
		t.Errorf("refusedTrimSettings answered %v for a minimum age of %d minutes, want the key named with its value: seven days is the greatest age an operator may ask for", refusals, pastGreatest)
	}

	set := trimSettings()
	set.MinAgeMinutes = pastGreatest
	f.setSettings(set)
	f.start(f.trimmer())

	testwait.Eventually(t, "the trimmer to stay off or end a sweep", func() bool {
		if at, running := f.ticks.live(settingsInterval(*set)); running {
			f.ticks.offer(t, at, 200*time.Millisecond)
		}
		return f.logged("stays off") > 0 || f.logged("the sweep ended") > 0
	})

	if !f.exists(stale.path) {
		t.Errorf("the trimmer deleted %s under a minimum age of %d minutes, which is past the greatest an operator may ask for: settings outside the trimmer's own ranges are refused and the trimmer stays off", stale.path, pastGreatest)
	}
	if gone := f.gone(); len(gone) > 0 {
		t.Errorf("the trimmer deleted %d of the %d entries under an age it must refuse: %v", len(gone), len(f.entries), gone)
	}
	if f.logged(fmt.Sprintf("min_age_minutes is %d", pastGreatest)) == 0 {
		t.Errorf("the trimmer refused the settings without naming the key and the value; it wrote %q", f.linesWritten())
	}
	if f.logged("stays off") == 0 {
		t.Errorf("the trimmer did not refuse the settings and stay off; it wrote %q", f.linesWritten())
	}
	if reads := f.readCount(); reads != 0 {
		t.Errorf("the trimmer read the volume %d times on refused settings, want none", reads)
	}
	f.assertProtected()
	f.assertPrefixed()
}

func TestARefusalThatDoesNotChangeIsLoggedOnce(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 1)
	f.useVolume(steady(50))
	f.setSettings(trimSettings())
	f.start(f.trimmer())
	f.tick("nothing to sweep")

	wide := *trimSettings()
	wide.HighPercent = shimwire.VolumeMarkMax + 1
	refusedHigh := fmt.Sprintf("high_percent is %d", wide.HighPercent)
	f.setSettings(&wide)
	f.tick("it starts no ticker on refused settings")
	const polls = 4
	for range polls {
		offerSettingsTick(t, f)
	}
	switch {
	case f.logged(refusedHigh) != 1:
		t.Errorf("the trimmer wrote %d lines refusing the same settings over %d polls, want the one a standing state gets; it wrote %q",
			f.logged(refusedHigh), polls, f.linesWritten())
	case f.logged("it starts no ticker on refused settings") != 1:
		t.Errorf("the trimmer wrote %d of the refusal's trailing lines, want one", f.logged("it starts no ticker on refused settings"))
	}

	wider := wide
	wider.MinAgeMinutes = 0
	f.setSettings(&wider)
	offerSettingsTick(t, f)
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to say the refusal whose text changed", func() bool {
		return f.logged("min_age_minutes is 0") == 1
	})
	if said := f.logged(refusedHigh); said != 2 {
		t.Errorf("the first reason was written %d times, want it said again as part of the refusal it is now half of", said)
	}

	f.setSettings(trimSettings())
	offerSettingsTicksUntil(t, f, "the trimmer to start again on settings it can run", func() bool {
		return f.logged(volumeTrimLog+"started: trimmer") == 2
	})
	f.tick("nothing to sweep")
	f.setSettings(&wide)
	f.tick("it starts no ticker on refused settings")
	if said := f.logged(refusedHigh); said != 3 {
		t.Errorf("the refusal that came back after settings the trimmer ran by was written %d times in all, want three: a state the pod has left is news when it returns", said)
	}
	if reads := f.readCount(); reads != 2 {
		t.Errorf("the trimmer read the volume %d times, want the 2 intervals that ran by settings it can run", reads)
	}
	f.assertPrefixed()
}

func TestARefusedAnswerSwitchesARunningTrimmerOff(t *testing.T) {
	t.Parallel()
	wide := *trimSettings()
	wide.HighPercent = shimwire.VolumeMarkMax + 1
	refusedHigh := fmt.Sprintf("high_percent is %d", wide.HighPercent)

	t.Run("it stays off and names the key and the value", func(t *testing.T) {
		f := newTrimFixture(t, 1)
		f.useVolume(steady(50))
		f.setSettings(trimSettings())
		f.start(f.trimmer())
		f.tick("nothing to sweep")

		f.useVolume(steady(90))
		f.setSettings(&wide)
		f.tick("it starts no ticker on refused settings")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the interval clock to be stopped", func() bool {
			_, running := f.ticks.live(f.interval())
			return !running
		})
		for range 3 {
			offerSettingsTick(t, f)
		}
		switch {
		case f.logged(refusedHigh) != 1:
			t.Errorf("the trimmer wrote %d lines naming %q, want the one refusal; it wrote %q", f.logged(refusedHigh), refusedHigh, f.linesWritten())
		case f.readCount() != 1:
			t.Errorf("the trimmer read the volume %d times, want only the interval before the refusal: it must stay off on settings it refuses", f.readCount())
		case len(f.gone()) != 0:
			t.Errorf("%d entries were deleted after the trimmer refused its settings", len(f.gone()))
		case f.logged("sweeping") != 0:
			t.Errorf("the trimmer swept %d times after the refusal, want none", f.logged("sweeping"))
		}
		f.assertProtected()
		f.assertPrefixed()
	})

	t.Run("a report it was holding is sent on the connection that answered", func(t *testing.T) {
		f := newTrimFixture(t, 25)
		f.useVolume(f.modelled(90))
		f.setSettings(trimSettings())
		f.refuseSends(errors.New("no daemon connection is up to carry it"))
		f.start(f.trimmer())
		f.tick("the sweep ended")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to hold the report the outage refused", func() bool {
			return f.logged("holding it for the next attempt") == 1
		})

		f.refuseSends(nil)
		f.setSettings(&wide)
		f.tick("it starts no ticker on refused settings")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the held report to reach the daemon", func() bool { return len(f.reports()) == 1 })
		if report := f.reports()[0]; report.UsedBytes != int64(percentBytes(80)) {
			t.Errorf("the report sent carries %d used bytes, want the %d of the sweep that was held", report.UsedBytes, percentBytes(80))
		}
	})

	t.Run("an answer with no settings afterwards discards a report it still holds", func(t *testing.T) {
		f := newTrimFixture(t, 25)
		f.useVolume(f.modelled(90))
		f.setSettings(trimSettings())
		f.refuseSends(errors.New("no daemon connection is up to carry it"))
		f.start(f.trimmer())
		f.tick("the sweep ended")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to hold the report the outage refused", func() bool {
			return f.logged("holding it for the next attempt") == 1
		})

		f.setSettings(&wide)
		f.tick("it starts no ticker on refused settings")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to try the held report at the refusal", func() bool {
			return f.logged("the held report could not be sent either") == 1
		})

		f.setSettings(nil)
		offerSettingsTick(t, f)
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to wait on an answer that carries no settings", func() bool {
			return f.logged("no settings are in force, so the trimmer stays off") == 1
		})

		f.refuseSends(nil)
		f.setSettings(trimSettings())
		offerSettingsTicksUntil(t, f, "the trimmer to start again on settings it can run", func() bool {
			return f.logged(volumeTrimLog+"started: trimmer") == 2
		})
		f.tick("nothing to sweep")
		if sent := f.reports(); len(sent) != 0 {
			t.Errorf("the trimmer sent %d reports after an answer with no settings, want the held one discarded: %+v", len(sent), sent)
		}
	})
}

func TestAVolumeTheTrimmerCannotReadIsSaidOnce(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 1)
	f.useVolume(steady(50))
	f.setSettings(trimSettings())
	tr := f.trimmer()

	working := tr.readUsage
	var mu sync.Mutex
	failing := true
	tr.readUsage = func(path string) (volumeUsage, error) {
		mu.Lock()
		bad := failing
		mu.Unlock()
		if bad {
			return volumeUsage{}, errors.New("launcher: statfs " + path + ": input/output error")
		}
		return working(path)
	}
	fails := func(bad bool) {
		mu.Lock()
		failing = bad
		mu.Unlock()
	}

	set := *trimSettings()
	const unreadable = "could not be read"
	for at := 1; at <= 3; at++ {
		if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
			t.Fatalf("the interval %d ended the trimmer (%v), want a volume it cannot read to be no ending at all", at, ending)
		}
		if said := f.logged(unreadable); said != 1 {
			t.Fatalf("the trimmer wrote %d lines about a volume it cannot read over %d intervals, want the one a standing state gets; it wrote %q",
				said, at, f.linesWritten())
		}
	}

	fails(false)
	tr.tick(context.Background(), &set)
	fails(true)
	tr.tick(context.Background(), &set)
	if said := f.logged(unreadable); said != 2 {
		t.Errorf("the error that came back after a reading that worked was written %d times in all, want two: a state the pod has left is news when it returns; it wrote %q",
			said, f.linesWritten())
	}
	f.assertPrefixed()
}

func TestAReadingBelowTheHighMarkSweepsNothing(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 6)
	f.useVolume(steady(84.9))
	f.setSettings(trimSettings())
	before := treeSnapshot(t, f.root)
	if len(before) == 0 {
		t.Fatal("the fixture built no file at all")
	}

	tr := f.trimmer()
	f.start(tr)
	f.tick("nothing to sweep")

	if reads := f.readCount(); reads != 1 {
		t.Errorf("the trimmer read the volume %d times in one interval below the high mark, want exactly 1", reads)
	}
	if gone := f.gone(); len(gone) > 0 {
		t.Errorf("the trimmer deleted %d entries below the high mark: %v", len(gone), gone)
	}
	assertTreeUnchanged(t, f.root, before)
	f.assertPrefixed()
	if f.logged("84.9% full") == 0 {
		t.Errorf("the trimmer logged no reading; it wrote %q", f.linesWritten())
	}
}

func treeSnapshot(t *testing.T, root string) map[string]fixtureFile {
	t.Helper()
	out := map[string]fixtureFile{}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		file := fixtureFile{path: path, at: info.ModTime()}
		if info.Mode().IsRegular() {
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			file.content = content
		}
		out[path] = file
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func assertTreeUnchanged(t *testing.T, root string, before map[string]fixtureFile) {
	t.Helper()
	after := treeSnapshot(t, root)
	for path, was := range before {
		is, there := after[path]
		switch {
		case !there:
			t.Errorf("%s is gone, want the whole tree left alone", path)
		case !is.at.Equal(was.at):
			t.Errorf("%s was last written at %s, want the %s it held: the trimmer must not write to what it does not delete", path, is.at, was.at)
		case string(is.content) != string(was.content):
			t.Errorf("%s holds %q, want %q", path, is.content, was.content)
		}
	}
	for path := range after {
		if _, there := before[path]; !there {
			t.Errorf("%s was made under the volume, want the trimmer to write nothing", path)
		}
	}
}

func (f *trimFixture) assertProtected() {
	f.t.Helper()
	if len(f.protected) != fixtureKeptFiles {
		f.t.Fatalf("the fixture holds %d protected files, want the %d this case counts: %v", len(f.protected), fixtureKeptFiles, f.protected)
	}
	for _, file := range f.protected {
		info, err := os.Lstat(file.path)
		if err != nil {
			f.t.Errorf("the protected file %s: %v", file.path, err)
			continue
		}
		if !info.ModTime().Equal(file.at) {
			f.t.Errorf("the protected file %s was last written at %s, want the %s it was made with", file.path, info.ModTime(), file.at)
		}
		content, err := os.ReadFile(file.path)
		if err != nil {
			f.t.Errorf("the protected file %s: %v", file.path, err)
			continue
		}
		if string(content) != string(file.content) {
			f.t.Errorf("the protected file %s holds %q, want %q", file.path, content, file.content)
		}
	}
	for _, root := range f.roots {
		if !f.exists(root.Path) {
			f.t.Errorf("the reclaimable root %s was unlinked, want the trimmer to delete only entries inside it: a role's tool holds its flock on the root's own inode", root.Path)
		}
	}
}

//nolint:paralleltest // it clears the whole process's environment (withEmptyEnvironment).
func TestTheSweepDeletesOldestFirstAcrossEveryRootUntilTheLowMark(t *testing.T) {
	const perRoot = 80
	f := newTrimFixture(t, perRoot)
	f.useVolume(f.modelled(90))
	f.setSettings(trimSettings())
	withEmptyEnvironment(t)

	if len(f.entries) != 4*perRoot {
		t.Fatalf("the fixture made %d entries, want %d: four roots of %d", len(f.entries), 4*perRoot, perRoot)
	}
	tr := f.trimmer()
	sameRoot := func(a, b ReclaimableRoot) bool {
		return a.Path == b.Path && a.Entry == b.Entry && slices.Equal(a.Except, b.Except)
	}
	if !slices.EqualFunc(tr.roots, f.roots, sameRoot) {
		t.Fatalf("the trimmer built under an empty environment sweeps the roots %+v, want the written-out ReclaimableRoots %+v on this case's tree: its roots are a read of the environment",
			tr.roots, f.roots)
	}
	out := tr.sweep(context.Background(), *trimSettings(), f.modelled(90)(0))

	if out.deletions != 200 {
		t.Errorf("the sweep deleted %d entries, want the 200 that take the modelled volume from 90%% to the low mark of 70%%: %s", out.deletions, out.reason)
	}
	if !strings.Contains(out.reason, "low mark") {
		t.Errorf("the sweep stopped because %q, want the low mark", out.reason)
	}
	if out.report {
		t.Error("the sweep that reached the low mark asks for a report, want none: the daemon hears only about a sweep that could not get there")
	}
	if reads := f.readCount(); reads != 2 {
		t.Errorf("the sweep read the volume %d times, want 2: one after each hundred deletions, with the interval's own reading passed into it", reads)
	}

	oldest := f.oldestFirst()
	gone := f.gone()
	if len(gone) != 200 {
		t.Fatalf("%d entries are gone, want the 200 the sweep counted", len(gone))
	}
	for at, entry := range oldest {
		switch {
		case at < 200 && f.exists(entry.path):
			t.Errorf("the %dth oldest entry %s (written %s) is still there, want the oldest 200 deleted", at, entry.path, entry.at)
		case at >= 200 && !f.exists(entry.path):
			t.Errorf("the %dth oldest entry %s (written %s) is gone, want the sweep to stop at the low mark", at, entry.path, entry.at)
		}
	}
	roots := map[string]int{}
	for _, entry := range oldest[:200] {
		for _, root := range f.roots {
			if strings.HasPrefix(entry.path, root.Path+"/") {
				roots[root.Path]++
			}
		}
	}
	if len(roots) != 4 {
		t.Errorf("the 200 oldest entries come from %d roots (%v), want all four: the case cannot tell a sweep across the roots from one root at a time", len(roots), roots)
	}

	byName := f.byName()[:200]
	wrongly := 0
	for _, entry := range byName {
		if f.exists(entry.path) {
			wrongly++
		}
	}
	if wrongly == 0 {
		t.Fatal("every entry a name-ordered sweep would have deleted is gone, so this case cannot tell the two orders apart")
	}
	t.Logf("the control: a sweep ordering by name would have deleted %d entries this one left alone", wrongly)

	f.assertProtected()
}

func withEmptyEnvironment(t *testing.T) {
	t.Helper()
	was := os.Environ()
	os.Clearenv()
	t.Cleanup(func() {
		os.Clearenv()
		for _, entry := range was {
			name, value, _ := strings.Cut(entry, "=")
			if err := os.Setenv(name, value); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestAnEntryIsAsFreshAsTheNewestFileAnywhereInIt(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 4)
	ancient := f.clock.at.Add(-30 * 24 * time.Hour)
	tree := filepath.Join(f.roots[0].Path, "go-build999999999")
	inside := filepath.Join(tree, "b1")
	mkdirFixture(t, inside)
	writeAged(t, filepath.Join(inside, "out"), f.clock.at.Add(-time.Minute))
	for _, dir := range []string{inside, tree} {
		if err := os.Chtimes(dir, ancient, ancient); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range f.entries {
		if !entry.at.After(ancient) {
			t.Fatalf("the fixture holds an entry %s as old as the trap, so the case proves nothing", entry.path)
		}
	}

	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	if !f.exists(tree) {
		t.Errorf("the trimmer deleted %s, whose own time is %s but which holds a file written a minute ago: an entry is as fresh as the newest file anywhere in it", tree, ancient)
	}
	if out.deletions != len(f.entries) {
		t.Errorf("the sweep deleted %d entries, want the %d eligible ones: %s", out.deletions, len(f.entries), out.reason)
	}
	f.assertProtected()
}

func TestOnlyANameGoGivesABuildTreeIsAnEntryOfTMPDIR(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	tmp := f.roots[0]
	if tmp.Entry != GoBuildTrees {
		t.Fatalf("the first reclaimable root is %+v, want $TMPDIR", tmp)
	}
	built := f.addTree(filepath.Join(tmp.Path, "go-build123"), tmp.Entry)
	month := f.clock.at.Add(-30 * 24 * time.Hour)
	var own []string
	for _, name := range []string{"go-build-repro", "go-builder", "go-build"} {
		path := filepath.Join(tmp.Path, name)
		agedUnder(t, tmp.Path, filepath.Join(path, "work", "notes.md"), month)
		own = append(own, path)
	}
	logFile := filepath.Join(tmp.Path, "go-build.log")
	writeAged(t, logFile, month)
	own = append(own, logFile)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())

	out := f.trimmer().sweep(context.Background(), *trimSettings(), steady(90)(0))

	if f.exists(built.path) {
		t.Errorf("the sweep left %s, Go's own build tree two hours old, so the case shows nothing: %s", built.path, out.reason)
	}
	for _, path := range own {
		if !f.exists(path) {
			t.Errorf("the sweep deleted %s, a role's own name that only begins go-build", path)
		}
		if said := f.logged(filepath.Base(path) + `"`); said != 0 {
			t.Errorf("the sweep wrote %d lines naming %s, want none: it is no entry of $TMPDIR at all; it wrote %q", said, path, f.linesWritten())
		}
	}
	if out.deletions != 1 {
		t.Errorf("the sweep deleted %d entries, want the one build tree: %s", out.deletions, out.reason)
	}
	f.assertProtected()
}

func TestTheUsedPathSetIsAskedAgainAfterAPreDeleteReReadThatTookItPastASecond(t *testing.T) {
	t.Parallel()
	sweep := func(t *testing.T, appears bool) (survived bool, deletions, entries int) {
		f := newTrimFixture(t, 4)
		order := f.oldestFirst()
		late := -1
		for at := len(order) - 1; at >= 0; at-- {
			if info, err := os.Lstat(order[at].path); err == nil && info.IsDir() {
				late = at
				break
			}
		}
		if late <= 0 {
			t.Fatal("the fixture holds no late directory entry for the process to take hold of")
		}
		entry, before := order[late], order[:late]
		reads := 0
		f.clock.setHook(func(clock *fakeClock) {
			if reads == 0 && (!f.exists(entry.path) || slices.ContainsFunc(before, func(e *fixtureEntry) bool { return f.exists(e.path) })) {
				return
			}
			reads++
			if reads != 3 {
				return
			}
			if appears {
				placeProcess(t, f.proc, 4343, filepath.Join(entry.path, "b1"))
			}
			clock.advance(volumeUsedPathsMaxAge + time.Millisecond)
		})
		f.useVolume(steady(90))
		f.setSettings(trimSettings())

		out := f.trimmer().sweep(context.Background(), *trimSettings(), steady(90)(0))
		if reads < 3 {
			t.Fatalf("the case never reached the entry's re-read, having seen %d readings of the clock there: %s", reads, out.reason)
		}
		return f.exists(entry.path), out.deletions, len(f.entries)
	}

	survived, deletions, entries := sweep(t, true)
	if !survived {
		t.Error("the sweep deleted the entry a process took hold of during its re-read, more than a second after the set was read: the removal acted on a stale set")
	}
	if deletions != entries-1 {
		t.Errorf("the sweep deleted %d entries, want the %d that nothing holds", deletions, entries-1)
	}
	t.Run("the control, with no process appearing", func(t *testing.T) {
		survived, deletions, entries := sweep(t, false)
		if survived || deletions != entries {
			t.Errorf("the control sweep left the entry %t and deleted %d of %d entries, want every one deleted", survived, deletions, entries)
		}
	})
}

func TestTheGoCacheRuleReachesOnlyTheSuffixedNamesInsideAShard(t *testing.T) {
	t.Parallel()
	const perRoot = 40
	f := newTrimFixture(t, perRoot)
	root := f.roots[1]
	if root.Entry != GoCacheEntries {
		t.Fatalf("the second reclaimable root is %+v, want the Go build cache", root)
	}
	nonEntries := []string{
		filepath.Join(root.Path, "trim.txt"),
		filepath.Join(root.Path, "README"),
		filepath.Join(root.Path, "00", "0123456789abcdef0123456789abcdef"),
	}
	for _, path := range nonEntries {
		if !f.exists(path) {
			t.Fatalf("the fixture is missing %s, which the rule must pass over", path)
		}
	}
	if len(nonEntries) != 3 {
		t.Fatalf("the case counted %d names the rule must not reach, want 3", len(nonEntries))
	}
	directories := 0
	for _, entry := range f.entries {
		if entry.rule != GoCacheEntries {
			continue
		}
		if info, err := os.Lstat(entry.path); err == nil && info.IsDir() {
			directories++
		}
	}
	if directories == 0 {
		t.Fatal("the fixture holds no directory-form cache entry, so the case cannot show one removed whole")
	}

	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	if out.deletions != len(f.entries) {
		t.Errorf("the sweep deleted %d entries, want every one of the %d the fixture made: %s", out.deletions, len(f.entries), out.reason)
	}
	for _, path := range nonEntries {
		if !f.exists(path) {
			t.Errorf("%s is gone, want a name that is not in a shard or does not end -a or -d to be no entry at all", path)
		}
	}
	for _, entry := range f.entries {
		if entry.rule == GoCacheEntries && f.exists(entry.path) {
			t.Errorf("the cache entry %s is still there, want every shard name ending -a or -d deleted, the directory form whole", entry.path)
		}
	}
	f.assertProtected()
}

func TestAGoCacheEntryInsideGosMtimeHourSurvivesAndAnOlderOneIsDeleted(t *testing.T) {
	t.Parallel()
	const (
		minAge = 15 * time.Minute
		recent = 30 * time.Minute
		almost = minAge + 59*time.Minute
		stale  = minAge + time.Hour + time.Second
	)
	f := newTrimFixture(t, 4)
	cache := f.roots[1]
	if cache.Entry != GoCacheEntries {
		t.Fatalf("the second reclaimable root is %+v, want the Go build cache", cache)
	}
	shard := filepath.Join(cache.Path, "7f")
	mkdirFixture(t, shard)
	retime := func(entry *fixtureEntry, at time.Time) {
		t.Helper()
		for _, path := range []string{filepath.Join(entry.path, "b1", "out"), filepath.Join(entry.path, "b1"), entry.path} {
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
		}
		entry.at = at
	}
	retime(f.addTree(filepath.Join(shard, strings.Repeat("c", 32)+"-d"), GoCacheEntries), f.clock.at.Add(-recent))
	edge := f.addTree(filepath.Join(shard, strings.Repeat("e", 32)+"-d"), GoCacheEntries)
	retime(edge, f.clock.at.Add(-almost))
	retime(f.addTree(filepath.Join(shard, strings.Repeat("d", 32)+"-d"), GoCacheEntries), f.clock.at.Add(-stale))
	other := f.roots[3]
	if other.Entry != ImmediateChildren {
		t.Fatalf("the fourth reclaimable root is %+v, want bun's install cache, whose entries are its immediate children", other)
	}
	elsewhere := f.addTree(filepath.Join(other.Path, "tool-thirty-minutes-old"), other.Entry)
	retime(elsewhere, f.clock.at.Add(-recent))

	var inside, past []*fixtureEntry
	for _, entry := range f.entries {
		if entry.rule != GoCacheEntries {
			continue
		}
		switch age := f.clock.at.Sub(entry.at); {
		case age > minAge && age < time.Hour:
			inside = append(inside, entry)
		case age >= stale:
			past = append(past, entry)
		}
	}
	if len(inside) == 0 || len(past) == 0 {
		t.Fatalf("the fixture holds %d Go cache entries inside Go's hour and %d past it, want both: the case would read a behaviour nothing staged", len(inside), len(past))
	}
	for _, entry := range slices.Concat(inside, past, []*fixtureEntry{elsewhere, edge}) {
		if !f.exists(entry.path) {
			t.Fatalf("%s is not on the volume before the sweep, so the case shows nothing about it", entry.path)
		}
	}

	set := trimSettings()
	set.MinAgeMinutes = int(minAge / time.Minute)
	f.useVolume(steady(90))
	f.setSettings(set)
	tr := f.trimmer()

	out := tr.sweep(context.Background(), *set, steady(90)(0))

	if out.deletions == 0 {
		t.Fatalf("the sweep deleted nothing at all, so no half of the case was reached: %s", out.reason)
	}
	for _, entry := range inside {
		if !f.exists(entry.path) {
			t.Errorf("the sweep deleted the Go cache entry %s, which read %s old under a %s minimum age: Go moves a cache entry's mtime on use at most once an hour, so a build may have been reading it a minute ago",
				entry.path, f.clock.at.Sub(entry.at).Round(time.Minute), minAge)
		}
	}
	if !f.exists(edge.path) {
		t.Errorf("the sweep deleted the Go cache entry %s, which read %s old under a %s minimum age: that is a minute inside Go's hour, and Go moves an entry's mtime on use at most once an hour, so an entry a build marked used a minute before this sweep reads exactly that old",
			edge.path, f.clock.at.Sub(edge.at).Round(time.Minute), minAge)
	}
	for _, entry := range past {
		if f.exists(entry.path) {
			t.Errorf("the control %s is still there, and it read %s old, past the minimum age and Go's hour together: the slack is one hour and not an hour and a little",
				entry.path, f.clock.at.Sub(entry.at).Round(time.Second))
		}
	}
	if f.exists(elsewhere.path) {
		t.Errorf("the sweep left %s, an entry of %s that read %s old under a %s minimum age: Go's hour is the Go build cache's allowance and that rule's alone, since no other tool on this volume moves an entry's modification time on use",
			elsewhere.path, other.Path, f.clock.at.Sub(elsewhere.at).Round(time.Minute), minAge)
	}
	f.assertProtected()
}

func TestARootThatIsAbsentOrIsNotADirectoryIsSkippedAndReported(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 4)
	absent := f.roots[0]
	notADirectory := f.roots[3]
	if err := os.RemoveAll(absent.Path); err != nil {
		t.Fatal(err)
	}
	for _, entry := range slices.Clone(f.entries) {
		if strings.HasPrefix(entry.path, absent.Path+"/") {
			f.entries = slices.DeleteFunc(f.entries, func(other *fixtureEntry) bool { return other == entry })
		}
	}
	if err := os.RemoveAll(notADirectory.Path); err != nil {
		t.Fatal(err)
	}
	writeAged(t, notADirectory.Path, f.clock.at.Add(-time.Hour))
	for _, entry := range slices.Clone(f.entries) {
		if strings.HasPrefix(entry.path, notADirectory.Path+"/") {
			f.entries = slices.DeleteFunc(f.entries, func(other *fixtureEntry) bool { return other == entry })
		}
	}
	if len(f.entries) == 0 {
		t.Fatal("the case took away every entry, so a sweep of nothing would pass it")
	}

	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	if out.deletions != len(f.entries) {
		t.Errorf("the sweep deleted %d entries, want the %d of the two roots that are there: %s", out.deletions, len(f.entries), out.reason)
	}
	if f.logged(absent.Path) == 0 {
		t.Errorf("the absent root %s was not reported; the trimmer wrote %q", absent.Path, f.linesWritten())
	}
	if f.logged(notADirectory.Path) == 0 {
		t.Errorf("the root that is a regular file, %s, was not reported; the trimmer wrote %q", notADirectory.Path, f.linesWritten())
	}
	if !f.exists(notADirectory.Path) {
		t.Errorf("%s is gone: a root that is not a directory is skipped, never deleted", notADirectory.Path)
	}
	f.assertPrefixed()
}

func TestAnEntryLargerThanWhatIsLeftToFreeIsStillDeleted(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 3)
	oldest := f.oldestFirst()[0]
	oldest.bytes = percentBytes(10)
	f.useVolume(f.modelled(72))
	f.setSettings(trimSettings())

	tr := f.trimmer()
	out := tr.sweep(context.Background(), *trimSettings(), f.modelled(72)(0))

	if f.exists(oldest.path) {
		t.Errorf("the oldest entry %s is still there: it is larger than the %d points the sweep had left to free, which is no reason to keep it", oldest.path, 2)
	}
	if out.freed <= 0 {
		t.Errorf("the sweep freed %d B, want the bytes of the entry it deleted", out.freed)
	}
}

func TestTheSweepReadsItsProgressFromTheVolumeAndNotFromTheBytesItUnlinked(t *testing.T) {
	t.Parallel()
	const entries = 1200
	f := newTrimFixture(t, 0)
	root := f.roots[1]
	links := filepath.Join(f.root, "workspaces", "cybermonklabs", "legion", "infra-2009", "node_modules")
	mkdirFixture(t, links)
	for at := range entries {
		shard := filepath.Join(root.Path, fmt.Sprintf("%02x", at%16))
		mkdirFixture(t, shard)
		entry := f.addFile(filepath.Join(shard, fmt.Sprintf("%032x-a", at)), root.Entry)
		entry.bytes = 0
		if err := os.Link(entry.path, filepath.Join(links, fmt.Sprintf("file-%09d", at))); err != nil {
			t.Fatal(err)
		}
	}
	f.useVolume(f.modelled(90))
	f.setSettings(trimSettings())

	tr := f.trimmer()
	out := tr.sweep(context.Background(), *trimSettings(), f.modelled(90)(0))

	const (
		readEvery     = 100
		stallReadings = 3
	)
	if want := stallReadings * readEvery; out.deletions != want {
		t.Errorf("the sweep deleted %d entries, want %d: %d readings in a row with no decrease, %d deletions apart (%s)",
			out.deletions, want, stallReadings, readEvery, out.reason)
	}
	if !strings.Contains(out.reason, "no decrease") {
		t.Errorf("the sweep stopped because %q, want the three readings showing no decrease", out.reason)
	}
	if out.freed != 0 {
		t.Errorf("the sweep reported %d B freed, want none: every byte it unlinked is still held by the link in the workspace", out.freed)
	}
	left := entries - len(f.gone())
	if left < entries*3/4 {
		t.Errorf("%d of %d entries are left, want the sweep to leave the cache almost whole once it saw the volume was not moving", left, entries)
	}
	var unlinkable int64
	for _, entry := range f.entries {
		if info, err := os.Lstat(entry.path); err == nil {
			unlinkable += info.Size()
		}
	}
	if needed := int64(percentBytes(20)); unlinkable >= needed {
		t.Fatalf("the entries hold %d B against the %d B the sweep needs, so a trimmer counting unlinked bytes would have stopped on its own and this control proves nothing", unlinkable, needed)
	}
	t.Logf("the control: a trimmer counting unlinked bytes would have deleted all %d entries, whose %d B are a twenty-point sweep's %d B short, and freed nothing",
		entries, unlinkable, percentBytes(20))
}

func TestAReadingAByteUnderTheOneBeforeItIsADecrease(t *testing.T) {
	t.Parallel()
	const entries = 400
	f := newTrimFixture(t, 0)
	root := f.roots[1]
	for at := range entries {
		shard := filepath.Join(root.Path, fmt.Sprintf("%02x", at%16))
		mkdirFixture(t, shard)
		f.addFile(filepath.Join(shard, fmt.Sprintf("%032x-a", at)), root.Entry)
	}
	first := usageAt(90)
	f.useVolume(func(call int) volumeUsage {
		used := first.UsedBytes - uint64(call)
		return volumeUsage{UsedBytes: used, AvailableBytes: fixtureVolumeBytes - used}
	})
	f.setSettings(trimSettings())

	out := f.trimmer().sweep(context.Background(), *trimSettings(), first)

	if out.deletions != entries || strings.Contains(out.reason, "no decrease") {
		t.Errorf("the sweep deleted %d of %d entries and stopped because %q, want every one deleted: each reading was a byte under the one before it, which is a decrease",
			out.deletions, entries, out.reason)
	}
	if reads := f.readCount(); reads != entries/100 {
		t.Errorf("the sweep read the volume %d times, want %d: one after each hundred deletions", reads, entries/100)
	}
}

func TestTheSweepSkipsAnEntryALiveProcessIsUsing(t *testing.T) {
	t.Parallel()
	sources := []struct {
		name  string
		place func(process *fixtureProcess, path string)
	}{
		{"an open file descriptor", func(p *fixtureProcess, path string) { p.fds = []string{path} }},
		{"the working directory", func(p *fixtureProcess, path string) { p.cwd = path }},
		{"the executable", func(p *fixtureProcess, path string) { p.exe = path }},
		{"the root", func(p *fixtureProcess, path string) { p.root = path }},
		{"a mapped file", func(p *fixtureProcess, path string) { p.maps = []string{path} }},
		{"a thread's working directory", func(p *fixtureProcess, path string) { p.threads = map[int]string{p.pid + 1: path} }},
	}
	for _, source := range sources {
		for _, held := range []string{"the entry itself", "a path under the entry"} {
			t.Run(source.name+", "+held, func(t *testing.T) {
				f := newTrimFixture(t, 3)
				entry := f.oldestDirectory()
				path := entry.path
				if held == "a path under the entry" {
					path = filepath.Join(entry.path, "b1", "out")
				}
				process := fixtureProcess{pid: 4101}
				source.place(&process, path)
				f.proc, _ = writeProcFixture(t, process)
				f.useVolume(steady(90))
				f.setSettings(trimSettings())

				tr := f.trimmer()
				out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

				if !f.exists(entry.path) {
					t.Errorf("the sweep deleted %s, which a process holds through %s", entry.path, source.name)
				}
				if want := len(f.entries) - 1; out.deletions != want {
					t.Errorf("the sweep deleted %d entries, want the %d that no process holds: %s", out.deletions, want, out.reason)
				}
				f.assertProtected()
			})
		}
	}
}

func (f *trimFixture) oldestDirectory() *fixtureEntry {
	f.t.Helper()
	for _, entry := range f.oldestFirst() {
		if info, err := os.Lstat(entry.path); err == nil && info.IsDir() {
			return entry
		}
	}
	f.t.Fatal("the fixture holds no entry that is a directory")
	return nil
}

func placeProcess(t *testing.T, proc string, pid int, cwd string) int {
	t.Helper()
	return writeFakeProcess(t, proc, fixtureProcess{pid: pid, cwd: cwd})
}

func placeRefusedProcess(t *testing.T, proc string, pid int, cwd string) int {
	t.Helper()
	return writeFakeProcess(t, proc, fixtureProcess{pid: pid, cwd: cwd, fdIsFile: true})
}

func TestAProcessThatStartsAfterTheSweepBeganStillProtectsItsEntry(t *testing.T) {
	t.Parallel()
	const (
		pastASecond   = time.Second + time.Millisecond
		insideASecond = time.Second - time.Millisecond
	)
	sweep := func(t *testing.T, appears bool, gone time.Duration) (survived bool, deletions int, entries int) {
		f := newTrimFixture(t, 4)
		order := f.oldestFirst()
		first := order[0]
		var last *fixtureEntry
		for at := len(order) - 1; at >= 0; at-- {
			if info, err := os.Lstat(order[at].path); err == nil && info.IsDir() {
				last = order[at]
				break
			}
		}
		if last == nil || last == first {
			t.Fatal("the fixture holds no late directory entry for the process to take hold of")
		}
		placed := false
		f.clock.setHook(func(clock *fakeClock) {
			if placed || f.exists(first.path) {
				return
			}
			placed = true
			if appears {
				placeProcess(t, f.proc, 4242, filepath.Join(last.path, "b1"))
			}
			clock.advance(gone)
		})
		f.useVolume(steady(90))
		f.setSettings(trimSettings())

		tr := f.trimmer()
		out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))
		if !placed {
			t.Fatal("the case never reached the moment it stages: the sweep deleted nothing at all")
		}
		return f.exists(last.path), out.deletions, len(f.entries)
	}

	survived, deletions, entries := sweep(t, true, pastASecond)
	if !survived {
		t.Error("the sweep deleted the entry a process took hold of after the sweep began, want the used-path set read again at least once a second")
	}
	if deletions != entries-1 {
		t.Errorf("the sweep deleted %d entries, want the %d that nothing holds", deletions, entries-1)
	}
	t.Run("the control, with no process appearing", func(t *testing.T) {
		survived, deletions, entries := sweep(t, false, pastASecond)
		if survived {
			t.Error("the entry survived a sweep with no process holding it, so the case above shows nothing")
		}
		if deletions != entries {
			t.Errorf("the control sweep deleted %d of %d entries, want every one", deletions, entries)
		}
	})
	t.Run("a process that appears with less than a second of the sweep's clock gone", func(t *testing.T) {
		survived, deletions, entries := sweep(t, true, insideASecond)
		if survived {
			t.Error("the sweep kept the entry a process took hold of with less than a second of its clock gone, want the used-path set read again no sooner than a second: a pass over /proc at every entry is the cost the design measured and refused")
		}
		if deletions != entries {
			t.Errorf("the sweep deleted %d of %d entries, want every one: no reading of the set it deletes by holds them", deletions, entries)
		}
	})
	t.Run("a process that appears with exactly a second of the sweep's clock gone", func(t *testing.T) {
		survived, deletions, entries := sweep(t, true, time.Second)
		if !survived {
			t.Error("the sweep deleted the entry a process took hold of with exactly a second of its clock gone, want the used-path set read again once it is a second old")
		}
		if deletions != entries-1 {
			t.Errorf("the sweep deleted %d entries, want the %d that nothing holds", deletions, entries-1)
		}
	})
}

func TestAnEntryWhoseTimeMovedBetweenTheScanAndTheDeleteIsSkipped(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"a directory entry", "a single file entry"} {
		for _, written := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, written again %t", kind, written), func(t *testing.T) {
				f := newTrimFixture(t, 4)
				order := f.oldestFirst()
				first := order[0]
				var moved *fixtureEntry
				for at := len(order) - 1; at >= 0; at-- {
					info, err := os.Lstat(order[at].path)
					if err != nil {
						t.Fatal(err)
					}
					if info.IsDir() == (kind == "a directory entry") && order[at] != first {
						moved = order[at]
						break
					}
				}
				if moved == nil {
					t.Fatalf("the fixture holds no late entry of the kind %q", kind)
				}
				touched := false
				f.clock.setHook(func(_ *fakeClock) {
					if touched || f.exists(first.path) {
						return
					}
					touched = true
					if !written {
						return
					}
					path := moved.path
					if kind == "a directory entry" {
						path = filepath.Join(moved.path, "b1", "out")
					}
					fresh := f.clock.at
					if err := os.Chtimes(path, fresh, fresh); err != nil {
						t.Error(err)
					}
				})
				f.useVolume(steady(90))
				f.setSettings(trimSettings())

				tr := f.trimmer()
				out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))
				if !touched {
					t.Fatal("the case never reached the moment it stages: the sweep deleted nothing at all")
				}
				switch {
				case written && !f.exists(moved.path):
					t.Errorf("the sweep deleted %s although its time moved between the listing and the delete", moved.path)
				case written && out.deletions != len(f.entries)-1:
					t.Errorf("the sweep deleted %d entries, want the %d whose time had not moved", out.deletions, len(f.entries)-1)
				case !written && f.exists(moved.path):
					t.Errorf("the control left %s alone although nothing wrote in it, so the case shows nothing", moved.path)
				}
			})
		}
	}
}

func TestAnEntryWrittenASecondAfterTheTimeItsListingReadIsSkipped(t *testing.T) {
	t.Parallel()
	for _, kind := range []struct {
		name    string
		dir     bool
		written string
	}{
		{"a file in a directory entry", true, filepath.Join("b1", "out")},
		{"a directory entry's own time", true, ""},
		{"a single file entry", false, ""},
	} {
		t.Run(kind.name, func(t *testing.T) {
			f := newTrimFixture(t, 4)
			order := f.oldestFirst()
			first := order[0]
			var moved *fixtureEntry
			for at := len(order) - 1; at >= 0; at-- {
				info, err := os.Lstat(order[at].path)
				if err != nil {
					t.Fatal(err)
				}
				if info.IsDir() == kind.dir && order[at] != first {
					moved = order[at]
					break
				}
			}
			if moved == nil {
				t.Fatalf("the fixture holds no late entry of the kind %q", kind.name)
			}
			path := filepath.Join(moved.path, kind.written)
			info, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			later := info.ModTime().Add(time.Second)
			touched := false
			f.clock.setHook(func(_ *fakeClock) {
				if touched || f.exists(first.path) {
					return
				}
				touched = true
				if err := os.Chtimes(path, later, later); err != nil {
					t.Error(err)
				}
				switch info, err := os.Lstat(path); {
				case err != nil:
					t.Error(err)
				case !info.ModTime().Equal(later):
					t.Errorf("%s reads as written at %s, want the %s the case wrote", path, info.ModTime(), later)
				}
			})
			f.useVolume(steady(90))
			f.setSettings(trimSettings())

			out := f.trimmer().sweep(context.Background(), *trimSettings(), steady(90)(0))
			if !touched {
				t.Fatal("the case never reached the moment it stages: the sweep deleted nothing at all")
			}
			if !f.exists(moved.path) {
				t.Errorf("the sweep deleted %s, written a second after the time its listing read: something wrote in it between the listing and the delete", moved.path)
			}
			if out.deletions != len(f.entries)-1 {
				t.Errorf("the sweep deleted %d entries, want the %d whose time had not moved: %s", out.deletions, len(f.entries)-1, out.reason)
			}
		})
	}
}

func TestTheSweepDeletesThroughTheDirectoriesItListedAndNotThroughLinksPutInTheirPlace(t *testing.T) {
	t.Parallel()
	const perRoot = 12
	f := newTrimFixture(t, perRoot)
	bait := t.TempDir()
	const baitHeld = "another role's agent-secrets token"
	home := f.roots[2]
	cache := f.roots[1]

	order := f.oldestFirst()
	first := order[0]
	shard := ""
	for at := len(order) - 1; at >= 0 && shard == ""; at-- {
		if strings.HasPrefix(order[at].path, cache.Path+"/") {
			shard = filepath.Dir(order[at].path)
		}
	}
	if shard == "" {
		t.Fatal("the fixture holds no entry of the Go build cache, so the shard swap would stage nothing")
	}

	var baited, listed []string
	for _, entry := range f.entries {
		var moved string
		switch {
		case entry == first:
			continue
		case filepath.Dir(entry.path) == home.Path:
			moved = home.Path + ".real"
		case filepath.Dir(entry.path) == shard:
			moved = shard + ".real"
		default:
			continue
		}
		name := filepath.Base(entry.path)
		token := filepath.Join(bait, name, "TOKEN")
		mkdirFixture(t, filepath.Dir(token))
		if err := os.WriteFile(token, []byte(baitHeld), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, aged := range []string{token, filepath.Dir(token)} {
			if err := os.Chtimes(aged, entry.at, entry.at); err != nil {
				t.Fatal(err)
			}
		}
		baited = append(baited, token)
		listed = append(listed, filepath.Join(moved, name))
	}
	if len(baited) == 0 {
		t.Fatal("the case staged no bait, so a sweep that deleted nothing at all would pass it")
	}
	if len(listed) == 0 {
		t.Fatal("the case staged no entry under the swapped directories, so it could not tell the two apart")
	}

	swapped := false
	f.clock.setHook(func(_ *fakeClock) {
		if swapped || f.exists(first.path) {
			return
		}
		swapped = true
		for _, place := range []string{home.Path, shard} {
			if err := os.Rename(place, place+".real"); err != nil {
				t.Error(err)
				return
			}
			if err := os.Symlink(bait, place); err != nil {
				t.Error(err)
				return
			}
		}
	})
	f.useVolume(steady(90))
	f.setSettings(trimSettings())

	tr := f.trimmer()
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))
	if !swapped {
		t.Fatal("the case never reached the moment it stages: the sweep deleted nothing at all")
	}

	for _, token := range baited {
		switch content, err := os.ReadFile(token); {
		case err != nil:
			t.Errorf("the bait %s: %v; the sweep deleted outside every reclaimable root, through a link a role put where a directory it had listed stood", token, err)
		case string(content) != baitHeld:
			t.Errorf("the bait %s holds %q, want %q", token, content, baitHeld)
		}
	}
	for _, entry := range listed {
		if f.exists(entry) {
			t.Errorf("%s is still there: the sweep must delete the entries it listed, through the handle it opened on the directory it read them from", entry)
		}
	}
	for _, kept := range []string{playwrightRegistryDir, claudeCodeCacheDir} {
		if !f.exists(filepath.Join(home.Path+".real", kept)) {
			t.Errorf("%s of the renamed cache home is gone, want a root's exceptions left alone whatever a role did to the root's name", kept)
		}
	}
	if out.deletions != len(f.entries) {
		t.Errorf("the sweep deleted %d entries, want the %d it listed: %s", out.deletions, len(f.entries), out.reason)
	}
}

func TestARefusedProcReadStopsTheSweepAndNamesTheProcess(t *testing.T) {
	t.Parallel()
	t.Run("on the first read of the sweep", func(t *testing.T) {
		f := newTrimFixture(t, 3)
		refused := strconv.Itoa(placeRefusedProcess(t, f.proc, 5101, filepath.Join(f.root, "scratch")))
		f.useVolume(steady(90))
		f.setSettings(trimSettings())

		tr := f.trimmer()
		out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

		if out.deletions != 0 || len(f.gone()) != 0 {
			t.Errorf("the sweep deleted %d entries after a refused first read of /proc, want none", out.deletions)
		}
		if len(tr.refusedReads) != 1 || !strings.Contains(tr.refusedReads[0], refused) {
			t.Errorf("the sweep handed the trimmer the refusals %v, want exactly the process %s this case made unreadable", tr.refusedReads, refused)
		}
		if !strings.Contains(out.reason, "refused") {
			t.Errorf("the sweep stopped because %q, want the refusal named", out.reason)
		}
		if !out.report {
			t.Error("the sweep that deleted nothing on a refused /proc asks for no report, want one: the volume is still above the low mark and nobody else can tell the operator")
		}
	})

	t.Run("while the sweep runs", func(t *testing.T) {
		f := newTrimFixture(t, 6)
		first := f.oldestFirst()[0]
		placed := false
		var refused string
		f.clock.setHook(func(clock *fakeClock) {
			if placed || f.exists(first.path) {
				return
			}
			placed = true
			refused = strconv.Itoa(placeRefusedProcess(t, f.proc, 5202, filepath.Join(f.root, "scratch")))
			clock.advance(volumeUsedPathsMaxAge + time.Millisecond)
		})
		f.useVolume(steady(90))
		f.setSettings(trimSettings())

		tr := f.trimmer()
		out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

		if !placed {
			t.Fatal("the case never reached the moment it stages")
		}
		if out.deletions == 0 {
			t.Error("the sweep kept nothing of what it had deleted before the refusal, want the deletions to stand")
		}
		if out.deletions >= len(f.entries) {
			t.Errorf("the sweep deleted all %d entries, want it to stop at the first entry boundary after the refusal", out.deletions)
		}
		if len(tr.refusedReads) != 1 || !strings.Contains(tr.refusedReads[0], refused) {
			t.Errorf("the sweep handed the trimmer the refusals %v, want the process %s named", tr.refusedReads, refused)
		}
		if !strings.Contains(out.reason, "refused") {
			t.Errorf("the sweep stopped because %q, want the refusal named", out.reason)
		}
	})
}

func TestARefusedProcReadOfASweepThatSendsNoReportIsCarriedIntoTheNext(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 6)
	first := f.oldestFirst()[0]
	placed := false
	var refused string
	f.clock.setHook(func(clock *fakeClock) {
		if placed || f.exists(first.path) {
			return
		}
		placed = true
		refused = strconv.Itoa(placeRefusedProcess(t, f.proc, 5303, filepath.Join(f.root, "scratch")))
		clock.advance(volumeUsedPathsMaxAge + time.Millisecond)
	})
	f.useVolume(script(90, 60, 90, 80))
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	f.tick("the sweep ended")
	if !placed {
		t.Fatal("the case never reached the moment it stages")
	}
	if f.logged("a /proc read the kernel refused while the sweep ran") != 1 {
		t.Fatalf("the first sweep did not stop on the refused read; the trimmer wrote %q", f.linesWritten())
	}
	if sent := len(f.reports()); sent != 0 {
		t.Fatalf("the sweep that ended under the low mark sent %d reports, want none", sent)
	}

	if err := os.RemoveAll(filepath.Join(f.proc, refused)); err != nil {
		t.Fatal(err)
	}
	f.tick("the sweep ended")
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the report of the second sweep", func() bool { return len(f.reports()) == 1 })
	report := f.reports()[0]
	if len(report.RefusedReads) != 1 || !strings.Contains(report.RefusedReads[0], refused) {
		t.Errorf("the report names the refused reads %v, want the process %s the earlier sweep could not read", report.RefusedReads, refused)
	}
	if strings.Contains(report.StopReason, "refused") {
		t.Errorf("the second sweep stopped because %q, want it to have read /proc in full", report.StopReason)
	}
	if err := report.Validate(); err != nil {
		t.Errorf("the daemon would refuse this report: %v", err)
	}
}

func TestTheTrimmerCarriesTwentyFiveRefusedReadsAndCountsTheTwentySixth(t *testing.T) {
	t.Parallel()
	const most = 25
	tr := newTrimFixture(t, 0).trimmer()
	refusals := make([]string, most+1)
	for at := range refusals {
		refusals[at] = fmt.Sprintf("process %d: fd: permission denied", 7000+at)
	}

	tr.carryRefused(refusals[:most])
	if len(tr.refusedReads) != most || tr.refusedDropped != 0 {
		t.Errorf("the trimmer holds %d refused reads and counts %d more after %d were carried, want all %d held and none counted", len(tr.refusedReads), tr.refusedDropped, most, most)
	}
	tr.carryRefused(refusals[most:])
	if len(tr.refusedReads) != most || tr.refusedDropped != 1 {
		t.Errorf("the trimmer holds %d refused reads and counts %d more after %d were carried, want %d held and the last counted", len(tr.refusedReads), tr.refusedDropped, most+1, most)
	}
	if !slices.Equal(tr.refusedReads, refusals[:most]) {
		t.Errorf("the trimmer holds %q, want the first %d it was carried", tr.refusedReads, most)
	}
}

func startHandleHelper(t *testing.T, path string) int {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "holding")
	child := exec.Command(self, reentry(t, "TestVolumeTrimHandleHelper")...)
	child.Env = append(os.Environ(), volumeTrimHandleEnv+"="+path+"\n"+marker)
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_, _ = child.Process.Wait()
		_ = stdin.Close()
	})
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the helper to hold "+path+" open", func() bool {
		_, err := os.Lstat(marker)
		return err == nil
	})
	return child.Process.Pid
}

func linkProcFixture(t *testing.T, pids ...int) string {
	t.Helper()
	root := t.TempDir()
	for _, pid := range pids {
		linkProcEntry(t, root, pid)
	}
	return root
}

func linkProcEntry(t *testing.T, root string, pid int) {
	t.Helper()
	if err := os.Symlink(filepath.Join("/proc", strconv.Itoa(pid)), filepath.Join(root, strconv.Itoa(pid))); err != nil {
		t.Fatal(err)
	}
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestVolumeTrimHandleHelper(t *testing.T) {
	plan := os.Getenv(volumeTrimHandleEnv)
	if plan == "" {
		return
	}
	path, marker, _ := strings.Cut(plan, "\n")
	handle, err := os.Open(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "volume-trim handle:", err)
		os.Exit(2)
	}
	if err := unix.Flock(int(handle.Fd()), unix.LOCK_EX); err != nil {
		fmt.Fprintln(os.Stderr, "volume-trim handle:", err)
		os.Exit(2)
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "volume-trim handle:", err)
		os.Exit(2)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	runtime.KeepAlive(handle)
	exitHelper(t)
}

func TestTheSweepSkipsEveryEntryOfARootAProcessHoldsOpen(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 3)
	locked := f.roots[3]
	holder := startHandleHelper(t, locked.Path)
	f.proc = linkProcFixture(t, os.Getpid(), holder)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())

	tr := f.trimmer()
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	kept, swept := 0, 0
	for _, entry := range f.entries {
		under := strings.HasPrefix(entry.path, locked.Path+"/")
		switch {
		case under && !f.exists(entry.path):
			t.Errorf("the sweep deleted %s, under the root %s another process holds open", entry.path, locked.Path)
		case under:
			kept++
		case f.exists(entry.path):
			t.Errorf("the sweep left %s, which nothing holds", entry.path)
		default:
			swept++
		}
	}
	if kept == 0 || swept == 0 {
		t.Fatalf("the case kept %d entries and swept %d, want both: it can tell nothing apart otherwise", kept, swept)
	}
	if out.deletions != swept {
		t.Errorf("the sweep counted %d deletions against the %d entries that are gone", out.deletions, swept)
	}
	if f.logged(locked.Path) == 0 {
		t.Errorf("the locked root %s was not reported; the trimmer wrote %q", locked.Path, f.linesWritten())
	}
	f.assertProtected()
}

func TestTheSweepSkipsARootAProcessTakesOpenWhileItRuns(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 6)
	locked := f.roots[3]
	f.proc = linkProcFixture(t, os.Getpid())
	oldest := f.oldestFirst()[0]
	var held []string
	taken := false
	f.clock.setHook(func(clock *fakeClock) {
		if taken || f.exists(oldest.path) {
			return
		}
		taken = true
		linkProcEntry(t, f.proc, startHandleHelper(t, locked.Path))
		for _, entry := range f.entries {
			if strings.HasPrefix(entry.path, locked.Path+"/") && f.exists(entry.path) {
				held = append(held, entry.path)
			}
		}
		clock.advance(volumeUsedPathsMaxAge + time.Millisecond)
	})
	f.useVolume(steady(90))
	f.setSettings(trimSettings())

	tr := f.trimmer()
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	if !taken {
		t.Fatalf("the case never reached the moment it stages: the sweep deleted nothing, so no lock was taken while it ran (%s)", out.reason)
	}
	kept, swept := 0, 0
	for _, entry := range f.entries {
		under := strings.HasPrefix(entry.path, locked.Path+"/")
		switch {
		case under && !f.exists(entry.path):
			if slices.Contains(held, entry.path) {
				t.Errorf("the sweep deleted %s, which stood under %s when a process took that root open; the trimmer wrote %q",
					entry.path, locked.Path, f.linesWritten())
			}
		case under:
			kept++
		case f.exists(entry.path):
			t.Errorf("the sweep left %s, which nothing holds; the trimmer wrote %q", entry.path, f.linesWritten())
		default:
			swept++
		}
	}
	if kept == 0 || swept == 0 {
		t.Fatalf("the case kept %d entries under %s and swept %d elsewhere, want both: it can tell nothing apart otherwise; the trimmer wrote %q",
			kept, locked.Path, swept, f.linesWritten())
	}
	if out.deletions != len(f.gone()) {
		t.Errorf("the sweep counted %d deletions against the %d entries that are gone", out.deletions, len(f.gone()))
	}
	if said := f.logged(locked.Path); said != 1 {
		t.Errorf("the trimmer wrote %d lines naming %s, want the one line a root that became held is worth: %d entries were skipped under it, and the roles container's log is the only place this work is visible; it wrote %q",
			said, locked.Path, kept, f.linesWritten())
	}
	f.assertProtected()
}

func TestTheSweepLeavesItsOwnProcessOutOfTheUsedPathSet(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 3)
	root := f.roots[3]
	handle, err := os.Open(root.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	if err := unix.Flock(int(handle.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	f.proc = linkProcFixture(t, os.Getpid())
	f.self = os.Getpid()
	f.useVolume(steady(90))
	f.setSettings(trimSettings())

	tr := f.trimmer()
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	if out.deletions != len(f.entries) {
		t.Errorf("the sweep deleted %d of %d entries while this process held its own handle on %s, want every one: %s",
			out.deletions, len(f.entries), root.Path, out.reason)
	}
	f.assertProtected()
}

func TestTheSweepsBudgetRunsFromItsStartWithTheListingIncluded(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 20)
	f.clock.step = time.Minute
	f.useVolume(f.modelled(90))
	f.setSettings(trimSettings())
	splits := filepath.Join(f.root, "workspaces", "age-splits")
	mkdirFixture(t, splits)
	for _, file := range []struct {
		name  string
		age   time.Duration
		bytes int
	}{
		{"fresh", 10 * time.Minute, 100},
		{"hour", 2 * time.Hour, 20},
		{"day", 48 * time.Hour, 3},
	} {
		path, at := filepath.Join(splits, file.name), f.clock.at.Add(-file.age)
		if err := os.WriteFile(path, make([]byte, file.bytes), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}

	tr := f.trimmer()
	out := tr.sweep(context.Background(), *trimSettings(), f.modelled(90)(0))

	if out.deletions != 0 {
		t.Errorf("the sweep deleted %d entries, want none: the budget was spent before the listing ended", out.deletions)
	}
	if !strings.Contains(out.reason, "budget") {
		t.Errorf("the sweep stopped because %q, want the budget named", out.reason)
	}
	if !out.report {
		t.Fatal("a sweep that ended on its budget above the low mark asks for no report, want one")
	}
	report := tr.report(context.Background(), out)
	if len(report.Sizes) == 0 {
		t.Error("the report of a sweep that ended on its budget carries no sizes, want the walk's: the budget bounds the sweep and not the walk")
	}
	if report.SizesAt.IsZero() {
		t.Error("the report carries no time for its sizes, want when they were read")
	}
	at := slices.IndexFunc(report.Sizes, func(size shimwire.LauncherVolumeSize) bool { return size.Path == splits })
	if at < 0 {
		t.Fatalf("the report of a sweep that ended on its budget carries no size of %s: %+v", splits, report.Sizes)
	}
	switch size := report.Sizes[at]; {
	case size.Bytes != 123:
		t.Errorf("the report's size of %s is %d B, want the 123 of the three files in it", splits, size.Bytes)
	case size.BytesOverHour != 23:
		t.Errorf("the report's size of %s carries %d B untouched for more than an hour, want the 23 of the two files written before it: the report of a sweep that ended on its budget carries each size's two age splits", splits, size.BytesOverHour)
	case size.BytesOverDay != 3:
		t.Errorf("the report's size of %s carries %d B untouched for more than a day, want the 3 of the one file written before it: the report of a sweep that ended on its budget carries each size's two age splits", splits, size.BytesOverDay)
	}
	f.assertProtected()
	f.assertNothingHalfRemoved()
}

func (f *trimFixture) assertNothingHalfRemoved() {
	f.t.Helper()
	examined := 0
	for _, entry := range f.entries {
		info, err := os.Lstat(entry.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			f.t.Error(err)
			continue
		}
		examined++
		if !info.IsDir() {
			continue
		}
		if inside := filepath.Join(entry.path, "b1", "out"); !f.exists(inside) {
			f.t.Errorf("%s is on the volume without the %s it was built with: an entry was left half removed", entry.path, inside)
		}
	}
	if examined == 0 {
		f.t.Fatal("no entry is left at all, so this case says nothing about what a half removal would look like")
	}
}

func TestTheThreeEndingsTakeEffectAtTheNextEntryBoundary(t *testing.T) {
	t.Parallel()
	const before = 3

	for _, tc := range []struct {
		name    string
		advance time.Duration
		ends    bool
	}{
		{"the budget, spent at an entry boundary", 5 * time.Minute, true},
		{"the budget, a millisecond of it still to run", 5*time.Minute - time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrimFixture(t, 5)
			f.useVolume(steady(90))
			f.setSettings(trimSettings())
			spent := false
			f.clock.setHook(func(clock *fakeClock) {
				if spent || len(f.gone()) < before {
					return
				}
				spent = true
				clock.advance(tc.advance)
			})

			tr := f.trimmer()
			out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

			if !spent {
				t.Fatal("the case never reached the moment it stages")
			}
			if !tc.ends {
				if out.deletions != len(f.entries) {
					t.Errorf("the sweep deleted %d of the %d entries with %s of its budget still to run, want every one: %s",
						out.deletions, len(f.entries), time.Millisecond, out.reason)
				}
				if strings.Contains(out.reason, "budget") {
					t.Errorf("the sweep stopped because %q with %s of its budget still to run", out.reason, time.Millisecond)
				}
				return
			}
			if out.deletions != before {
				t.Errorf("the sweep deleted %d entries, want the %d it had made when the budget ran out", out.deletions, before)
			}
			if !strings.Contains(out.reason, "budget") {
				t.Errorf("the sweep stopped because %q, want the budget named", out.reason)
			}
			f.assertNothingHalfRemoved()
		})
	}

	t.Run("a stop from the settings", func(t *testing.T) {
		f := newTrimFixture(t, 5)
		f.useVolume(steady(90))
		f.setSettings(trimSettings())
		stopped := false
		f.setOnSettings(func() {
			if stopped || len(f.gone()) < before {
				return
			}
			stopped = true
			f.setSettings(nil)
		})

		tr := f.trimmer()
		out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

		if !stopped {
			t.Fatal("the case never reached the moment it stages")
		}
		if out.deletions != before {
			t.Errorf("the sweep deleted %d entries, want the %d it had made when the settings stopped it", out.deletions, before)
		}
		if !out.settingsStop {
			t.Errorf("the sweep ended with %q, want the ending the interval acts on itself: no report, and the loop ends", out.reason)
		}
		if len(f.gone()) != before {
			t.Errorf("%d entries are gone, want the %d deletions to stand", len(f.gone()), before)
		}
		f.assertNothingHalfRemoved()
	})

	t.Run("the container's stop, which run returns on at once", func(t *testing.T) {
		f := newTrimFixture(t, 5)
		f.useVolume(steady(90))
		f.setSettings(trimSettings())
		tr := f.trimmer()
		next, err := os.Lstat(f.oldestFirst()[before].path)
		if err != nil {
			t.Fatal(err)
		}
		cancel, done := f.start(tr)
		stopped := false
		f.clock.setHook(func(_ *fakeClock) {
			if stopped || len(f.gone()) < before {
				return
			}
			stopped = true
			cancel()
		})

		f.tickUntil("sweeping")
		select {
		case <-done:
		case <-time.After(waitBound(t)):
			t.Fatal("run did not return on the container's stop: it is waiting out the sweep's budget")
		}
		if !stopped {
			t.Fatal("the case never reached the moment it stages")
		}
		if moved := f.clock.moved(); moved >= volumeSweepBudget {
			t.Errorf("the trimmer's clock moved %s before run returned, want less than the %s budget: the stop and not the budget ended it", moved, volumeSweepBudget)
		}
		want := before
		if !next.IsDir() {
			want = before + 1
		}
		if gone := len(f.gone()); gone != want {
			t.Errorf("%d entries are gone, want the %d deletions that stood when the stop was taken (the entry after the third is a directory: %t)", gone, want, next.IsDir())
		}
		if gone := len(f.gone()); gone >= len(f.entries) {
			t.Errorf("every one of the %d entries is gone: the sweep ran to its end rather than stopping", len(f.entries))
		}
		f.assertNothingHalfRemoved()
	})
}

func TestAStopInAnEntrysPreDeleteReReadEndsTheSweepWithTheEntryWhole(t *testing.T) {
	t.Parallel()
	const before = 3
	f := newTrimFixture(t, 0)
	root := f.roots[3]
	for n := range 6 {
		f.addTree(filepath.Join(root.Path, fmt.Sprintf("tool-%02d", n)), root.Entry)
	}
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	asked, stopped := 0, false
	f.setOnSettings(func() {
		if stopped || len(f.gone()) < before {
			return
		}
		if asked++; asked == 2 {
			stopped = true
			f.setSettings(nil)
		}
	})

	out := f.trimmer().sweep(context.Background(), *trimSettings(), steady(90)(0))

	if !stopped {
		t.Fatalf("the case never reached the moment it stages: the sweep asked the settings %d times after its third deletion (%s)", asked, out.reason)
	}
	if out.deletions != before || len(f.gone()) != before {
		t.Errorf("the sweep deleted %d entries and %d are gone, want the %d it had made when the stop reached the next entry's re-read", out.deletions, len(f.gone()), before)
	}
	if next := f.oldestFirst()[before]; !f.exists(next.path) {
		t.Errorf("the sweep deleted %s, the entry whose re-read the stop reached before its removal began", next.path)
	}
	if !out.settingsStop {
		t.Errorf("the sweep ended with %q, want the settings' stop it met in the re-read", out.reason)
	}
	f.assertNothingHalfRemoved()
}

func TestARemovalThatFailsPartWayIsReportedAndLeavesAnOrdinaryEntry(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("the test process is root, which removes a directory it has no write permission on: a removal that fails part way cannot be staged for it")
	}
	f := newTrimFixture(t, 2)
	entry := f.oldestDirectory()
	blocked := filepath.Join(entry.path, "b2")
	mkdirFixture(t, blocked)
	writeAged(t, filepath.Join(blocked, "out"), entry.at)
	for _, path := range []string{blocked, entry.path} {
		if err := os.Chtimes(path, entry.at, entry.at); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(blocked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o755) })
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()

	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))
	if f.logged("failed part way") != 1 {
		t.Errorf("the trimmer reported %d removals that failed part way, want 1; it wrote %q", f.logged("failed part way"), f.linesWritten())
	}
	if !f.exists(entry.path) {
		t.Fatalf("%s is gone, want the part-removed entry left where the removal stopped", entry.path)
	}
	if f.exists(filepath.Join(entry.path, "b1")) {
		t.Errorf("%s still holds b1, so the removal did not get part way and this case proves nothing", entry.path)
	}
	if want := len(f.entries) - 1; out.deletions != want {
		t.Errorf("the sweep deleted %d entries, want the %d it could: the failure is passed over and the sweep goes on", out.deletions, want)
	}

	second := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))
	if second.deletions != 0 || f.logged("failed part way") != 1 {
		t.Errorf("the second sweep deleted %d entries and reported %d failures, want it to pass over an entry whose time the removal moved",
			second.deletions, f.logged("failed part way"))
	}

	if err := os.Chmod(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	aged := f.clock.at.Add(-2 * time.Hour)
	for _, path := range []string{filepath.Join(blocked, "out"), blocked, entry.path} {
		if err := os.Chtimes(path, aged, aged); err != nil {
			t.Fatal(err)
		}
	}
	third := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))
	if third.deletions != 1 || f.exists(entry.path) {
		t.Errorf("the third sweep deleted %d entries and left %s, want the part-removed entry deleted once it had aged past the minimum", third.deletions, entry.path)
	}
}

func TestARemovalThatFailsPartWayIsLoggedWithTheRoleChosenNameQuoted(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("the test process is root, which removes a directory it has no write permission on: a removal that fails part way cannot be staged for it")
	}
	f := newTrimFixture(t, 1)
	root := f.roots[3]
	if root.Entry != ImmediateChildren {
		t.Fatalf("the fourth reclaimable root is %+v, want bun's install cache, whose entries are its immediate children", root)
	}
	entry := f.addTree(filepath.Join(root.Path, "tool\nforged: a line the role wrote"), root.Entry)
	blocked := filepath.Join(entry.path, "b1")
	if err := os.Chmod(blocked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o755) })
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()

	tr.sweep(context.Background(), *trimSettings(), steady(90)(0))
	var failed []string
	for _, line := range f.linesWritten() {
		if strings.Contains(line, "\n") {
			t.Errorf("the trimmer wrote %q, which holds a newline of the name a role chose", line)
		}
		if strings.Contains(line, "failed part way") {
			failed = append(failed, line)
		}
	}
	if len(failed) != 1 {
		t.Fatalf("the trimmer reported %d removals that failed part way, want the one of %q; it wrote %q", len(failed), entry.path, f.linesWritten())
	}
	if want := "removing " + strconv.Quote(entry.path) + " failed part way"; !strings.Contains(failed[0], want) {
		t.Errorf("the trimmer wrote %q, want it to name the entry as %s", failed[0], want)
	}
}

func TestAnAgeThatCannotBeReadIsLoggedWithTheRoleChosenNameQuoted(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("the test process is root, which opens and lists a directory whatever its mode: an age read that fails cannot be staged for it")
	}
	for _, child := range []struct {
		what string
		mode os.FileMode
	}{
		{what: "a child that cannot be opened", mode: 0},
		{what: "a child that cannot be listed", mode: 0o400},
	} {
		t.Run(child.what, func(t *testing.T) {
			f := newTrimFixture(t, 1)
			root := f.roots[3]
			if root.Entry != ImmediateChildren {
				t.Fatalf("the fourth reclaimable root is %+v, want bun's install cache, whose entries are its immediate children", root)
			}
			entry := f.addTree(filepath.Join(root.Path, "tool\nforged: a line the role wrote"), root.Entry)
			blocked := filepath.Join(entry.path, "b1")
			if err := os.Chmod(blocked, child.mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(blocked, 0o755) })
			f.useVolume(steady(90))
			f.setSettings(trimSettings())
			tr := f.trimmer()

			tr.sweep(context.Background(), *trimSettings(), steady(90)(0))
			var unread []string
			for _, line := range f.linesWritten() {
				for _, written := range strings.Split(line, "\n") {
					if strings.HasPrefix(written, "forged:") {
						t.Errorf("the trimmer wrote %q as a line of its own, which is text of the name a role chose", written)
					}
				}
				if strings.Contains(line, "the age of "+strconv.Quote(entry.path)) {
					unread = append(unread, line)
				}
			}
			if len(unread) != 1 {
				t.Fatalf("the trimmer reported %d entries whose age could not be read, want the one of %q; it wrote %q", len(unread), entry.path, f.linesWritten())
			}
			if strings.Contains(unread[0], "\n") {
				t.Errorf("the trimmer wrote %q, whose error holds a newline of the name a role chose", unread[0])
			}
			if want := "openat " + strconv.Quote(filepath.Base(entry.path)+"/b1") + ": " + unix.EACCES.Error(); !strings.HasSuffix(unread[0], want) {
				t.Errorf("the trimmer wrote %q, want the guard's error to name the child as %s", unread[0], want)
			}
		})
	}
}

func TestNoSweepStartsWhileOneRunsAndTheNextReadingIsAnIntervalAfterItEnds(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 30)
	reached, release := make(chan struct{}), make(chan struct{})
	f.setOnRead(func(call int) {
		if call != 2 {
			return
		}
		close(reached)
		<-release
	})
	f.useVolume(f.modelled(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	f.start(tr)

	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to start its interval clock", func() bool { return f.ticks.count() > 0 })
	if !f.ticks.offer(t, 0, waitBound(t)) {
		f.t.Fatal("the trimmer took no tick on the clock it started with")
	}
	testwait.Receive(t, "the sweep's second read", reached)

	if f.ticks.offer(t, 0, 300*time.Millisecond) {
		t.Error("the trimmer took a second tick while a sweep was running, want no sweep to overlap another")
	}
	close(release)
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the sweep's interval to end: the loop stops the clock the sweep began on", func() bool {
		return f.ticks.stoppedAt(0)
	})

	if f.ticks.offer(t, 0, 300*time.Millisecond) {
		t.Error("the trimmer is still waiting on the interval clock it had before the sweep, want the next reading one interval after the sweep ended")
	}
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to wait on a new clock of the interval after its sweep", func() bool {
		_, running := f.ticks.live(f.interval())
		return running
	})
	f.tick("nothing to sweep")
	if sweeps := f.logged("sweeping"); sweeps != 1 {
		t.Errorf("the trimmer swept %d times, want the one sweep: the reading after it is below the high mark", sweeps)
	}
}

func TestASweepThatFreesLessThanAPointStartsNoSweepForTenIntervals(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 1)
	f.useVolume(f.modelled(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	f.start(tr)

	f.tick("the sweep ended")
	if f.logged("no new sweep for the next") != 1 {
		t.Fatalf("the trimmer did not engage the pause after a sweep that freed four tenths of a point; it wrote %q", f.linesWritten())
	}
	for at := range volumeQuietIntervals {
		f.tick("no sweep for another")
		if sweeps := f.logged("sweeping"); sweeps != 1 {
			t.Fatalf("the trimmer swept %d times by the %dth interval of the pause, want no new sweep until the pause is out", sweeps, at+1)
		}
	}
	if reads, want := f.readCount(), 2+volumeQuietIntervals; reads != want {
		t.Errorf("the trimmer read the volume %d times, want %d: the interval reading continues through the pause", reads, want)
	}
	if readings, want := f.logged("the volume is"), 1+volumeQuietIntervals; readings != want {
		t.Errorf("the trimmer logged %d interval readings, want %d: a person reading the pod's log must see every one", readings, want)
	}

	f.tick("the sweep ended")
	if sweeps := f.logged("sweeping"); sweeps != 2 {
		t.Errorf("the trimmer swept %d times, want a second sweep on the interval after the pause ran out", sweeps)
	}
	f.assertPrefixed()
	if f.logged("started: trimmer") != 1 {
		t.Errorf("the trimmer did not log its start with the settings in force; it wrote %q", f.linesWritten())
	}
}

func TestThePauseAfterASweepThatFreedUnderAPointIsTenIntervals(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 1)
	f.useVolume(f.modelled(90))
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	f.tick("the sweep ended")
	if f.logged("no new sweep for the next 10 intervals") != 1 {
		t.Fatalf("the trimmer did not announce a ten-interval pause after a sweep that freed under a point; it wrote %q", f.linesWritten())
	}
	for at := 1; at <= 10; at++ {
		f.tick("no sweep for another")
		if sweeps := f.logged("sweeping"); sweeps != 1 {
			t.Fatalf("the trimmer swept %d times by interval %d of the pause, want the one sweep before it", sweeps, at)
		}
	}
	f.tick("the sweep ended")
	if sweeps := f.logged("sweeping"); sweeps != 2 {
		t.Errorf("the trimmer swept %d times, want the second sweep on the eleventh interval after the first", sweeps)
	}
}

func TestThePauseIsEngagedByASweepUnderAPointAndNotByOneOverIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		points float64
		pauses bool
	}{
		{"a sweep that freed nine tenths of a point", 0.9, true},
		{"a sweep that freed eleven tenths of a point", 1.1, false},
		{"a sweep that freed exactly one point", 1.0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			left := percentBytes(90) - percentBytes(tc.points)
			freed := usageAt(90).Percent() - (volumeUsage{UsedBytes: left, AvailableBytes: fixtureVolumeBytes - left}).Percent()
			if (tc.points == 1 && freed != 1) || (freed < 1) != tc.pauses {
				t.Fatalf("the model's readings free %v points, which is not the side of the one point this row stands on", freed)
			}
			f := newTrimFixture(t, 1)
			for at, entry := range f.entries {
				entry.bytes = 0
				if at == 0 {
					entry.bytes = percentBytes(tc.points)
				}
			}
			f.useVolume(f.modelled(90))
			f.setSettings(trimSettings())
			f.start(f.trimmer())

			f.tick("the sweep ended")
			if gone := len(f.gone()); gone != len(f.entries) {
				t.Fatalf("the sweep deleted %d of the %d entries, want every one: the points it freed are what this case reads", gone, len(f.entries))
			}
			paused := f.logged("no new sweep for the next")
			switch {
			case tc.pauses && paused != 1:
				t.Errorf("the trimmer wrote %d lines engaging the pause after a sweep that freed %.1f points of the volume, want the one: a sweep that freed under a point has no more it can free, and listing the volume's whole reclaimable set again next interval costs the pod minutes for nothing; it wrote %q",
					paused, tc.points, f.linesWritten())
			case !tc.pauses && paused != 0:
				t.Errorf("the trimmer engaged the pause after a sweep that freed %.1f points of the volume, want none: that sweep freed real space, and ten intervals of waiting leave a full volume holding caches the trimmer could have deleted; it wrote %q",
					tc.points, f.linesWritten())
			}
			f.assertPrefixed()
		})
	}
}

func TestTheSweepAfterOneThatTookEveryEligibleEntryPausesTenIntervals(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 10)
	f.useVolume(f.modelled(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	f.start(tr)

	f.tick("the sweep ended")
	if f.logged("no new sweep for the next") != 0 {
		t.Fatalf("the first sweep engaged the pause although it freed four points; the trimmer wrote %q", f.linesWritten())
	}
	if gone := len(f.gone()); gone != len(f.entries) {
		t.Fatalf("the first sweep deleted %d of %d entries, want every eligible one: the second sweep must find nothing", gone, len(f.entries))
	}

	f.tick("the sweep ended")
	if f.logged("no new sweep for the next") != 1 {
		t.Errorf("the second sweep, which found nothing eligible, did not engage the pause; the trimmer wrote %q", f.linesWritten())
	}
	for range volumeQuietIntervals {
		f.tick("no sweep for another")
	}
	if sweeps := f.logged("sweeping"); sweeps != 2 {
		t.Fatalf("the trimmer swept %d times through the pause, want the two before it", sweeps)
	}
	f.tick("the sweep ended")
	if sweeps := f.logged("sweeping"); sweeps != 3 {
		t.Errorf("the trimmer swept %d times, want one more on the eleventh interval after the second sweep", sweeps)
	}
}

func TestAPanicIsRecoveredAndThreeInARowSwitchTheTrimmerOff(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 1)
	f.setOnRead(func(call int) {
		if call >= 2 && call <= 4 {
			panic(fmt.Sprintf("the volume reader fell over on call %d", call))
		}
	})
	f.useVolume(steady(50))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	f.start(tr)

	f.tick("nothing to sweep")
	const faultLimit = 3
	for at := range faultLimit {
		f.tick("recovered a panic")
		if faults := f.logged("recovered a panic"); faults != at+1 {
			t.Fatalf("the trimmer logged %d recovered panics after %d, want one for each", faults, at+1)
		}
		if off := f.logged("off for the life of this launcher process"); at < faultLimit-1 && off != 0 {
			t.Fatalf("the trimmer switched itself off after %d recovered panics in a row, want it to go on until %d: an interval that panicked once is an interval passed over and not a pod left unguarded", at+1, faultLimit)
		}
	}
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to log that it is off for good", func() bool {
		return f.logged("off for the life of this launcher process") == 1
	})
	for _, line := range f.linesWritten() {
		if strings.Contains(line, "recovered a panic") && !strings.Contains(line, "volumetrim.go") {
			t.Errorf("the fault line %q carries no stack, want the stack of the panic", line)
		}
	}

	reports := f.reports()
	if len(reports) != 1 {
		t.Fatalf("the trimmer sent %d reports, want the one last report of a trimmer that switched itself off", len(reports))
	}
	report := reports[0]
	switch {
	case !report.SwitchedOff:
		t.Error("the last report does not say the trimmer switched itself off")
	case len(report.Faults) != faultLimit:
		t.Errorf("the last report carries %d faults, want the %d in a row that stopped it", len(report.Faults), faultLimit)
	case len(report.Sizes) != 0:
		t.Errorf("the last report carries %d sizes, want none: the volume may be healthy and a walk would cost the pod a minute for nothing", len(report.Sizes))
	case report.UsedBytes != int64(percentBytes(50)):
		t.Errorf("the last report carries %d used bytes, want the %d of the last reading the trimmer took", report.UsedBytes, percentBytes(50))
	case report.Trimmer != tr.id:
		t.Errorf("the last report names the trimmer %q, want %q", report.Trimmer, tr.id)
	}
	if err := report.Validate(); err != nil {
		t.Errorf("the daemon would refuse the last report: %v", err)
	}
	for _, fault := range report.Faults {
		if !strings.Contains(fault, "volumetrim.go") {
			t.Errorf("the fault %q carries no stack", fault)
		}
	}

	t.Run("a fault is carried into the next report", func(t *testing.T) {
		f := newTrimFixture(t, 1)
		f.setOnRead(func(call int) {
			if call == 1 {
				panic("the volume reader fell over on the first reading")
			}
		})
		f.useVolume(f.modelled(90))
		f.setSettings(trimSettings())
		tr := f.trimmer()
		f.start(tr)

		f.tick("recovered a panic")
		f.tick("the sweep ended")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the report of the sweep after the fault", func() bool { return len(f.reports()) == 1 })
		report := f.reports()[0]
		if len(report.Faults) != 1 {
			t.Errorf("the report carries %d faults, want the one the trimmer recovered before it", len(report.Faults))
		}
		if report.SwitchedOff {
			t.Error("the report says the trimmer switched itself off after one fault, want it to go on")
		}
	})
}

func TestTheSwitchedOffReportTriggersNoSizeWalk(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	f.setOnRead(func(call int) {
		if call >= 2 && call <= 4 {
			panic(fmt.Sprintf("the volume reader fell over on call %d", call))
		}
	})
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	var measuredTargets atomic.Int32
	measure := tr.measure
	tr.measure = func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
		measuredTargets.Add(1)
		return measure(ctx, dir, name, at)
	}
	walks := func() int {
		count := 0
		for at := range f.walkTicks.count() {
			if f.walkTicks.periodOf(at) == volumeWalkBudget {
				count++
			}
		}
		return count
	}
	_, done := f.start(tr)

	f.tick("the sweep ended")
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the first sweep's report", func() bool { return len(f.reports()) == 1 })
	first := f.reports()[0]
	if walked, targets := walks(), measuredTargets.Load(); walked != 1 || targets == 0 || len(first.Sizes) == 0 {
		t.Fatalf("the first sweep's report made %d walks measuring %d targets and carries %d sizes, want one walk with sizes: the case would count no walk at all",
			walked, targets, len(first.Sizes))
	}

	f.clock.advance(volumeWalkInterval + time.Minute)
	if since := f.clock.now().Sub(first.SizesAt); since < volumeWalkInterval {
		t.Fatalf("the first walk is %s old, want at least the %s after which a report walks afresh", since, volumeWalkInterval)
	}
	targetsBefore := measuredTargets.Load()
	for range volumeFaultLimit {
		f.tick("recovered a panic")
	}
	awaitClosed(t, done, "the switched-off trimmer's loop to return once its last report is sent")

	reports := f.reports()
	if len(reports) != 2 || !reports[1].SwitchedOff {
		t.Fatalf("the trimmer sent %d reports, want the first sweep's and the switched-off trimmer's last: %+v", len(reports), reports)
	}
	if walked := walks(); walked != 1 {
		t.Errorf("the trimmer made %d size walks, want the one of the first sweep's report: the switched-off report walked the volume", walked)
	}
	if targets := measuredTargets.Load(); targets != targetsBefore {
		t.Errorf("the trimmer measured %d targets after the first sweep's report, want none: the switched-off report walked the volume", targets-targetsBefore)
	}
	last := reports[1]
	if len(last.Sizes) != 0 || last.SizesOmitted != 0 || !last.SizesAt.IsZero() || last.SizesPartial || len(last.SizesMissing) != 0 {
		t.Errorf("the switched-off report carries %d sizes (%d omitted) read at %s, partial %t, missing %v, want no size walk at all in it",
			len(last.Sizes), last.SizesOmitted, last.SizesAt, last.SizesPartial, last.SizesMissing)
	}
}

func TestTheSwitchedOffReportIsHeldUntilTheConnectionIsUp(t *testing.T) {
	t.Parallel()
	switchOffDisconnected := func(t *testing.T) (*trimFixture, *trimmer, <-chan struct{}) {
		t.Helper()
		f := newTrimFixture(t, 1)
		f.setOnRead(func(call int) { panic(fmt.Sprintf("the volume reader fell over on call %d", call)) })
		f.useVolume(steady(50))
		f.setSettings(trimSettings())
		f.refuseSends(errors.New("no daemon connection is up to carry it"))
		tr := f.trimmer()
		_, done := f.start(tr)
		for range volumeFaultLimit {
			f.tick("recovered a panic")
		}
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to hold its last report", func() bool {
			return f.logged("the report could not be sent (no daemon connection is up to carry it); holding it for the next attempt") == 1
		})
		return f, tr, done
	}

	t.Run("it is sent once the connection is up", func(t *testing.T) {
		f, tr, done := switchOffDisconnected(t)
		offerSettingsTick(t, f)
		offerSettingsTick(t, f)
		offerSettingsTick(t, f)
		select {
		case <-done:
			t.Fatal("the trimmer's loop returned with its last report still unsent")
		default:
		}
		if said := f.logged("the last report of the switched-off trimmer could not be sent"); said != 1 {
			t.Errorf("the trimmer wrote %d lines for the failed attempts of a connection that stayed down, want one", said)
		}
		if sent := len(f.reports()); sent != 0 {
			t.Fatalf("the trimmer sent %d reports with no connection up", sent)
		}

		f.refuseSends(nil)
		offerSettingsTicksUntil(t, f, "the trimmer's loop to return once its last report is sent", func() bool {
			select {
			case <-done:
				return true
			default:
				return false
			}
		})
		reports := f.reports()
		if len(reports) != 1 {
			t.Fatalf("the trimmer sent %d reports once the connection was up, want its one last report", len(reports))
		}
		report := reports[0]
		switch {
		case !report.SwitchedOff:
			t.Errorf("the report %+v does not say the trimmer switched itself off", report)
		case len(report.Faults) != volumeFaultLimit:
			t.Errorf("the last report carries %d faults, want the %d in a row that stopped it", len(report.Faults), volumeFaultLimit)
		case report.Trimmer != tr.id:
			t.Errorf("the last report names the trimmer %q, want %q", report.Trimmer, tr.id)
		}
		if err := report.Validate(); err != nil {
			t.Errorf("the daemon would refuse the last report: %v", err)
		}
	})

	t.Run("an answer with no settings discards it", func(t *testing.T) {
		f, _, done := switchOffDisconnected(t)
		f.setSettings(nil)
		f.refuseSends(nil)
		offerSettingsTick(t, f)
		awaitClosed(t, done, "the trimmer's loop to return once its last report is discarded")
		if f.logged("the last report of the switched-off trimmer is discarded") != 1 {
			t.Errorf("the trimmer did not say it discarded its last report; it wrote %q", f.linesWritten())
		}
		if sent := len(f.reports()); sent != 0 {
			t.Errorf("the trimmer sent %d reports after an answer with no settings, want none", sent)
		}
	})
}

func TestAReportHeldAtTheSwitchOffGoesIntoTheLastReportAndIsSentNoOtherWay(t *testing.T) {
	t.Parallel()
	const (
		refused = "process 7: /proc/7/fd: permission denied"
		fell    = "the volume reader fell over"
	)
	switchOffHolding := func(t *testing.T, connection func(f *trimFixture, report shimwire.LauncherVolumeReport) error) {
		t.Helper()
		f := newTrimFixture(t, 10)
		f.useVolume(f.modelled(90))
		f.setSettings(trimSettings())
		tr := f.trimmer()
		var up atomic.Bool
		tr.send = func(report shimwire.LauncherVolumeReport) error {
			if !up.Load() {
				return errors.New("no daemon connection is up to carry it")
			}
			return connection(f, report)
		}
		tr.fault("a panic before the first sweep", []byte("goroutine 1 [running]:\nthe stack"))
		tr.carryRefused([]string{refused})
		_, done := f.start(tr)
		f.tick("the sweep ended")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to hold the report its send refused", func() bool {
			return f.logged("holding it for the next attempt") == 1
		})

		var panics atomic.Int32
		f.setOnRead(func(int) {
			if panics.Add(1) == volumeFaultLimit {
				up.Store(true)
			}
			panic(fell)
		})
		for range volumeFaultLimit {
			f.tick("recovered a panic")
		}
		awaitClosed(t, done, "the trimmer's loop to return once its last report is sent, holding nothing")

		reports := f.reports()
		if len(reports) != 1 || !reports[0].SwitchedOff {
			var sent []string
			for _, report := range reports {
				sent = append(sent, fmt.Sprintf("%q (switched off: %t)", report.StopReason, report.SwitchedOff))
			}
			t.Fatalf("the switched-off trimmer sent %d reports, %s, want its one last report with the held one in it", len(reports), strings.Join(sent, ", "))
		}
		last := reports[0]
		if !slices.Equal(last.RefusedReads, []string{refused}) || last.RefusedReadsOmitted != 0 {
			t.Errorf("the last report names the refused reads %q and %d left out, want the held report's %q", last.RefusedReads, last.RefusedReadsOmitted, refused)
		}
		if len(last.Faults) != volumeFaultLimit || last.FaultsOmitted != 1 {
			t.Errorf("the last report carries the faults %q and counts %d more, want the %d reading panics and the held report's fault counted as left out", last.Faults, last.FaultsOmitted, volumeFaultLimit)
		}
		for at, fault := range last.Faults {
			if !strings.HasPrefix(fault, fell) {
				t.Errorf("fault %d of the last report is %q, want a reading panic: the bound keeps the newest", at+1, fault)
			}
		}
		if err := last.Validate(); err != nil {
			t.Errorf("the daemon would refuse the last report: %v", err)
		}
		if _, waiting := f.ticks.live(volumeSettingsWait); waiting {
			t.Error("the trimmer still waits on a clock to try a report after its last report was sent")
		}
	}

	t.Run("the connection would take the held report too", func(t *testing.T) {
		switchOffHolding(t, func(f *trimFixture, report shimwire.LauncherVolumeReport) error {
			return f.send(report)
		})
	})

	t.Run("the connection refuses the held report", func(t *testing.T) {
		switchOffHolding(t, func(f *trimFixture, report shimwire.LauncherVolumeReport) error {
			if !report.SwitchedOff {
				return errors.New("the connection refuses the held report")
			}
			return f.send(report)
		})
	})
}

func TestAPanicOutsideTheIntervalIsContainedAndCounted(t *testing.T) {
	t.Parallel()
	written := func(t *testing.T, f *trimFixture, want string) string {
		t.Helper()
		var lines []string
		for _, line := range f.linesWritten() {
			if strings.Contains(line, want) {
				lines = append(lines, line)
			}
		}
		if len(lines) != 1 {
			t.Fatalf("the trimmer wrote %d lines holding %q, want one: %q", len(lines), want, f.linesWritten())
		}
		return lines[0]
	}

	t.Run("the resend of a held report in the wait for settings", func(t *testing.T) {
		f := newTrimFixture(t, 10)
		f.useVolume(f.modelled(90))
		f.setSettings(trimSettings())
		f.refuseSends(errors.New("no daemon connection is up to carry it"))
		tr := f.trimmer()
		const fell = "the connection fell over resending the held report"
		var falling atomic.Bool
		tr.send = func(report shimwire.LauncherVolumeReport) error {
			if falling.Load() {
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
		wide := *trimSettings()
		wide.HighPercent = shimwire.VolumeMarkMax + 1
		f.setSettings(&wide)
		f.tick("refusing the settings")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the panic of the resend to be recovered", func() bool {
			return f.logged("recovered a panic") == 1
		})
		if line := written(t, f, "recovered a panic"); !strings.Contains(line, "(1 in a row of sweeps and reports)") || !strings.Contains(line, fell) || !strings.Contains(line, "(*trimmer).flush") {
			t.Errorf("the trimmer wrote %q, want the panic of the resend counted as the first fault in the sweep row, with the stack it was raised on", line)
		}
		select {
		case <-done:
			t.Fatal("the trimmer's loop returned after one fault, want it waiting for settings it can run")
		default:
		}

		falling.Store(false)
		f.refuseSends(nil)
		f.setSettings(trimSettings())
		offerSettingsTicksUntil(t, f, "the interval loop to start again", func() bool { return f.logged("started:") == 2 })
		f.tick("the sweep ended")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the held report and the next sweep's to be sent", func() bool { return len(f.reports()) == 2 })
		reports := f.reports()
		if len(reports[0].Faults) != 0 {
			t.Errorf("the held report carries the faults %q, want none: it was made before the fault", reports[0].Faults)
		}
		next := reports[1]
		switch {
		case len(next.Faults) != 1 || next.FaultsOmitted != 0:
			t.Errorf("the next report carries the faults %q and counts %d more, want the one fault of the resend", next.Faults, next.FaultsOmitted)
		case !strings.Contains(next.Faults[0], fell) || !strings.Contains(next.Faults[0], "(*trimmer).flush"):
			t.Errorf("the next report carries the fault %q, want the panic of the resend with its stack", next.Faults[0])
		case next.SwitchedOff:
			t.Error("the next report says the trimmer switched itself off after one fault, want it to go on")
		}
	})

	t.Run("the line of a fault tick recovered", func(t *testing.T) {
		f := newTrimFixture(t, 1)
		f.setOnRead(func(call int) {
			if call == 2 || call == 3 {
				panic(fmt.Sprintf("the volume reader fell over on call %d", call))
			}
		})
		f.useVolume(steady(50))
		f.setSettings(trimSettings())
		tr := f.trimmer()
		const fell = "the log fell over writing the line of a fault"
		var fallen atomic.Bool
		tr.logf = func(format string, args ...any) {
			if strings.Contains(format, "recovered a panic") && fallen.CompareAndSwap(false, true) {
				panic(fell)
			}
			f.log(format, args...)
		}
		_, done := f.start(tr)
		f.tick("nothing to sweep")

		f.tick("recovered a panic")
		if line := written(t, f, "recovered a panic"); !strings.Contains(line, "(2 in a row of readings)") || !strings.Contains(line, fell) || !strings.Contains(line, "(*trimmer).fault") {
			t.Errorf("the trimmer wrote %q, want the panic of the line counted as the second fault in the reading row, the row of the fault it was writing, with the stack it was raised on", line)
		}

		f.tick("recovered a panic")
		awaitClosed(t, done, "the trimmer's loop to return once three faults in a row switched it off")
		reports := f.reports()
		if len(reports) != 1 {
			t.Fatalf("the trimmer sent %d reports, want the one last report of a trimmer that switched itself off", len(reports))
		}
		report := reports[0]
		if !report.SwitchedOff {
			t.Error("the last report does not say the trimmer switched itself off")
		}
		if !strings.Contains(report.StopReason, "3 panics in a row of readings") {
			t.Errorf("the last report's stop reason is %q, want the three panics of the reading row that stopped it", report.StopReason)
		}
		want := []string{"the volume reader fell over on call 2", fell, "the volume reader fell over on call 3"}
		if len(report.Faults) != len(want) {
			t.Fatalf("the last report carries %d faults, want the %d in a row that stopped it: %q", len(report.Faults), len(want), report.Faults)
		}
		for at, fault := range report.Faults {
			if !strings.HasPrefix(fault, want[at]) {
				t.Errorf("fault %d of the last report is %q, want the panic %q", at+1, fault, want[at])
			}
		}
	})

	t.Run("the last report as the third fault switches the trimmer off", func(t *testing.T) {
		f := newTrimFixture(t, 1)
		f.setOnRead(func(call int) { panic(fmt.Sprintf("the volume reader fell over on call %d", call)) })
		f.useVolume(steady(50))
		f.setSettings(trimSettings())
		tr := f.trimmer()
		const fell = "the connection fell over writing the last report"
		var attempts atomic.Int32
		tr.send = func(shimwire.LauncherVolumeReport) error {
			attempts.Add(1)
			panic(fell)
		}
		_, done := f.start(tr)
		for range volumeFaultLimit {
			f.tick("recovered a panic")
		}
		awaitClosed(t, done, "the trimmer's loop to end once its last report panicked")
		if line := written(t, f, "the last report of the switched-off trimmer panicked"); !strings.Contains(line, fell) || !strings.Contains(line, "(*trimmer).switchOff") {
			t.Errorf("the trimmer wrote %q, want the panic of its last report with the stack it was raised on", line)
		}
		if tries := attempts.Load(); tries != 1 {
			t.Errorf("the trimmer tried its last report %d times, want once: a report whose making panicked is not tried again", tries)
		}
		if faults := f.logged("recovered a panic in the trimmer's own work"); faults != volumeFaultLimit {
			t.Errorf("the trimmer wrote %d faults, want the %d that switched it off: the panic of the last report ends it and counts nothing", faults, volumeFaultLimit)
		}
		if _, waiting := f.ticks.live(volumeSettingsWait); waiting {
			t.Error("the trimmer still waits on a clock to try its last report again")
		}
	})

	t.Run("the last report's next attempt", func(t *testing.T) {
		f := newTrimFixture(t, 1)
		f.setOnRead(func(call int) { panic(fmt.Sprintf("the volume reader fell over on call %d", call)) })
		f.useVolume(steady(50))
		f.setSettings(trimSettings())
		f.refuseSends(errors.New("no daemon connection is up to carry it"))
		tr := f.trimmer()
		const fell = "the connection fell over sending the last report"
		var attempts atomic.Int32
		tr.send = func(report shimwire.LauncherVolumeReport) error {
			if attempts.Add(1) > 1 {
				panic(fell)
			}
			return f.send(report)
		}
		_, done := f.start(tr)
		for range volumeFaultLimit {
			f.tick("recovered a panic")
		}
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to hold its last report", func() bool {
			return f.logged("holding it for the next attempt") == 1
		})
		offerSettingsTick(t, f)
		awaitClosed(t, done, "the trimmer's loop to end once the attempt at its last report panicked")
		if line := written(t, f, "the last report of the switched-off trimmer panicked"); !strings.Contains(line, fell) || !strings.Contains(line, "(*trimmer).deliverLast") {
			t.Errorf("the trimmer wrote %q, want the panic of the attempt with the stack it was raised on", line)
		}
		if tries := attempts.Load(); tries != 2 {
			t.Errorf("the trimmer tried its last report %d times, want twice: once as it switched off, once more on the clock, and not again after that panicked", tries)
		}
		if _, waiting := f.ticks.live(volumeSettingsWait); waiting {
			t.Error("the trimmer still waits on a clock to try its last report again")
		}
		if sent := len(f.reports()); sent != 0 {
			t.Errorf("the trimmer sent %d reports, want none", sent)
		}
	})

	t.Run("a logger that panics on the line of every fault and of the last report's panic", func(t *testing.T) {
		f := newTrimFixture(t, 1)
		f.setOnRead(func(call int) { panic(fmt.Sprintf("the volume reader fell over on call %d", call)) })
		f.useVolume(steady(50))
		f.setSettings(trimSettings())
		tr := f.trimmer()
		var faultLines, lastLines atomic.Int32
		tr.logf = func(format string, args ...any) {
			switch {
			case strings.Contains(format, "recovered a panic"):
				faultLines.Add(1)
				panic("the log fell over writing the line of a fault")
			case strings.Contains(format, "the last report of the switched-off trimmer panicked"):
				lastLines.Add(1)
				panic("the log fell over writing the line of the last report's panic")
			}
			f.log(format, args...)
		}
		var sends atomic.Int32
		tr.send = func(shimwire.LauncherVolumeReport) error {
			sends.Add(1)
			panic("the connection fell over writing the last report")
		}
		_, done := f.start(tr)
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the interval loop to start", func() bool { return f.logged("started:") == 1 })

		f.tick("started:")
		f.tick("off for the life of this launcher process")
		awaitClosed(t, done, "the trimmer's loop to end once its last report panicked")

		if written, last := faultLines.Load(), lastLines.Load(); written != 4 || last != 1 {
			t.Fatalf("the logger was asked for %d fault lines and %d lines of the last report's panic, want 4 and 1: run's own lines were never reached", written, last)
		}
		if said := f.logged("4 panics in a row of readings: the trimmer is off for the life of this launcher process"); said != 1 {
			t.Errorf("the trimmer wrote %q, want it switched off by the four panics of its reading row", f.linesWritten())
		}
		if tries := sends.Load(); tries != 1 {
			t.Errorf("the trimmer tried its last report %d times, want once: a report whose send panicked is not tried again", tries)
		}
		if sent := len(f.reports()); sent != 0 {
			t.Errorf("the trimmer sent %d reports, want none", sent)
		}
	})
}

func TestTheEpisodeNumberFollowsTheVolumeAcrossTheMarks(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 1)
	root := f.roots[0]
	added := 0
	f.setOnRead(func(int) {
		added++
		f.addTree(filepath.Join(root.Path, fmt.Sprintf("go-build8%08d", added)), root.Entry)
	})
	f.useVolume(script(
		90, 88,
		88, 86.5,
		75,
		69,
		90, 88.5,
		94, 92.5,
		96, 94.5,
		99, 97,
		86, 84.5,
		84,
	))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	f.start(tr)

	for at, ends := range []string{
		"the sweep ended", "the sweep ended", "nothing to sweep", "nothing to sweep", "the sweep ended",
		"the sweep ended", "the sweep ended", "the sweep ended", "the sweep ended", "nothing to sweep",
	} {
		f.tick(ends)
		if t.Failed() {
			t.Fatalf("the case stopped at interval %d", at+1)
		}
	}

	assertReportEpisodes(t, f, []reportEpisode{
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{2, shimwire.VolumeEpisodeRecovery},
		{2, shimwire.VolumeEpisodeRecovery},
		{2, shimwire.VolumeEpisodeRecovery},
		{3, shimwire.VolumeEpisodeRise},
		{3, shimwire.VolumeEpisodeRise},
	})
	if raises := f.logged("episode "); raises != 3 {
		t.Errorf("the trimmer raised the episode %d times, want 3: the readings between the marks and the oscillation raise nothing", raises)
	}
}

func script(percents ...float64) func(int) volumeUsage {
	return func(call int) volumeUsage {
		at := call - 1
		if at >= len(percents) {
			at = len(percents) - 1
		}
		return usageAt(percents[at])
	}
}

func TestAFloorFivePointsAboveTheAnchorRaisesTheEpisodeAndOneUnderItDoesNot(t *testing.T) {
	t.Parallel()
	const (
		anchored = 90.0
		under    = anchored + 4.9
		at       = anchored + 5.0
	)
	f := newTrimFixture(t, 0)
	set := *trimSettings()
	tr := f.trimmer()
	reported := func(start float64) {
		tr.episodeOf(start, set)
		tr.riseAt(start)
	}

	reported(anchored)
	if tr.episode != 1 || tr.raisedBy != shimwire.VolumeEpisodeFirst {
		t.Fatalf("the first reading at the high mark left the trimmer in episode %d (%s), want episode 1 (%s): the case would read a rise against no anchor", tr.episode, tr.raisedBy, shimwire.VolumeEpisodeFirst)
	}

	reported(under)
	reported(under)
	if tr.episode != 1 {
		t.Errorf("two reported sweeps starting at %.1f%%, %.1f points above the %.1f%% the episode is anchored at, raised the episode to %d (%s), want episode 1 held: a volume the trimmer is keeping within a few points of where it swept from is a trimmer doing its job, and the daemon's three-notice bound is spent on it",
			under, under-anchored, anchored, tr.episode, tr.raisedBy)
	}

	reported(at)
	if tr.episode != 1 {
		t.Errorf("a reported sweep starting at %.1f%%, after one that started at %.1f%%, raised the episode to %d (%s), want episode 1 held: the lower of the two starts is %.1f points above the %.1f%% anchor, under five, and one start alone is no floor",
			at, under, tr.episode, tr.raisedBy, under-anchored, anchored)
	}

	reported(at)
	if tr.episode != 2 || tr.raisedBy != shimwire.VolumeEpisodeRise {
		t.Errorf("two reported sweeps in a row starting at %.1f%%, %.1f points above the %.1f%% the episode is anchored at, left the trimmer in episode %d (%s), want episode 2 (%s): a floor five points above the anchor raises the episode",
			at, at-anchored, anchored, tr.episode, tr.raisedBy, shimwire.VolumeEpisodeRise)
	}
	f.assertPrefixed()
}

func TestASlowFillIsReportedAgainAtEachFivePointsItsSweepStartsClimb(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	f.useVolume(func(interval int) volumeUsage { return usageAt(min(100, float64(858+2*interval)/10)) })
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	sweepsAndPauses(f, 9)

	var below96, from96 bool
	for _, first := range firstReports(f) {
		if first.raisedBy != shimwire.VolumeEpisodeRise {
			continue
		}
		switch {
		case first.percent >= 91 && first.percent < 96:
			below96 = true
		case first.percent >= 96:
			from96 = true
		}
	}
	if !below96 || !from96 {
		t.Errorf("a volume filling from 86%% to full opened a rise episode first reported under 96%%: %t, and one at 96%% or above: %t, want both, one for each five points of the fill; the reports were %q",
			below96, from96, reportsSeen(f))
	}
}

func TestTheAnchorOfAnEpisodeNoRiseRaisedIsTheLowestStartOfItsReportedSweeps(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 1)
	root := f.roots[0]
	added := 0
	f.setOnRead(func(int) {
		added++
		f.addTree(filepath.Join(root.Path, fmt.Sprintf("go-build8%08d", added)), root.Entry)
	})
	f.useVolume(script(
		90, 88.5,
		94.9, 93.4,
		87, 85.5,
		91.9, 90.4,
		92, 90.5,
		92, 90.5,
		80,
	))
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	for at, ends := range []string{
		"the sweep ended", "the sweep ended", "the sweep ended", "the sweep ended", "the sweep ended", "the sweep ended",
		"nothing to sweep",
	} {
		f.tick(ends)
		if t.Failed() {
			t.Fatalf("the case stopped at interval %d", at+1)
		}
	}

	assertReportEpisodes(t, f, []reportEpisode{
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{2, shimwire.VolumeEpisodeRise},
	})
	assertOneRise(t, f, "the floor of the last two reported sweep starts, 92.0% and 92.0%, is 92.0%, 5.0 points above the 87.0%")
}

func TestTheRiseLineNamesTheGapTheTrimmerRead(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	f.useVolume(func(interval int) volumeUsage {
		if interval <= 1+volumeQuietIntervals {
			return usageAt(86)
		}
		return usageAt(95)
	})
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	sweepsAndPauses(f, 3)

	assertReportEpisodes(t, f, []reportEpisode{
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{2, shimwire.VolumeEpisodeRise},
	})
	assertOneRise(t, f, "the floor of the last two reported sweep starts, 95.0% and 95.0%, is 95.0%, 9.0 points above the 86.0%", "where 5 points raise a new episode")
}

func TestAVolumeThatOnlyOscillatesRaisesNoNewEpisodeOnEveryCycle(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	f.useVolume(func(interval int) volumeUsage {
		if (interval-1)%(1+volumeQuietIntervals) == 5 {
			return usageAt(91)
		}
		return usageAt(86)
	})
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	sweepsAndPauses(f, 12)

	reports := f.reports()
	if len(reports) != 12 {
		t.Fatalf("the trimmer sent %d reports, want one for each of the twelve sweeps, each ending above the low mark", len(reports))
	}
	episodes := map[int]bool{}
	for _, report := range reports {
		episodes[report.Episode] = true
	}
	if len(episodes) > 2 {
		t.Errorf("the reports of a volume that never climbs past 91%% carry %d episodes, want the first and at most one rise: every cycle of it is told to the architect, past the hour and past the three",
			len(episodes))
	}
}

func TestOneTransientReadingDoesNotSilenceAVolumeThatThenKeepsFilling(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	cycle := 1 + volumeQuietIntervals
	f.useVolume(func(call int) volumeUsage {
		if call == 6 {
			return usageAt(97)
		}
		percent := 86.0
		if call > cycle {
			percent = min(100, 86+0.1*float64(call-cycle))
		}
		return usageAt(percent)
	})
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	sweepsAndPauses(f, 20)

	first := map[int]float64{}
	raisedBy := map[int]string{}
	var seen []string
	for _, report := range f.reports() {
		used := 100 * float64(report.UsedBytes) / float64(report.UsedBytes+report.FreeBytes)
		seen = append(seen, fmt.Sprintf("episode %d (%s) at %.1f%%", report.Episode, report.RaisedBy, used))
		if _, ok := first[report.Episode]; !ok {
			first[report.Episode], raisedBy[report.Episode] = used, report.RaisedBy
		}
	}
	for episode, used := range first {
		if raisedBy[episode] == shimwire.VolumeEpisodeRise && used >= 90 && used < 96 {
			return
		}
	}
	t.Errorf("no rise opened an episode while the volume filled from 90%% to 96%%: one reading of 97%% in a pause silenced the fill that followed it; the reports were %q", seen)
}

func TestARiseAnchorsTheEpisodeItRaisesAtTheFloorThatRaisedIt(t *testing.T) {
	t.Parallel()
	t.Run("from an anchor of 95%", func(t *testing.T) {
		f := newTrimFixture(t, 0)
		starts := []float64{90, 95, 96, 90, 100, 99.9, 100, 100, 100}
		f.useVolume(sweepStarts(starts...))
		f.setSettings(trimSettings())
		f.start(f.trimmer())

		sweepsAndPauses(f, len(starts))

		assertReportEpisodes(t, f, []reportEpisode{
			{1, shimwire.VolumeEpisodeFirst},
			{1, shimwire.VolumeEpisodeFirst},
			{2, shimwire.VolumeEpisodeRise},
			{2, shimwire.VolumeEpisodeRise},
			{2, shimwire.VolumeEpisodeRise},
			{2, shimwire.VolumeEpisodeRise},
			{2, shimwire.VolumeEpisodeRise},
			{3, shimwire.VolumeEpisodeRise},
			{3, shimwire.VolumeEpisodeRise},
		})
		assertRises(t, f,
			"the floor of the last two reported sweep starts, 95.0% and 96.0%, is 95.0%, 5.0 points above the 90.0%",
			"the floor of the last two reported sweep starts, 100.0% and 100.0%, is 100.0%, 5.0 points above the 95.0%",
		)
	})

	t.Run("from an anchor above 95%", func(t *testing.T) {
		f := newTrimFixture(t, 0)
		starts := []float64{90, 95.5, 95.5, 100, 100, 100, 100}
		f.useVolume(sweepStarts(starts...))
		f.setSettings(trimSettings())
		f.start(f.trimmer())

		sweepsAndPauses(f, len(starts))

		assertReportEpisodes(t, f, []reportEpisode{
			{1, shimwire.VolumeEpisodeFirst},
			{1, shimwire.VolumeEpisodeFirst},
			{2, shimwire.VolumeEpisodeRise},
			{2, shimwire.VolumeEpisodeRise},
			{2, shimwire.VolumeEpisodeRise},
			{2, shimwire.VolumeEpisodeRise},
			{2, shimwire.VolumeEpisodeRise},
		})
		assertRises(t, f, "the floor of the last two reported sweep starts, 95.5% and 95.5%, is 95.5%, 5.5 points above the 90.0%")
	})
}

func TestAVolumeThatSitsStillAboveTheHighMarkKeepsOneEpisode(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	sweepsAndPauses(f, 4)

	assertReportEpisodes(t, f, []reportEpisode{
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
	})
	if raised := f.logged("episode "); raised != 1 {
		t.Errorf("the trimmer raised the episode %d times, want once: a volume that sits still at 90%% is no rise; it wrote %q", raised, f.linesWritten())
	}
}

func TestATransientSweepStartDoesNotSilenceAVolumeThatThenKeepsFilling(t *testing.T) {
	t.Parallel()
	for _, staged := range []struct {
		name   string
		starts []float64
		fallen int
	}{
		{"on the first sweep's start", []float64{97, 86, 88, 90, 92, 94, 96, 98, 100, 100}, 1},
		{"on the first two sweeps' starts", []float64{97, 97, 86, 88, 90, 92, 94, 96, 98, 100, 100}, 2},
		{"on a later sweep's start", []float64{86, 97, 86, 88, 90, 92, 94, 96, 98, 100}, 2},
		{"on the start of the sweep that raises a rise", []float64{86, 91, 97, 86, 88, 90, 92, 94, 96, 98, 100, 100}, 3},
	} {
		t.Run(staged.name, func(t *testing.T) {
			f := newTrimFixture(t, 0)
			f.useVolume(sweepStarts(staged.starts...))
			f.setSettings(trimSettings())
			f.start(f.trimmer())

			sweepsAndPauses(f, len(staged.starts))

			for _, first := range firstReports(f) {
				if first.raisedBy == shimwire.VolumeEpisodeRise && first.report > staged.fallen && first.percent < 100 {
					return
				}
			}
			t.Errorf("no rise opened an episode while the volume filled from 86%% to full after the 97%%: the transient silenced the fill; the reports were %q", reportsSeen(f))
		})
	}
}

func TestARecurringPeakAtSweepStartsRaisesNoEpisodeOnEveryCycle(t *testing.T) {
	t.Parallel()
	t.Run("starts alternating 86% and 91%", func(t *testing.T) {
		f := newTrimFixture(t, 0)
		starts := slices.Repeat([]float64{86, 91}, 6)
		f.useVolume(sweepStarts(starts...))
		f.setSettings(trimSettings())
		f.start(f.trimmer())

		sweepsAndPauses(f, len(starts))

		if episodes := firstReports(f); len(episodes) != 1 {
			t.Errorf("the reports of sweeps starting at 86%% and 91%% in turn carry %d episodes, want the first alone: the floor of every two starts is 86%%; the reports were %q",
				len(episodes), reportsSeen(f))
		}
	})

	t.Run("starts repeating 86%, 91% and 91%", func(t *testing.T) {
		f := newTrimFixture(t, 0)
		starts := slices.Repeat([]float64{86, 91, 91}, 4)
		f.useVolume(sweepStarts(starts...))
		f.setSettings(trimSettings())
		f.start(f.trimmer())

		sweepsAndPauses(f, len(starts))

		if rises := f.logged("(" + shimwire.VolumeEpisodeRise + ")"); rises > 1 {
			t.Errorf("four cycles of sweeps starting at 86%%, 91%% and 91%% raised %d rises, want at most one: a rise's anchor never comes down, so the next 91%% floor is no rise; the reports were %q",
				rises, reportsSeen(f))
		}
	})
}

func TestTheRisesBeforeARecoveryAreBoundedByTheRoomAboveTheHighMark(t *testing.T) {
	t.Parallel()
	const high = 50
	starts := []float64{high}
	for floor := high + 5; floor <= 100; floor += 5 {
		starts = append(starts, float64(floor), float64(floor))
	}
	starts = append(starts, 100, 100, 100)
	f := newTrimFixture(t, 0)
	f.useVolume(sweepStarts(starts...))
	f.setSettings(&shimwire.LauncherVolumeTrim{HighPercent: high, LowPercent: 40, MinAgeMinutes: 30, IntervalSeconds: 30})
	f.start(f.trimmer())

	sweepsAndPauses(f, len(starts))

	want := (100 - high) / 5
	if rises := f.logged("(" + shimwire.VolumeEpisodeRise + ")"); rises != want {
		t.Errorf("a chain from a high mark of %d%% raised %d rises, want %d, one for each five points between the high mark and full; the reports were %q",
			high, rises, want, reportsSeen(f))
	}
	reports := f.reports()
	if last := reports[len(reports)-1]; last.Episode != want+1 || last.RaisedBy != shimwire.VolumeEpisodeRise {
		t.Errorf("the last report carries episode %d (%s), want episode %d (%s): the first and %d rises",
			last.Episode, last.RaisedBy, want+1, shimwire.VolumeEpisodeRise, want)
	}
}

func TestEachRecoveryStartsAChainThatCanRiseAgain(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	cycle := []float64{86, 91, 91}
	f.useVolume(func(interval int) volumeUsage {
		sweep, at := (interval-1)/(1+volumeQuietIntervals), (interval-1)%(1+volumeQuietIntervals)
		switch {
		case sweep%len(cycle) == len(cycle)-1 && at == 5:
			return usageAt(65)
		case sweep%len(cycle) == len(cycle)-1 && at > 5:
			return usageAt(80)
		}
		return usageAt(cycle[sweep%len(cycle)])
	})
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	sweepsAndPauses(f, 4*len(cycle))

	var want []reportEpisode
	for at := range 4 {
		opened := reportEpisode{2*at + 1, shimwire.VolumeEpisodeRecovery}
		if at == 0 {
			opened.raisedBy = shimwire.VolumeEpisodeFirst
		}
		want = append(want, opened, opened, reportEpisode{2*at + 2, shimwire.VolumeEpisodeRise})
	}
	assertReportEpisodes(t, f, want)
}

func TestStartsOf86And91RaiseNothingAndAThirdOf92RaisesARise(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	f.useVolume(sweepStarts(86, 91, 92))
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	sweepsAndPauses(f, 3)

	assertReportEpisodes(t, f, []reportEpisode{
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{2, shimwire.VolumeEpisodeRise},
	})
	assertRises(t, f, "the floor of the last two reported sweep starts, 91.0% and 92.0%, is 91.0%, 5.0 points above the 86.0%")
}

func TestALowerStartLowersTheAnchorSoStartsOf97Then86And91And92RaiseARise(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	f.useVolume(sweepStarts(97, 86, 91, 92))
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	sweepsAndPauses(f, 4)

	assertReportEpisodes(t, f, []reportEpisode{
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{2, shimwire.VolumeEpisodeRise},
	})
	assertRises(t, f, "the floor of the last two reported sweep starts, 91.0% and 92.0%, is 91.0%, 5.0 points above the 86.0%")
}

func TestARiseTwoStartsOf97RaiseHoldsAFillFromLowerDownUntilARecovery(t *testing.T) {
	t.Parallel()
	starts := []float64{86, 97, 97, 86, 88, 90, 92, 94, 96, 98, 100, 100, 86, 91, 92}
	const recovered = 11
	steps := sweepStarts(starts...)
	f := newTrimFixture(t, 0)
	f.useVolume(func(interval int) volumeUsage {
		sweep, at := (interval-1)/(1+volumeQuietIntervals), (interval-1)%(1+volumeQuietIntervals)
		switch {
		case sweep == recovered && at == 5:
			return usageAt(65)
		case sweep == recovered && at > 5:
			return usageAt(80)
		}
		return steps(interval)
	})
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	sweepsAndPauses(f, len(starts))

	want := []reportEpisode{
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{2, shimwire.VolumeEpisodeRise},
	}
	for range recovered - 2 {
		want = append(want, reportEpisode{2, shimwire.VolumeEpisodeRise})
	}
	want = append(want,
		reportEpisode{3, shimwire.VolumeEpisodeRecovery},
		reportEpisode{3, shimwire.VolumeEpisodeRecovery},
		reportEpisode{4, shimwire.VolumeEpisodeRise},
	)
	assertReportEpisodes(t, f, want)
	assertRises(t, f,
		"the floor of the last two reported sweep starts, 97.0% and 97.0%, is 97.0%, 11.0 points above the 86.0%",
		"the floor of the last two reported sweep starts, 91.0% and 92.0%, is 91.0%, 5.0 points above the 86.0%",
	)
}

func TestASweepTheSettingsStoppedNeitherAnchorsNorPairs(t *testing.T) {
	t.Parallel()
	pause := func(percent float64) []float64 { return slices.Repeat([]float64{percent}, volumeQuietIntervals) }
	f := newTrimFixture(t, 0)
	for _, root := range f.roots {
		if root.Entry == ImmediateChildren {
			mkdirFixture(t, filepath.Join(root.Path, "tool-fresh"))
		}
	}
	f.useVolume(script(slices.Concat(
		[]float64{85},
		[]float64{90},
		pause(90),
		[]float64{90},
		pause(90),
		[]float64{97},
		[]float64{95},
		pause(95),
		[]float64{95, 95},
	)...))
	f.setSettings(trimSettings())
	var stopping atomic.Bool
	f.clock.setHook(func(*fakeClock) {
		if stopping.CompareAndSwap(true, false) {
			f.setSettings(nil)
		}
	})
	f.start(f.trimmer())
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the interval loop to start", func() bool { return f.logged("started:") == 1 })

	stopped := func() {
		t.Helper()
		waited, started := f.logged("no settings are in force, so the trimmer stays off"), f.logged("started:")
		stopping.Store(true)
		f.tick("the settings stopped the trimmer")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to wait for settings it can run", func() bool {
			return f.logged("no settings are in force, so the trimmer stays off") == waited+1
		})
		f.setSettings(trimSettings())
		offerSettingsTicksUntil(t, f, "the interval loop to start again", func() bool { return f.logged("started:") == started+1 })
	}
	reported := func(pauses int) {
		t.Helper()
		f.tick("the sweep ended:")
		for range pauses {
			f.tick("no sweep for another")
		}
	}
	stopped()
	reported(volumeQuietIntervals)
	reported(volumeQuietIntervals)
	stopped()
	reported(volumeQuietIntervals)
	reported(0)
	if t.Failed() {
		t.FailNow()
	}
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the last sweep's report", func() bool { return len(f.reports()) == 4 })

	assertReportEpisodes(t, f, []reportEpisode{
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{2, shimwire.VolumeEpisodeRise},
	})
	assertRises(t, f, "the floor of the last two reported sweep starts, 95.0% and 95.0%, is 95.0%, 5.0 points above the 90.0%")
	if said := f.logged("the settings stopped the trimmer"); said != 2 {
		t.Errorf("the settings stopped %d sweeps, want the two the case stopped: %q", said, f.linesWritten())
	}
}

func TestASweepTheSettingsStoppedRightAfterARecoveryNeitherAnchorsNorPairs(t *testing.T) {
	t.Parallel()
	pause := func(percent float64) []float64 { return slices.Repeat([]float64{percent}, volumeQuietIntervals) }
	f := newTrimFixture(t, 0)
	for _, root := range f.roots {
		if root.Entry == ImmediateChildren {
			mkdirFixture(t, filepath.Join(root.Path, "tool-fresh"))
		}
	}
	f.useVolume(script(slices.Concat(
		[]float64{86},
		pause(86),
		[]float64{65},
		[]float64{86},
		[]float64{91},
		pause(91),
		[]float64{91, 91},
	)...))
	f.setSettings(trimSettings())
	var stopping atomic.Bool
	f.clock.setHook(func(*fakeClock) {
		if stopping.CompareAndSwap(true, false) {
			f.setSettings(nil)
		}
	})
	f.start(f.trimmer())
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the interval loop to start", func() bool { return f.logged("started:") == 1 })

	f.tick("the sweep ended:")
	for range volumeQuietIntervals {
		f.tick("no sweep for another")
	}
	f.tick("nothing to sweep")
	if recovered := f.logged("episode 2 (" + shimwire.VolumeEpisodeRecovery + "): the volume fell to 65.0%"); recovered != 1 {
		t.Fatalf("the reading of 65%% after the pause raised %d recoveries, want the one the case stops the next sweep after: %q", recovered, f.linesWritten())
	}

	waited, started := f.logged("no settings are in force, so the trimmer stays off"), f.logged("started:")
	stopping.Store(true)
	f.tick("the settings stopped the trimmer")
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to wait for settings it can run", func() bool {
		return f.logged("no settings are in force, so the trimmer stays off") == waited+1
	})
	f.setSettings(trimSettings())
	offerSettingsTicksUntil(t, f, "the interval loop to start again", func() bool { return f.logged("started:") == started+1 })

	f.tick("the sweep ended:")
	for range volumeQuietIntervals {
		f.tick("no sweep for another")
	}
	f.tick("the sweep ended:")
	if t.Failed() {
		t.FailNow()
	}
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the last sweep's report", func() bool { return len(f.reports()) == 3 })

	assertReportEpisodes(t, f, []reportEpisode{
		{1, shimwire.VolumeEpisodeFirst},
		{2, shimwire.VolumeEpisodeRecovery},
		{2, shimwire.VolumeEpisodeRecovery},
	})
	assertRises(t, f)
	if said := f.logged("the settings stopped the trimmer"); said != 1 {
		t.Errorf("the settings stopped %d sweeps, want the one the case stopped: %q", said, f.linesWritten())
	}
}

func TestASweepThatReachedTheLowMarkNeitherAnchorsNorPairs(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	var mu sync.Mutex
	level := 86.0
	sweepReads := map[int]float64{}
	f.useVolume(func(call int) volumeUsage {
		mu.Lock()
		defer mu.Unlock()
		if reading, ok := sweepReads[call]; ok {
			return usageAt(reading)
		}
		return usageAt(level)
	})
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	at := func(reading float64, ends string) {
		t.Helper()
		mu.Lock()
		level = reading
		mu.Unlock()
		f.tick(ends)
		if t.Failed() {
			t.FailNow()
		}
	}
	reported := func(start float64, pauses int) {
		t.Helper()
		at(start, "the sweep ended")
		for range pauses {
			at(start, "no sweep for another")
		}
	}
	reported(86, volumeQuietIntervals)
	reported(91, volumeQuietIntervals)

	for _, root := range f.roots {
		if root.Entry == ImmediateChildren {
			for n := range 5 {
				f.addTree(filepath.Join(root.Path, fmt.Sprintf("late-%d", n)), root.Entry)
			}
			break
		}
	}
	mu.Lock()
	next := f.readCount() + 1
	sweepReads[next], sweepReads[next+1] = 91, 69.9
	mu.Unlock()
	before := len(f.reports())
	at(91, "the sweep ended")
	if got := len(f.reports()); got != before {
		t.Fatalf("the sweep that left the volume at 69.9%% sent %d reports, want none: it ended below the low mark", got-before)
	}
	if recovered := f.logged("(" + shimwire.VolumeEpisodeRecovery + "): the volume fell to 69.9%"); recovered != 1 {
		t.Fatalf("the sweep that left the volume at 69.9%% raised %d recoveries, want one: %q", recovered, f.linesWritten())
	}

	reported(96, volumeQuietIntervals)
	reported(96, 0)
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the last sweep's report", func() bool { return len(f.reports()) == before+2 })

	assertReportEpisodes(t, f, []reportEpisode{
		{1, shimwire.VolumeEpisodeFirst},
		{1, shimwire.VolumeEpisodeFirst},
		{2, shimwire.VolumeEpisodeRecovery},
		{2, shimwire.VolumeEpisodeRecovery},
	})
	assertRises(t, f)
}

func TestASweepWhoseReportPanicsHasBeenReadForARise(t *testing.T) {
	t.Parallel()
	const fell = "the report's bound fell over"
	f := newTrimFixture(t, 0)
	f.useVolume(sweepStarts(86, 91, 92))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	var bounds atomic.Int32
	previous := tr.boundReport
	tr.boundReport = func(report shimwire.LauncherVolumeReport) shimwire.LauncherVolumeReport {
		if bounds.Add(1) <= 2 {
			panic(fell)
		}
		return previous(report)
	}
	f.start(tr)

	sweepsAndPauses(f, 3)

	assertReportEpisodes(t, f, []reportEpisode{
		{2, shimwire.VolumeEpisodeRise},
	})
	assertRises(t, f, "the floor of the last two reported sweep starts, 91.0% and 92.0%, is 91.0%, 5.0 points above the 86.0%")
	if faults := f.reports()[0].Faults; len(faults) != 2 || !strings.HasPrefix(faults[0], fell) || !strings.HasPrefix(faults[1], fell) {
		t.Errorf("the report carries the faults %q, want the two panics of the reports before it", faults)
	}
}

func TestATrimmerStartedAfreshCarriesAnIdentifierOfItsOwn(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	set := *trimSettings()
	var ids []string
	for range 2 {
		tr := f.trimmer()
		tr.tick(context.Background(), &set)
		ids = append(ids, tr.id)
	}
	reports := f.reports()
	if len(reports) != 2 {
		t.Fatalf("the two trimmers sent %d reports, want one each", len(reports))
	}
	for at, report := range reports {
		if report.Trimmer != ids[at] || len(ids[at]) != 32 {
			t.Errorf("trimmer %d is %q and its report names %q, want its own identifier of 32 hex characters (randomID)", at+1, ids[at], report.Trimmer)
		}
	}
	if ids[0] == ids[1] {
		t.Errorf("two trimmers started afresh carry the one identifier %q, want one of its own each: the daemon would count the second's episodes against the first's three notices", ids[0])
	}
}

func TestTheRisesAboveAHighMarkOf84AreThreeTheRoomRoundedDown(t *testing.T) {
	t.Parallel()
	const high = 84
	starts := []float64{high, 89, 89, 94, 94, 99, 99, 100, 100, 100}
	f := newTrimFixture(t, 0)
	f.useVolume(sweepStarts(starts...))
	f.setSettings(&shimwire.LauncherVolumeTrim{HighPercent: high, LowPercent: 70, MinAgeMinutes: 30, IntervalSeconds: 30})
	f.start(f.trimmer())

	sweepsAndPauses(f, len(starts))

	assertRises(t, f,
		"the floor of the last two reported sweep starts, 89.0% and 89.0%, is 89.0%, 5.0 points above the 84.0%",
		"the floor of the last two reported sweep starts, 94.0% and 94.0%, is 94.0%, 5.0 points above the 89.0%",
		"the floor of the last two reported sweep starts, 99.0% and 99.0%, is 99.0%, 5.0 points above the 94.0%",
	)
	reports := f.reports()
	if last := reports[len(reports)-1]; last.Episode != 4 || last.RaisedBy != shimwire.VolumeEpisodeRise {
		t.Errorf("the last report carries episode %d (%s), want episode 4 (%s): the first and three rises", last.Episode, last.RaisedBy, shimwire.VolumeEpisodeRise)
	}
}

func TestASweepThatBringsTheVolumeBelowTheLowMarkEndsTheEpisode(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	var mu sync.Mutex
	level := 86.0
	sweepReads := map[int]float64{}
	f.useVolume(func(call int) volumeUsage {
		mu.Lock()
		defer mu.Unlock()
		if reading, ok := sweepReads[call]; ok {
			return usageAt(reading)
		}
		return usageAt(level)
	})
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	at := func(reading float64, ends string) {
		t.Helper()
		mu.Lock()
		level = reading
		mu.Unlock()
		f.tick(ends)
		if t.Failed() {
			t.FailNow()
		}
	}
	for _, start := range []float64{86, 91, 91} {
		at(start, "the sweep ended")
		for range volumeQuietIntervals {
			at(start, "no sweep for another")
		}
	}
	before := f.reports()
	if last := before[len(before)-1]; last.Episode != 2 || last.RaisedBy != shimwire.VolumeEpisodeRise {
		t.Fatalf("the sweeps from 86%%, 91%% and 91%% left the trimmer in episode %d (%s), want 2 (%s); the reports were %q",
			last.Episode, last.RaisedBy, shimwire.VolumeEpisodeRise, reportsSeen(f))
	}

	for _, root := range f.roots {
		if root.Entry == ImmediateChildren {
			for n := range 5 {
				f.addTree(filepath.Join(root.Path, fmt.Sprintf("late-%d", n)), root.Entry)
			}
			break
		}
	}
	mu.Lock()
	next := f.readCount() + 1
	sweepReads[next], sweepReads[next+1] = 97, 69.9
	mu.Unlock()
	at(97, "the sweep ended")
	if got := len(f.reports()); got != len(before) {
		t.Fatalf("the sweep that left the volume at 69.9%% sent %d reports, want none: it ended below the low mark", got-len(before))
	}
	at(70.2, "nothing to sweep")
	at(78, "nothing to sweep")
	at(86, "the sweep ended")

	reports := f.reports()
	if len(reports) != len(before)+1 {
		t.Fatalf("the sweep from 86%% of the second fill sent %d reports, want one", len(reports)-len(before))
	}
	if refill := reports[len(reports)-1]; refill.Episode <= 2 || refill.RaisedBy != shimwire.VolumeEpisodeRecovery {
		t.Errorf("the second fill's first report carries episode %d (%s), want a new episode raised by %q: the sweep before it left the volume at 69.9%%, below the low mark, and the episode it was in is over; the reports were %q",
			refill.Episode, refill.RaisedBy, shimwire.VolumeEpisodeRecovery, reportsSeen(f))
	}
}

func TestASweepThatEndsExactlyAtTheLowMarkEndsTheEpisode(t *testing.T) {
	t.Parallel()
	if mark := usageAt(70).Percent(); mark != 70 {
		t.Fatalf("the fixture reads 70%% as %v, want exactly the low mark 70: the case would not stand on the boundary", mark)
	}
	f := newTrimFixture(t, 0)
	var mu sync.Mutex
	level := 86.0
	sweepReads := map[int]float64{}
	f.useVolume(func(call int) volumeUsage {
		mu.Lock()
		defer mu.Unlock()
		if reading, ok := sweepReads[call]; ok {
			return usageAt(reading)
		}
		return usageAt(level)
	})
	f.setSettings(trimSettings())
	f.start(f.trimmer())

	at := func(reading float64, ends string) {
		t.Helper()
		mu.Lock()
		level = reading
		mu.Unlock()
		f.tick(ends)
		if t.Failed() {
			t.FailNow()
		}
	}
	for _, start := range []float64{86, 91, 91} {
		at(start, "the sweep ended")
		for range volumeQuietIntervals {
			at(start, "no sweep for another")
		}
	}
	before := f.reports()
	if last := before[len(before)-1]; last.Episode != 2 || last.RaisedBy != shimwire.VolumeEpisodeRise {
		t.Fatalf("the sweeps from 86%%, 91%% and 91%% left the trimmer in episode %d (%s), want 2 (%s); the reports were %q",
			last.Episode, last.RaisedBy, shimwire.VolumeEpisodeRise, reportsSeen(f))
	}

	for _, root := range f.roots {
		if root.Entry == ImmediateChildren {
			for n := range 5 {
				f.addTree(filepath.Join(root.Path, fmt.Sprintf("late-%d", n)), root.Entry)
			}
			break
		}
	}
	mu.Lock()
	next := f.readCount() + 1
	sweepReads[next], sweepReads[next+1] = 97, 70.0
	mu.Unlock()
	at(97, "the sweep ended")
	if got := len(f.reports()); got != len(before) {
		t.Fatalf("the sweep that left the volume at 70.0%% sent %d reports, want none: it ended at the low mark", got-len(before))
	}
	at(70.2, "nothing to sweep")
	at(78, "nothing to sweep")
	at(86, "the sweep ended")

	reports := f.reports()
	if len(reports) != len(before)+1 {
		t.Fatalf("the sweep from 86%% of the second fill sent %d reports, want one", len(reports)-len(before))
	}
	if refill := reports[len(reports)-1]; refill.Episode <= 2 || refill.RaisedBy != shimwire.VolumeEpisodeRecovery {
		t.Errorf("the second fill's first report carries episode %d (%s), want a new episode raised by %q: the sweep before it left the volume at 70.0%%, at the low mark, and the episode it was in is over; the reports were %q",
			refill.Episode, refill.RaisedBy, shimwire.VolumeEpisodeRecovery, reportsSeen(f))
	}
}

func TestAnIntervalReadingAtTheLowMarkIsARecoveryAndOneATenthAboveItIsNot(t *testing.T) {
	t.Parallel()
	for _, side := range []struct {
		name    string
		reading float64
		want    reportEpisode
	}{
		{"exactly at the low mark", 70.0, reportEpisode{2, shimwire.VolumeEpisodeRecovery}},
		{"a tenth above the low mark", 70.1, reportEpisode{1, shimwire.VolumeEpisodeFirst}},
	} {
		t.Run(side.name, func(t *testing.T) {
			if percent := usageAt(side.reading).Percent(); (side.reading == 70 && percent != 70) || (side.reading != 70 && percent <= 70) {
				t.Fatalf("the fixture reads %v%% as %v, which is not the side of the low mark 70 this case stands on", side.reading, percent)
			}
			f := newTrimFixture(t, 1)
			root := f.roots[0]
			added := 0
			f.setOnRead(func(int) {
				added++
				f.addTree(filepath.Join(root.Path, fmt.Sprintf("go-build7%08d", added)), root.Entry)
			})
			f.useVolume(script(
				90, 88.5,
				side.reading,
				90, 88.5,
			))
			f.setSettings(trimSettings())
			f.start(f.trimmer())

			for at, ends := range []string{"the sweep ended", "nothing to sweep", "the sweep ended"} {
				f.tick(ends)
				if t.Failed() {
					t.Fatalf("the case stopped at interval %d", at+1)
				}
			}

			assertReportEpisodes(t, f, []reportEpisode{{1, shimwire.VolumeEpisodeFirst}, side.want})
			if recoveries := f.logged("(" + shimwire.VolumeEpisodeRecovery + ")"); recoveries != side.want.episode-1 {
				t.Errorf("the reading of %.1f%% raised %d recoveries, want %d; the trimmer wrote %q",
					side.reading, recoveries, side.want.episode-1, f.linesWritten())
			}
		})
	}
}

func TestAnIntervalReadingAtTheHighMarkSweepsAndRaisesTheFirstEpisodeAndOneAByteUnderItDoesNot(t *testing.T) {
	t.Parallel()
	under := percentBytes(85) - 1
	aByteUnder := volumeUsage{UsedBytes: under, AvailableBytes: fixtureVolumeBytes - under}
	if at, below := usageAt(85).Percent(), aByteUnder.Percent(); at != 85 || below >= 85 {
		t.Fatalf("the fixture reads the high mark 85%% as %v and a byte under it as %v, which are not the two sides of the mark this case stands on", at, below)
	}
	for _, side := range []struct {
		name     string
		readings []volumeUsage
		reads    int
		episode  int
		raisedBy string
		recovery bool
	}{
		{"exactly at the high mark", []volumeUsage{usageAt(85), usageAt(84.6), usageAt(70)}, 2, 1, shimwire.VolumeEpisodeFirst, true},
		{"a byte under the high mark", []volumeUsage{aByteUnder, usageAt(70)}, 1, 0, "", false},
	} {
		t.Run(side.name, func(t *testing.T) {
			percent := side.readings[0].Percent()
			f := newTrimFixture(t, 1)
			f.useVolume(func(call int) volumeUsage { return side.readings[min(call, len(side.readings))-1] })
			set := *trimSettings()
			f.setSettings(&set)
			tr := f.trimmer()

			if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
				t.Fatalf("the interval ended the trimmer (%v), want it to go on", ending)
			}

			swept := side.episode == 1
			if reads := f.readCount(); reads != side.reads {
				t.Errorf("the interval reading %v%% read the volume %d times, want %d", percent, reads, side.reads)
			}
			if gone := len(f.gone()); (swept && gone != len(f.entries)) || (!swept && gone != 0) {
				t.Errorf("the interval reading %v%% deleted %d of the %d entries, want every one where it sweeps and none where it does not; the trimmer wrote %q",
					percent, gone, len(f.entries), f.linesWritten())
			}
			if tr.episode != side.episode || tr.raisedBy != side.raisedBy {
				t.Errorf("the interval reading %v%% left the trimmer in episode %d raised by %q, want %d raised by %q; the trimmer wrote %q",
					percent, tr.episode, tr.raisedBy, side.episode, side.raisedBy, f.linesWritten())
			}
			var want []reportEpisode
			if swept {
				want = []reportEpisode{{1, shimwire.VolumeEpisodeFirst}}
			}
			assertReportEpisodes(t, f, want)

			if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
				t.Fatalf("the second interval ended the trimmer (%v), want it to go on", ending)
			}
			episode, raisedBy := side.episode, side.raisedBy
			if side.recovery {
				episode, raisedBy = side.episode+1, shimwire.VolumeEpisodeRecovery
			}
			if tr.episode != episode || tr.raisedBy != raisedBy {
				t.Errorf("the reading at the low mark after the interval reading %v%% left the trimmer in episode %d raised by %q, want %d raised by %q: a reading at the high mark is a reading above it, which the low mark after it recovers from; the trimmer wrote %q",
					percent, tr.episode, tr.raisedBy, episode, raisedBy, f.linesWritten())
			}
			f.assertProtected()
			f.assertPrefixed()
		})
	}

	t.Run("a byte under the high mark and exactly at it after a recovery", func(t *testing.T) {
		f := newTrimFixture(t, 0)
		tr := f.trimmer()
		set := *trimSettings()
		for at, step := range []struct {
			reading  volumeUsage
			episode  int
			raisedBy string
		}{
			{usageAt(90), 1, shimwire.VolumeEpisodeFirst},
			{usageAt(70), 2, shimwire.VolumeEpisodeRecovery},
			{aByteUnder, 2, shimwire.VolumeEpisodeRecovery},
			{usageAt(70), 2, shimwire.VolumeEpisodeRecovery},
			{usageAt(85), 2, shimwire.VolumeEpisodeRecovery},
			{usageAt(70), 3, shimwire.VolumeEpisodeRecovery},
		} {
			tr.episodeOf(step.reading.Percent(), set)
			if tr.episode != step.episode || tr.raisedBy != step.raisedBy {
				t.Fatalf("reading %d, %v%%, left the trimmer in episode %d raised by %q, want %d raised by %q; the trimmer wrote %q",
					at+1, step.reading.Percent(), tr.episode, tr.raisedBy, step.episode, step.raisedBy, f.linesWritten())
			}
		}
		f.assertPrefixed()
	})
}

func TestASweepReadingAByteAboveTheLowMarkGoesOnAndReportsWhereItEnds(t *testing.T) {
	t.Parallel()
	const entries = 150
	above := percentBytes(70) + 1
	aByteAbove := volumeUsage{UsedBytes: above, AvailableBytes: fixtureVolumeBytes - above}
	if percent := aByteAbove.Percent(); percent <= 70 {
		t.Fatalf("the fixture reads a byte above 70%% as %v, which is not above the low mark 70 this case stands over", percent)
	}
	f := newTrimFixture(t, 0)
	root := f.roots[3]
	for at := range entries {
		f.addTree(filepath.Join(root.Path, fmt.Sprintf("tool-%03d", at)), root.Entry)
	}
	f.useVolume(func(int) volumeUsage { return aByteAbove })
	f.setSettings(trimSettings())

	out := f.trimmer().sweep(context.Background(), *trimSettings(), usageAt(90))

	if out.deletions != entries || strings.Contains(out.reason, "low mark") {
		t.Errorf("the sweep deleted %d of %d entries and stopped because %q, want every one deleted: a reading a byte above the low mark is no reason to stop",
			out.deletions, entries, out.reason)
	}
	if reads := f.readCount(); reads != 2 {
		t.Errorf("the sweep read the volume %d times, want 2: after its hundredth deletion and at its end", reads)
	}
	if !out.report {
		t.Errorf("the sweep that ended at %v%%, a byte above the low mark, asks for no report, want one: R4 has a sweep that ends above the low mark send one", out.last.Percent())
	}
}

func TestAReadingAByteAboveTheLowMarkIsNoRecoveryAndOneAtItIs(t *testing.T) {
	t.Parallel()
	above := percentBytes(70) + 1
	aByteAbove := volumeUsage{UsedBytes: above, AvailableBytes: fixtureVolumeBytes - above}
	if at, over := usageAt(70).Percent(), aByteAbove.Percent(); at != 70 || over <= 70 {
		t.Fatalf("the fixture reads the low mark 70%% as %v and a byte above it as %v, which are not the two sides of the mark this case stands on", at, over)
	}
	f := newTrimFixture(t, 0)
	tr := f.trimmer()
	set := *trimSettings()
	for at, step := range []struct {
		reading  volumeUsage
		episode  int
		raisedBy string
	}{
		{usageAt(90), 1, shimwire.VolumeEpisodeFirst},
		{aByteAbove, 1, shimwire.VolumeEpisodeFirst},
		{usageAt(70), 2, shimwire.VolumeEpisodeRecovery},
	} {
		tr.episodeOf(step.reading.Percent(), set)
		if tr.episode != step.episode || tr.raisedBy != step.raisedBy {
			t.Fatalf("reading %d, %v%%, left the trimmer in episode %d raised by %q, want %d raised by %q; the trimmer wrote %q",
				at+1, step.reading.Percent(), tr.episode, tr.raisedBy, step.episode, step.raisedBy, f.linesWritten())
		}
	}
	f.assertPrefixed()
}

func sweepsAndPauses(f *trimFixture, count int) {
	f.t.Helper()
	for sweep := range count {
		f.tick("the sweep ended")
		for range volumeQuietIntervals {
			f.tick("no sweep for another")
		}
		if f.t.Failed() {
			f.t.Fatalf("the case stopped at sweep %d", sweep+1)
		}
	}
}

type reportEpisode struct {
	episode  int
	raisedBy string
}

func assertReportEpisodes(t *testing.T, f *trimFixture, want []reportEpisode) {
	t.Helper()
	reports := f.reports()
	if len(reports) != len(want) {
		t.Fatalf("the trimmer sent %d reports, want %d, one per sweep that ended above the low mark: %+v", len(reports), len(want), reports)
	}
	for at, report := range reports {
		if report.Episode != want[at].episode || report.RaisedBy != want[at].raisedBy {
			t.Errorf("report %d carries episode %d raised by %q, want %d by %q",
				at+1, report.Episode, report.RaisedBy, want[at].episode, want[at].raisedBy)
		}
	}
}

func assertOneRise(t *testing.T, f *trimFixture, says ...string) {
	t.Helper()
	if raised := f.logged("episode "); raised != 2 {
		t.Errorf("the trimmer raised the episode %d times, want twice, the first episode and one rise; it wrote %q", raised, f.linesWritten())
	}
	var rises []string
	for _, line := range f.linesWritten() {
		if strings.Contains(line, "("+shimwire.VolumeEpisodeRise+")") {
			rises = append(rises, line)
		}
	}
	if len(rises) != 1 {
		t.Fatalf("the trimmer wrote %d lines raising a rise, want one: %q", len(rises), rises)
	}
	for _, want := range says {
		if !strings.Contains(rises[0], want) {
			t.Errorf("the rise was raised by the line %q, want it to hold %q", rises[0], want)
		}
	}
}

func assertRises(t *testing.T, f *trimFixture, want ...string) {
	t.Helper()
	var rises []string
	for _, line := range f.linesWritten() {
		if strings.Contains(line, "("+shimwire.VolumeEpisodeRise+")") {
			rises = append(rises, line)
		}
	}
	if len(rises) != len(want) {
		t.Fatalf("the trimmer wrote %d lines raising a rise, want %d: %q", len(rises), len(want), rises)
	}
	for at, says := range want {
		if !strings.Contains(rises[at], says) {
			t.Errorf("rise %d was raised by the line %q, want it to hold %q", at+1, rises[at], says)
		}
	}
}

func sweepStarts(starts ...float64) func(int) volumeUsage {
	return func(interval int) volumeUsage {
		sweep := min((interval-1)/(1+volumeQuietIntervals), len(starts)-1)
		if (interval-1)%(1+volumeQuietIntervals) == 0 || sweep == len(starts)-1 {
			return usageAt(starts[sweep])
		}
		return usageAt(min(starts[sweep], starts[sweep+1]))
	}
}

type episodeFirst struct {
	report   int
	percent  float64
	raisedBy string
}

func firstReports(f *trimFixture) []episodeFirst {
	var firsts []episodeFirst
	seen := map[int]bool{}
	for at, report := range f.reports() {
		if seen[report.Episode] {
			continue
		}
		seen[report.Episode] = true
		firsts = append(firsts, episodeFirst{at, reportPercent(report), report.RaisedBy})
	}
	return firsts
}

func reportsSeen(f *trimFixture) []string {
	var seen []string
	for _, report := range f.reports() {
		seen = append(seen, fmt.Sprintf("episode %d (%s) at %.1f%%", report.Episode, report.RaisedBy, reportPercent(report)))
	}
	return seen
}

func reportPercent(report shimwire.LauncherVolumeReport) float64 {
	return 100 * float64(report.UsedBytes) / float64(report.UsedBytes+report.FreeBytes)
}

func TestOneReportPerSweepThatEndsAboveTheLowMarkAndNoneWhenItReachesIt(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 10)
	f.useVolume(f.modelled(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	f.start(tr)

	f.tick("the sweep ended")
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the report of the sweep", func() bool { return len(f.reports()) == 1 })
	report := f.reports()[0]
	switch {
	case report.Trimmer != tr.id || report.Trimmer == "":
		t.Errorf("the report names the trimmer %q, want the identifier %q minted for this launcher process", report.Trimmer, tr.id)
	case report.Episode != 1 || report.RaisedBy != shimwire.VolumeEpisodeFirst:
		t.Errorf("the report carries episode %d raised by %q, want the first episode", report.Episode, report.RaisedBy)
	case report.UsedBytes != int64(percentBytes(86)):
		t.Errorf("the report carries %d used bytes, want the %d of the sweep's last reading", report.UsedBytes, percentBytes(86))
	case report.FreeBytes != int64(fixtureVolumeBytes-percentBytes(86)):
		t.Errorf("the report carries %d free bytes, want the %d of the sweep's last reading", report.FreeBytes, fixtureVolumeBytes-percentBytes(86))
	case report.FreedBytes != int64(percentBytes(90)-percentBytes(86)):
		t.Errorf("the report carries %d freed bytes, want the %d between the sweep's first reading and its last", report.FreedBytes, percentBytes(90)-percentBytes(86))
	case report.StopReason == "":
		t.Error("the report says nothing about why the sweep stopped")
	case len(report.Sizes) == 0:
		t.Error("the report carries no sizes, want the walk's")
	case report.SizesAt.IsZero():
		t.Error("the report carries no time for its sizes")
	case report.SwitchedOff || len(report.Faults) != 0:
		t.Errorf("the report of a sweep that ran carries faults %v and switched-off %t, want neither", report.Faults, report.SwitchedOff)
	}
	if err := report.Validate(); err != nil {
		t.Errorf("the daemon would refuse this report: %v", err)
	}
	for _, size := range report.Sizes {
		if !strings.HasPrefix(size.Path, f.root) {
			t.Errorf("the report carries a size for %s, outside the volume %s it measured", size.Path, f.root)
		}
	}

	t.Run("a sweep that reaches the low mark sends none", func(t *testing.T) {
		f := newTrimFixture(t, 80)
		f.useVolume(f.modelled(90))
		f.setSettings(trimSettings())
		tr := f.trimmer()
		f.start(tr)

		f.tick("the sweep ended")
		if f.logged("back at the low mark") != 1 {
			t.Fatalf("the sweep did not reach the low mark; the trimmer wrote %q", f.linesWritten())
		}
		if reports := f.reports(); len(reports) != 0 {
			t.Errorf("the trimmer sent %d reports for a sweep that reached the low mark, want none: %+v", len(reports), reports)
		}
	})
}

func TestTheLineOfASweepTheRolesOutwroteSaysTheVolumeGrew(t *testing.T) {
	t.Parallel()
	const grown = fixtureVolumeBytes / 200
	f := newTrimFixture(t, 10)
	f.useVolume(func(call int) volumeUsage {
		used := percentBytes(90)
		if call > 1 {
			used += grown
		}
		return volumeUsage{UsedBytes: used, AvailableBytes: fixtureVolumeBytes - used}
	})
	f.setSettings(trimSettings())
	tr := f.trimmer()
	f.start(tr)

	f.tick("no new sweep for the next")
	for _, want := range []string{
		fmt.Sprintf("entries deleted, the volume grew by %d B while the sweep ran, leaving the volume at", grown),
		fmt.Sprintf("the volume grew by 0.50 points while the sweep ran, so the sweep freed under 1: no new sweep for the next %d intervals", volumeQuietIntervals),
	} {
		if said := f.logged(want); said != 1 {
			t.Errorf("the trimmer wrote %d lines saying %q, want one: %q", said, want, f.linesWritten())
		}
	}
	if said := f.logged(fmt.Sprintf("-%d", grown)) + f.logged("B freed") + f.logged("freed -"); said != 0 {
		t.Errorf("the trimmer wrote %d lines of bytes or points freed by a sweep that freed none: %q", said, f.linesWritten())
	}
}

func TestASweepThatFreedNothingSaysSoAndOneTheVolumeGrewAByteUnderSaysThat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		grown uint64
		want  []string
	}{
		{"freed nothing", 0, []string{
			"4 entries deleted, 0 B freed, leaving the volume at",
			"the sweep freed 0.00 points of the volume, under 1: no new sweep for the next",
		}},
		{"grew by a byte", 1, []string{
			"4 entries deleted, the volume grew by 1 B while the sweep ran, leaving the volume at",
			"the volume grew by 0.00 points while the sweep ran, so the sweep freed under 1: no new sweep for the next",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrimFixture(t, 1)
			f.useVolume(func(call int) volumeUsage {
				used := percentBytes(90)
				if call > 1 {
					used += tc.grown
				}
				return volumeUsage{UsedBytes: used, AvailableBytes: fixtureVolumeBytes - used}
			})
			set := *trimSettings()
			f.setSettings(&set)
			tr := f.trimmer()

			tr.tick(context.Background(), &set)

			for _, want := range tc.want {
				if said := f.logged(want); said != 1 {
					t.Errorf("the trimmer wrote %d lines saying %q, want one: %q", said, want, f.linesWritten())
				}
			}
		})
	}
}

func TestTheTrimmerHoldsAReportItsSendRefused(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 25)
	f.useVolume(f.modelled(90))
	f.setSettings(trimSettings())
	f.refuseSends(errors.New("the bound connection is gone"))
	tr := f.trimmer()
	f.start(tr)

	f.tick("the sweep ended")
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to hold the report its send refused", func() bool {
		return f.logged("holding it for the next attempt") == 1
	})
	if reports := f.reports(); len(reports) != 0 {
		t.Fatalf("the trimmer sent %d reports although every send was refused: %+v", len(reports), reports)
	}

	f.refuseSends(nil)
	f.tick("nothing to sweep")
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the held report to be sent on the next attempt", func() bool { return len(f.reports()) == 1 })
	if report := f.reports()[0]; report.FreedBytes != int64(percentBytes(90)-percentBytes(80)) {
		t.Errorf("the report that got across carries %d freed bytes, want the %d of the sweep that was held", report.FreedBytes, percentBytes(90)-percentBytes(80))
	}

	t.Run("settings that stop the trimmer discard a held report", func(t *testing.T) {
		f := newTrimFixture(t, 25)
		f.useVolume(f.modelled(90))
		f.setSettings(trimSettings())
		f.refuseSends(errors.New("the bound connection is gone"))
		tr := f.trimmer()
		_, done := f.start(tr)

		f.tick("the sweep ended")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to hold the report its send refused", func() bool {
			return f.logged("holding it for the next attempt") == 1
		})
		f.refuseSends(nil)
		f.setSettings(nil)
		f.tick("discarded")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to wait for settings it can run", func() bool {
			return f.logged("no settings are in force, so the trimmer stays off until the daemon sends settings it can run") == 1
		})
		select {
		case <-done:
			t.Fatal("run returned when the settings went away, want it waiting for them to come back: the pod keeps its trimmer for the life of the pod")
		default:
		}
		if reports := f.reports(); len(reports) != 0 {
			t.Errorf("the trimmer sent %d reports after being stopped, want the held one discarded: %+v", len(reports), reports)
		}
		if tr.held != nil {
			t.Errorf("the trimmer still holds a report after being stopped: %+v", tr.held)
		}
	})
}

func TestAReportThatReplacesAHeldOneCarriesItsFaultsAndRefusedReads(t *testing.T) {
	t.Parallel()
	const (
		refusedA = "process 7: /proc/7/fd: permission denied"
		refusedB = "process 8: /proc/8/fd: permission denied"
	)
	f := newTrimFixture(t, 1)
	tr := f.trimmer()
	tr.episode, tr.raisedBy = 1, shimwire.VolumeEpisodeFirst
	f.refuseSends(errors.New("the bound connection is gone"))

	tr.fault("a panic of A's interval", []byte("goroutine 1 [running]:\nA's stack"))
	tr.carryRefused([]string{refusedA})
	tr.deliver(tr.report(context.Background(), sweepOutcome{reason: "A"}))
	tr.carryRefused([]string{refusedB, refusedA})
	tr.deliver(tr.report(context.Background(), sweepOutcome{reason: "B"}))
	if tr.held == nil || tr.held.StopReason != "B" {
		t.Fatalf("the trimmer holds %+v after two failed sends, want report B in place of A", tr.held)
	}
	if f.logged("holding it for the next attempt") != 1 || f.logged("it replaces the held report, taking in that report's 1 recovered faults and 1 refused /proc reads with its own, each kept or counted under the report's bound") != 1 {
		t.Errorf("the trimmer wrote %q, want A held once and B said to replace it with A's fault and refused read", f.linesWritten())
	}
	if flushed := f.logged("the held report could not be sent either"); flushed != 1 || f.logged("either (the bound connection is gone); holding it for the next attempt") != 0 {
		t.Errorf("the trimmer wrote %q, want A's failed flush said once and not as a report held for the next attempt", f.linesWritten())
	}

	f.refuseSends(nil)
	tr.flush()
	sent := f.reports()
	if len(sent) != 1 {
		t.Fatalf("the trimmer sent %d reports once the connection took them, want B alone: %+v", len(sent), sent)
	}
	report := sent[0]
	if report.StopReason != "B" {
		t.Errorf("the report sent stopped because %q, want B's", report.StopReason)
	}
	if len(report.Faults) != 1 || !strings.HasPrefix(report.Faults[0], "a panic of A's interval") || report.FaultsOmitted != 0 {
		t.Errorf("the report sent carries faults %q and %d left out, want the one fault A carried", report.Faults, report.FaultsOmitted)
	}
	if want := []string{refusedA, refusedB}; !slices.Equal(report.RefusedReads, want) || report.RefusedReadsOmitted != 0 {
		t.Errorf("the report sent names the refused reads %q and %d left out, want %q: A's first, then B's own, and A's once though B met it again", report.RefusedReads, report.RefusedReadsOmitted, want)
	}
	if err := report.Validate(); err != nil {
		t.Errorf("the daemon would refuse the report sent: %v", err)
	}
	if tr.held != nil {
		t.Errorf("the trimmer still holds %+v after the connection took it", tr.held)
	}
}

func TestAReportWhoseBoundPanicsLeavesWhatItCarriesForTheNext(t *testing.T) {
	t.Parallel()
	const refused = "process 7: /proc/7/fd: permission denied"
	f := newTrimFixture(t, 10)
	f.useVolume(f.modelled(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	set := *trimSettings()
	tr.fault("a panic of an earlier interval", []byte("goroutine 1 [running]:\nan earlier stack"))
	tr.carryRefused([]string{refused})

	previous := tr.boundReport
	tr.boundReport = func(shimwire.LauncherVolumeReport) shimwire.LauncherVolumeReport {
		panic("the bound fell over")
	}
	if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
		t.Fatalf("the interval whose bound panicked ended the trimmer (%v), want it passed over", ending)
	}
	if faults := f.logged("recovered a panic"); faults != 2 {
		t.Fatalf("the trimmer wrote %d faults, want the earlier one and the bound's: %q", faults, f.linesWritten())
	}
	if sent := len(f.reports()); sent != 0 {
		t.Fatalf("the trimmer sent %d reports from an interval whose bound panicked, want none", sent)
	}

	tr.boundReport = previous
	tr.tick(context.Background(), &set)
	sent := f.reports()
	if len(sent) != 1 {
		t.Fatalf("the trimmer sent %d reports from the sweep after the one whose bound panicked, want one", len(sent))
	}
	report := sent[0]
	if len(report.Faults) != 2 || report.FaultsOmitted != 0 ||
		!strings.HasPrefix(report.Faults[0], "a panic of an earlier interval") || !strings.HasPrefix(report.Faults[1], "the bound fell over") {
		t.Errorf("the report carries the faults %q and counts %d more, want the earlier fault and then the bound's own", report.Faults, report.FaultsOmitted)
	}
	if !slices.Equal(report.RefusedReads, []string{refused}) || report.RefusedReadsOmitted != 0 {
		t.Errorf("the report names the refused reads %q and counts %d more, want the one of the earlier sweep", report.RefusedReads, report.RefusedReadsOmitted)
	}
	if err := report.Validate(); err != nil {
		t.Errorf("the daemon would refuse the report: %v", err)
	}
}

func TestAReportWhoseMergeWithAHeldOnePanicsGivesBackWhatItCarried(t *testing.T) {
	t.Parallel()
	const refused = "process 8: /proc/8/fd: permission denied"
	f := newTrimFixture(t, 0)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	f.refuseSends(errors.New("the bound connection is gone"))
	tr := f.trimmer()
	set := *trimSettings()
	ctx := context.Background()

	tr.tick(ctx, &set)
	if tr.held == nil {
		t.Fatalf("the trimmer holds no report after a send that failed; it wrote %q", f.linesWritten())
	}
	tr.pause = 0
	tr.fault("a panic before B", []byte("goroutine 1 [running]:\nan earlier stack"))
	tr.carryRefused([]string{refused})

	calls := 0
	previous := tr.boundReport
	tr.boundReport = func(report shimwire.LauncherVolumeReport) shimwire.LauncherVolumeReport {
		if calls++; calls == 2 {
			panic("the merge fell over")
		}
		return previous(report)
	}
	if _, ending := tr.tick(ctx, &set); ending != trimGoesOn {
		t.Fatalf("the interval whose merge panicked ended the trimmer (%v), want it passed over", ending)
	}
	if calls != 2 || f.logged("recovered a panic") != 2 {
		t.Fatalf("the bound ran %d times and the trimmer wrote %d faults, want B's bound, the merge that panicked, and that panic's fault after the earlier one: %q",
			calls, f.logged("recovered a panic"), f.linesWritten())
	}
	if tr.held == nil || len(tr.held.Faults) != 0 || len(tr.held.RefusedReads) != 0 {
		t.Fatalf("the trimmer holds %+v after the merge panicked, want report A as it was held", tr.held)
	}

	tr.boundReport = previous
	f.refuseSends(nil)
	tr.pause = 0
	tr.tick(ctx, &set)
	sent := f.reports()
	if len(sent) != 2 {
		t.Fatalf("the trimmer sent %d reports once the connection took them, want A and C", len(sent))
	}
	if len(sent[0].Faults) != 0 || len(sent[0].RefusedReads) != 0 {
		t.Errorf("the held report sent carries the faults %q and the refused reads %q, want A's own, none", sent[0].Faults, sent[0].RefusedReads)
	}
	report := sent[1]
	if len(report.Faults) != 2 || report.FaultsOmitted != 0 ||
		!strings.HasPrefix(report.Faults[0], "a panic before B") || !strings.HasPrefix(report.Faults[1], "the merge fell over") {
		t.Errorf("the report after the merge carries the faults %q and counts %d more, want B's fault and then the merge's own", report.Faults, report.FaultsOmitted)
	}
	if !slices.Equal(report.RefusedReads, []string{refused}) || report.RefusedReadsOmitted != 0 {
		t.Errorf("the report after the merge names the refused reads %q and counts %d more, want B's one", report.RefusedReads, report.RefusedReadsOmitted)
	}
	if err := report.Validate(); err != nil {
		t.Errorf("the daemon would refuse the report: %v", err)
	}
}

func TestAReportWhoseSendPanicsLeavesWhatItCarriedForTheNext(t *testing.T) {
	t.Parallel()
	const refused = "process 9: /proc/9/fd: permission denied"
	f := newTrimFixture(t, 0)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	set := *trimSettings()
	ctx := context.Background()
	tr.fault("a panic of an earlier interval", []byte("goroutine 1 [running]:\nan earlier stack"))
	tr.carryRefused([]string{refused})

	var sends atomic.Int32
	tr.send = func(report shimwire.LauncherVolumeReport) error {
		if sends.Add(1) == 1 {
			panic("the connection fell over sending the report")
		}
		return f.send(report)
	}
	if _, ending := tr.tick(ctx, &set); ending != trimGoesOn {
		t.Fatalf("the interval whose send panicked ended the trimmer (%v), want it passed over", ending)
	}
	if tr.held != nil || len(f.reports()) != 0 {
		t.Fatalf("the trimmer holds %v and sent %d reports after a send that panicked, want neither", tr.held, len(f.reports()))
	}

	tr.pause = 0
	tr.tick(ctx, &set)
	sent := f.reports()
	if len(sent) != 1 {
		t.Fatalf("the trimmer sent %d reports from the sweep after the one whose send panicked, want one", len(sent))
	}
	report := sent[0]
	if len(report.Faults)+report.FaultsOmitted != 2 || !strings.HasPrefix(report.Faults[0], "a panic of an earlier interval") {
		t.Errorf("the report carries the faults %q and counts %d more, want the earlier fault and the send's own: the report that took the earlier one was neither sent nor held", report.Faults, report.FaultsOmitted)
	}
	if !slices.Equal(report.RefusedReads, []string{refused}) || report.RefusedReadsOmitted != 0 {
		t.Errorf("the report names the refused reads %q and counts %d more, want the one of the earlier sweep", report.RefusedReads, report.RefusedReadsOmitted)
	}
}

func TestASweepWhoseWalkPanicsLeavesItsRefusedReadsForTheNextReport(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	refusing, pids := writeProcFixture(t, fixtureProcess{pid: 4242, fdIsFile: true})
	tr.procRoot = refusing
	set := *trimSettings()
	ctx := context.Background()

	measure := tr.measure
	var walking atomic.Bool
	walking.Store(true)
	tr.measure = func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
		if walking.Load() {
			panic("the walk fell over measuring a target")
		}
		return measure(ctx, dir, name, at)
	}
	if _, ending := tr.tick(ctx, &set); ending != trimGoesOn {
		t.Fatalf("the interval whose walk panicked ended the trimmer (%v), want it passed over", ending)
	}
	if f.logged("recovered a panic") != 1 || len(f.reports()) != 0 {
		t.Fatalf("the trimmer wrote %q and sent %d reports, want the walk's panic recovered and no report", f.linesWritten(), len(f.reports()))
	}

	walking.Store(false)
	tr.procRoot = f.proc
	tr.pause = 0
	tr.tick(ctx, &set)
	sent := f.reports()
	if len(sent) != 1 {
		t.Fatalf("the trimmer sent %d reports from the sweep after the one whose walk panicked, want one", len(sent))
	}
	named := strings.Join(sent[0].RefusedReads, "; ")
	if !strings.Contains(named, strconv.Itoa(pids[0])) {
		t.Errorf("the report names the refused reads %q and counts %d more, want the first sweep's refusal of process %d: its walk panicked before the report carried it", sent[0].RefusedReads, sent[0].RefusedReadsOmitted, pids[0])
	}
}

func TestATrimmerWhoseEveryReportPanicsSwitchesItselfOffAcrossItsPauses(t *testing.T) {
	t.Parallel()
	const fell = "the connection fell over sending the report"
	f := newTrimFixture(t, 0)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	tr.send = func(report shimwire.LauncherVolumeReport) error {
		if !report.SwitchedOff {
			panic(fell)
		}
		return f.send(report)
	}
	_, done := f.start(tr)

	const faultLimit = 3
	for sweep := 1; sweep < faultLimit; sweep++ {
		f.tick("the sweep ended")
		for range volumeQuietIntervals {
			f.tick("no sweep for another")
		}
		if row := fmt.Sprintf("(%d in a row of sweeps and reports)", sweep); f.logged(row) != 1 {
			t.Fatalf("after sweep %d and its pause the trimmer wrote %q, want the panic of each report so far counted, this one %s: an interval of the pause is a reading, which ends the reading row and not the sweep row",
				sweep, f.linesWritten(), row)
		}
		if f.logged("off for the life of this launcher process") != 0 {
			t.Fatalf("the trimmer switched itself off after %d panics, want it on until the %dth", sweep, faultLimit)
		}
	}
	f.tick("the sweep ended")
	awaitClosed(t, done, "the trimmer's loop to return once the third report's panic switched it off and its last report was sent")

	if off := f.logged("off for the life of this launcher process"); off != 1 {
		t.Errorf("the trimmer wrote %d lines saying it is off, want one", off)
	}
	reports := f.reports()
	if len(reports) != 1 {
		t.Fatalf("the trimmer sent %d reports, want the one last report of a trimmer that switched itself off", len(reports))
	}
	report := reports[0]
	switch {
	case !report.SwitchedOff:
		t.Error("the last report does not say the trimmer switched itself off")
	case !strings.Contains(report.StopReason, fmt.Sprintf("%d panics in a row", faultLimit)):
		t.Errorf("the last report's stop reason is %q, want the %d panics in a row that stopped it", report.StopReason, faultLimit)
	case len(report.Faults) != faultLimit || report.FaultsOmitted != 0:
		t.Errorf("the last report carries the faults %q and counts %d more, want the %d panics of the reports, each given back to the trimmer by the report whose send panicked (deliver)",
			report.Faults, report.FaultsOmitted, faultLimit)
	}
	for at, fault := range report.Faults {
		if !strings.HasPrefix(fault, fell) {
			t.Errorf("fault %d of the last report is %q, want the panic %q", at+1, fault, fell)
		}
	}
	if err := report.Validate(); err != nil {
		t.Errorf("the daemon would refuse the last report: %v", err)
	}
}

func TestAPanicInTheIntervalThatChangedThePeriodLeavesTheClockAtTheNewOne(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 1)
	f.setOnRead(func(call int) {
		if call == 2 {
			panic("the volume reader fell over in the interval that changed the period")
		}
	})
	f.useVolume(steady(50))
	f.setSettings(trimSettings())
	f.start(f.trimmer())
	f.tick("nothing to sweep")

	started := settingsInterval(*trimSettings())
	shorter := *trimSettings()
	shorter.IntervalSeconds = 10
	f.setSettings(&shorter)
	offerTickOf(t, f, started, "the clock of the period it started with")
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the panic of the interval that changed the period to be recovered", func() bool {
		return f.logged("recovered a panic") == 1
	})
	if f.logged("new settings:") != 1 {
		t.Fatalf("the trimmer wrote %q, want the interval that panicked to have put the new settings in force first", f.linesWritten())
	}
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the trimmer to wait on a clock of the new period", func() bool {
		_, running := f.ticks.live(settingsInterval(shorter))
		return running
	})
	if _, running := f.ticks.live(started); running {
		t.Errorf("the trimmer still runs its clock of %s, want it stopped once the settings say %s", started, settingsInterval(shorter))
	}

	f.tick("nothing to sweep")
	var asked []time.Duration
	for at := range f.ticks.count() {
		asked = append(asked, f.ticks.periodOf(at))
	}
	if want := []time.Duration{started, settingsInterval(shorter)}; !slices.Equal(asked, want) {
		t.Errorf("the trimmer asked for clocks of %v, want %v: the one it started with, and one of the new period once the interval that changed it panicked", asked, want)
	}
}

//nolint:paralleltest // it turns the whole process's garbage collector off.
func TestAPanicInTheListingOrAWalkMeasurementLeavesNoHandleOpen(t *testing.T) {
	realRoot := func(t *testing.T, f *trimFixture) string {
		t.Helper()
		root, err := filepath.EvalSymlinks(f.root)
		if err != nil {
			t.Fatal(err)
		}
		return root
	}

	t.Run("a panic inside the listing", func(t *testing.T) {
		f := newTrimFixture(t, 2)
		f.useVolume(steady(90))
		f.setSettings(trimSettings())
		tr := f.trimmer()
		root := realRoot(t, f)
		tmp, shard := filepath.Join(root, "scratch", "tmp"), filepath.Join(root, "go", "build", "00")
		var atPanic []string
		tr.trimming = func() bool {
			if atPanic == nil {
				if open := descriptorsUnder(t, root); slices.Contains(open, shard) {
					atPanic = open
					panic("the settings read fell over while the listing held a shard open")
				}
			}
			return f.trimming()
		}
		defer debug.SetGCPercent(debug.SetGCPercent(-1))
		before := descriptorsUnder(t, root)
		set := *trimSettings()
		if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
			t.Fatalf("the interval whose listing panicked ended the trimmer (%v), want it passed over", ending)
		}
		if !slices.Contains(atPanic, tmp) || f.logged("recovered a panic") != 1 {
			t.Fatalf("at the panic the listing held %q open and the trimmer wrote %q, want $TMPDIR's root %s and the shard %s open and the panic recovered", atPanic, f.linesWritten(), tmp, shard)
		}
		if left := descriptorsUnder(t, root); !slices.Equal(left, before) {
			t.Errorf("after the listing's panic was recovered the trimmer holds %q open under the volume, want %q as before the interval: the listing's handles are the sweep's to close however the listing ends", left, before)
		}
	})

	t.Run("a panic inside a walk measurement", func(t *testing.T) {
		f := newTrimFixture(t, 0)
		f.useVolume(steady(90))
		f.setSettings(trimSettings())
		tr := f.trimmer()
		root := realRoot(t, f)
		scratch := filepath.Join(root, "scratch")
		var atPanic []string
		tr.measure = func(walkTurn, *dirHandle, string, time.Time) measured {
			atPanic = descriptorsUnder(t, root)
			panic("the walk fell over measuring a target")
		}
		defer debug.SetGCPercent(debug.SetGCPercent(-1))
		before := descriptorsUnder(t, root)
		set := *trimSettings()
		if _, ending := tr.tick(context.Background(), &set); ending != trimGoesOn {
			t.Fatalf("the interval whose walk panicked ended the trimmer (%v), want it passed over", ending)
		}
		if !slices.Contains(atPanic, scratch) || f.logged("recovered a panic") != 1 {
			t.Fatalf("at the panic the walk held %q open and the trimmer wrote %q, want the handle on %s the measurement was given open and the panic recovered", atPanic, f.linesWritten(), scratch)
		}
		if left := descriptorsUnder(t, root); !slices.Equal(left, before) {
			t.Errorf("after the walk's panic was recovered the trimmer holds %q open under the volume, want %q as before the interval: a measurement's handle is closed however the measurement ends", left, before)
		}
	})
}

func descriptorsUnder(t *testing.T, root string) []string {
	t.Helper()
	var under []string
	for _, target := range openDescriptors(t) {
		if target == root || strings.HasPrefix(target, root+"/") {
			under = append(under, target)
		}
	}
	slices.Sort(under)
	return under
}

func TestAReportThatReplacesAHeldOneSaysOnceWhatItLeavesOut(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	tr := f.trimmer()
	f.refuseSends(errors.New("the bound connection is gone"))
	over := func(reason string) shimwire.LauncherVolumeReport {
		return shimwire.LauncherVolumeReport{Trimmer: tr.id, Episode: 1, RaisedBy: shimwire.VolumeEpisodeFirst, StopReason: reason,
			Sizes: make([]shimwire.LauncherVolumeSize, shimwire.VolumeReportSizes+2)}
	}

	tr.deliver(tr.bound(over("A")))
	tr.deliver(tr.bound(over("B")))

	if tr.held == nil || tr.held.StopReason != "B" || tr.held.SizesOmitted != 2 {
		t.Fatalf("the trimmer holds %+v after two failed sends, want report B in place of A, two sizes left out", tr.held)
	}
	if said := f.logged("leaves out"); said != 2 {
		t.Errorf("the trimmer wrote %d lines of what a report leaves out, want one for A and one for B: %q", said, f.linesWritten())
	}
}

func TestAReportSentAfterHeldOnesItReplacedIsWithinTheCaps(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 0)
	tr := f.trimmer()
	f.refuseSends(errors.New("the bound connection is gone"))
	full := func(name string) shimwire.LauncherVolumeReport {
		report := shimwire.LauncherVolumeReport{Trimmer: tr.id, Episode: 1, RaisedBy: shimwire.VolumeEpisodeFirst, StopReason: name}
		for at := range shimwire.VolumeReportFaults {
			report.Faults = append(report.Faults, fmt.Sprintf("panic %d of %s's interval", at, name))
		}
		for at := range shimwire.VolumeReportRefusedReads {
			report.RefusedReads = append(report.RefusedReads, fmt.Sprintf("process %d of %s: /proc/%d/fd: permission denied", at, name, at))
		}
		return report
	}

	for _, name := range []string{"A", "B", "C"} {
		tr.deliver(tr.bound(full(name)))
	}
	f.refuseSends(nil)
	tr.flush()

	sent := f.reports()
	if len(sent) != 1 || sent[0].StopReason != "C" {
		t.Fatalf("the trimmer sent %d reports once the connection took them, want report C alone: %+v", len(sent), sent)
	}
	report := sent[0]
	if want := full("A").RefusedReads; !slices.Equal(report.RefusedReads, want) || report.RefusedReadsOmitted != 2*shimwire.VolumeReportRefusedReads {
		t.Errorf("the report sent names %d refused reads and counts %d more, want A's %d and the %d of B and C counted",
			len(report.RefusedReads), report.RefusedReadsOmitted, shimwire.VolumeReportRefusedReads, 2*shimwire.VolumeReportRefusedReads)
	}
	if want := full("C").Faults; !slices.Equal(report.Faults, want) || report.FaultsOmitted != 2*shimwire.VolumeReportFaults {
		t.Errorf("the report sent carries %d faults and counts %d more, want C's %d and the %d of A and B counted",
			len(report.Faults), report.FaultsOmitted, shimwire.VolumeReportFaults, 2*shimwire.VolumeReportFaults)
	}
	if err := report.Validate(); err != nil {
		t.Errorf("the daemon would refuse the report sent: %v", err)
	}
}

func plantWalkTargets(t *testing.T, scratch string, count int) {
	t.Helper()
	for at := range count {
		name := fmt.Sprintf("%09d", at) + strings.Repeat("n", 255-9)
		if err := os.Mkdir(filepath.Join(scratch, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAReportOfAVolumeHoldingThousandsOfDirectoriesIsOneTheConnectionTakes(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 1)
	const planted = 4000
	plantWalkTargets(t, filepath.Join(f.root, "scratch"), planted)
	f.useVolume(func(call int) volumeUsage {
		switch {
		case call == 5:
			return usageAt(90)
		case call <= 10:
			return usageAt(50)
		}
		return usageAt(90)
	})
	f.setOnRead(func(call int) {
		if call == 1 || call == 3 || call == 7 || call == 9 {
			panic(fmt.Sprintf("the volume reader fell over on call %d", call))
		}
	})
	f.setSettings(trimSettings())
	tr := f.trimmer()
	const walkedTargets = planted / 2
	walked := 0
	tr.measure = func(ctx walkTurn, dir *dirHandle, name string, at time.Time) measured {
		walked++
		if walked > walkedTargets {
			return f.endWalk(ctx)
		}
		return measureTree(ctx, dir, name, at)
	}
	f.start(tr)

	const faults = 4
	for fault := range faults {
		f.tick("recovered a panic")
		f.tick("nothing to sweep")
		if fault == 1 {
			f.tick("the sweep ended")
		}
	}
	f.tick("the sweep ended")
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the report of the sweep that followed the faults", func() bool { return len(f.reports()) == 1 })
	report := f.reports()[0]

	var line bytes.Buffer
	if err := shimwire.NewWriter(&line).WriteFrame(report); err != nil {
		t.Fatalf("the connection refuses the report of a volume holding %d directories: %v", planted, err)
	}
	if line.Len() >= shimwire.MaxFrameBytes {
		t.Fatalf("the report encodes to %d bytes, and one line may carry %d: a report this long is one no connection takes",
			line.Len(), shimwire.MaxFrameBytes)
	}

	switch {
	case len(report.Sizes) != shimwire.VolumeReportSizes:
		t.Errorf("the report carries %d sizes, want the %d this launcher bounds it to", len(report.Sizes), shimwire.VolumeReportSizes)
	case len(report.Sizes)+report.SizesOmitted != walkedTargets+1:
		t.Errorf("the report carries %d sizes and says %d were left out, want the %d the walk measured and the one it was cut in",
			len(report.Sizes), report.SizesOmitted, walkedTargets)
	case len(report.SizesMissing) != shimwire.VolumeReportSizesMissing:
		t.Errorf("the report names %d unmeasured directories, want the %d this launcher bounds it to", len(report.SizesMissing), shimwire.VolumeReportSizesMissing)
	case len(report.SizesMissing)+report.SizesMissingOmitted < planted-walkedTargets-1:
		t.Errorf("the report names %d unmeasured directories and says %d were left out, want at least the %d the walk never reached",
			len(report.SizesMissing), report.SizesMissingOmitted, planted-walkedTargets-1)
	case len(report.Faults) != shimwire.VolumeReportFaults:
		t.Errorf("the report carries %d faults, want the newest %d", len(report.Faults), shimwire.VolumeReportFaults)
	case len(report.Faults)+report.FaultsOmitted != faults:
		t.Errorf("the report carries %d faults and says %d were left out, want the %d the trimmer recovered",
			len(report.Faults), report.FaultsOmitted, faults)
	}

	cut := 0
	for _, path := range append(pathsOf(report.Sizes), missingPaths(report.SizesMissing)...) {
		if runes := utf8.RuneCountInString(path); runes > volumeReportPathRunes {
			t.Errorf("the report carries a path of %d runes, want none over the %d bound", runes, volumeReportPathRunes)
		}
		if strings.HasSuffix(path, "…") {
			cut++
		}
	}
	if cut == 0 {
		t.Error("no path of the report was cut, although every planted directory is named with 255 bytes: the case proves nothing")
	}
	for _, fault := range report.Faults {
		if runes := utf8.RuneCountInString(fault); runes > volumeReportFaultRunes {
			t.Errorf("the report carries a fault of %d runes, want none over the %d bound", runes, volumeReportFaultRunes)
		}
	}
	if said := f.logged("leaves out"); said != 1 {
		t.Errorf("the trimmer wrote %d lines saying what the report leaves out, want one: a person reading the pod's log must know the report is not the whole truth; it wrote %q",
			said, f.linesWritten())
	}

	t.Run("a /proc the kernel refused for hundreds of processes", func(t *testing.T) {
		f := newTrimFixture(t, 1)
		const refusedProcesses = 200
		for at := range refusedProcesses {
			placeRefusedProcess(t, f.proc, 1000+at, filepath.Join(f.root, "scratch", "tmp"))
		}
		f.useVolume(steady(90))
		f.setSettings(trimSettings())
		f.start(f.trimmer())

		f.tick("the sweep ended")
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the report of the sweep that deleted nothing", func() bool { return len(f.reports()) == 1 })
		report := f.reports()[0]
		switch {
		case len(report.RefusedReads) != shimwire.VolumeReportRefusedReads:
			t.Errorf("the report names %d refused reads, want the %d this launcher bounds it to", len(report.RefusedReads), shimwire.VolumeReportRefusedReads)
		case len(report.RefusedReads)+report.RefusedReadsOmitted != refusedProcesses:
			t.Errorf("the report names %d refused reads and says %d were left out, want the %d processes the sweep met",
				len(report.RefusedReads), report.RefusedReadsOmitted, refusedProcesses)
		case utf8.RuneCountInString(report.StopReason) > volumeReportStopReasonRunes:
			t.Errorf("the report's stop reason is %d runes, want none over the %d bound: it carries the joined text of every refused read",
				utf8.RuneCountInString(report.StopReason), volumeReportStopReasonRunes)
		}
		var line bytes.Buffer
		if err := shimwire.NewWriter(&line).WriteFrame(report); err != nil {
			t.Fatalf("the connection refuses the report of a pod whose /proc was refused %d times: %v", refusedProcesses, err)
		}
	})

	t.Run("the identifier and the raised-by this package mints", func(t *testing.T) {
		f := newTrimFixture(t, 1)
		long := strings.Repeat("l", volumeReportTrimmerRunes*3)
		report := f.trimmer().bound(shimwire.LauncherVolumeReport{Trimmer: long, Episode: 1, RaisedBy: long})
		for what, got := range map[string]string{"trimmer": report.Trimmer, "raisedBy": report.RaisedBy} {
			if runes := utf8.RuneCountInString(got); runes != volumeReportTrimmerRunes {
				t.Errorf("the report's %s is %d runes, want the %d this launcher bounds it to", what, runes, volumeReportTrimmerRunes)
			}
			if !strings.HasSuffix(got, "…") {
				t.Errorf("the report's %s was cut without saying so: %q", what, got)
			}
		}
		whole := f.trimmer()
		kept := whole.bound(shimwire.LauncherVolumeReport{Trimmer: whole.id, Episode: 1, RaisedBy: shimwire.VolumeEpisodeRecovery})
		if kept.Trimmer != whole.id || kept.RaisedBy != shimwire.VolumeEpisodeRecovery {
			t.Errorf("the bound cut a report this launcher made: trimmer %q and raised by %q, want %q and %q",
				kept.Trimmer, kept.RaisedBy, whole.id, shimwire.VolumeEpisodeRecovery)
		}
	})
}

func TestEveryStringOfAReportIsKeptWholeAtItsBoundAndCutAtOneRuneMore(t *testing.T) {
	t.Parallel()
	const (
		pathRunes       = 200
		stopReasonRunes = 400
		faultRunes      = 2000
		trimmerRunes    = 100
	)
	tr := newTrimFixture(t, 0).trimmer()
	for _, past := range []int{0, 1} {
		of := func(bound int) string { return strings.Repeat("é", bound+past) }
		report := tr.bound(shimwire.LauncherVolumeReport{
			Trimmer: of(trimmerRunes), Episode: 1, RaisedBy: of(trimmerRunes),
			StopReason:   of(stopReasonRunes),
			Sizes:        []shimwire.LauncherVolumeSize{{Path: of(pathRunes), Refused: of(pathRunes)}},
			SizesMissing: []shimwire.LauncherVolumeMissing{{Path: of(pathRunes), Reason: of(pathRunes)}},
			RefusedReads: []string{of(pathRunes)},
			Faults:       []string{of(faultRunes)},
		})
		for _, field := range []struct {
			name  string
			got   string
			bound int
		}{
			{"trimmer", report.Trimmer, trimmerRunes},
			{"raised-by", report.RaisedBy, trimmerRunes},
			{"stop reason", report.StopReason, stopReasonRunes},
			{"size's path", report.Sizes[0].Path, pathRunes},
			{"size's refused read", report.Sizes[0].Refused, pathRunes},
			{"unmeasured path", report.SizesMissing[0].Path, pathRunes},
			{"unmeasured path's reason", report.SizesMissing[0].Reason, pathRunes},
			{"refused /proc read", report.RefusedReads[0], pathRunes},
			{"fault", report.Faults[0], faultRunes},
		} {
			want := of(field.bound)
			if past > 0 {
				want = strings.Repeat("é", field.bound-1) + "…"
			}
			if field.got != want {
				t.Errorf("the report's %s of %d runes is carried as %d runes ending %q, want %d runes ending %q: whole at its bound of %d, and cut to it with an ellipsis one rune past",
					field.name, field.bound+past, utf8.RuneCountInString(field.got), field.got[max(0, len(field.got)-8):], utf8.RuneCountInString(want), want[len(want)-8:], field.bound)
			}
		}
	}
}

func pathsOf(sizes []shimwire.LauncherVolumeSize) []string {
	paths := make([]string, len(sizes))
	for at, size := range sizes {
		paths[at] = size.Path
	}
	return paths
}

func missingPaths(missing []shimwire.LauncherVolumeMissing) []string {
	paths := make([]string, len(missing))
	for at, one := range missing {
		paths[at] = one.Path
	}
	return paths
}
