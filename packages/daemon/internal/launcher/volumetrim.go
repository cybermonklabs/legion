package launcher

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const volumeTrimLog = "volume trim: "

const (
	volumeSweepBudget         = 5 * time.Minute
	volumeSweepReadEvery      = 100
	volumeSweepStallReadings  = 3
	volumeUsedPathsMaxAge     = time.Second
	goCacheMtimeSlack         = time.Hour
	volumeQuietIntervals      = 10
	volumeSweepMinFreedPoints = 1.0
	volumeRisePoints          = 5.0
	volumeFaultLimit          = 3
	volumeSettingsWait        = 10 * time.Second
	volumePassedOverLines     = 10
)

func refusedTrimSettings(set shimwire.LauncherVolumeTrim) []string {
	var refused []string
	mark := func(key string, value int) {
		if value < shimwire.VolumeMarkMin || value > shimwire.VolumeMarkMax {
			refused = append(refused, fmt.Sprintf("%s is %d, want a whole number from %d to %d", key, value, shimwire.VolumeMarkMin, shimwire.VolumeMarkMax))
		}
	}
	mark("high_percent", set.HighPercent)
	mark("low_percent", set.LowPercent)
	if set.LowPercent >= set.HighPercent {
		refused = append(refused, fmt.Sprintf("low_percent is %d and high_percent is %d, want the low mark below the high one", set.LowPercent, set.HighPercent))
	}
	if set.MinAgeMinutes < shimwire.VolumeMinAgeMin || set.MinAgeMinutes > shimwire.VolumeMinAgeMax {
		refused = append(refused, fmt.Sprintf("min_age_minutes is %d, want a whole number from %d to %d", set.MinAgeMinutes, shimwire.VolumeMinAgeMin, shimwire.VolumeMinAgeMax))
	}
	if set.IntervalSeconds < shimwire.VolumeIntervalMin || set.IntervalSeconds > shimwire.VolumeIntervalMax {
		refused = append(refused, fmt.Sprintf("interval_seconds is %d, want a whole number from %d to %d", set.IntervalSeconds, shimwire.VolumeIntervalMin, shimwire.VolumeIntervalMax))
	}
	return refused
}

type trimmer struct {
	id                   string
	settings             func() *shimwire.LauncherVolumeTrim
	trimming             func() bool
	send                 func(shimwire.LauncherVolumeReport) error
	now                  func() time.Time
	ticks, walkTicks     func(time.Duration) (<-chan time.Time, func())
	logf                 func(format string, args ...any)
	volumeRoot, procRoot string
	cover                RoleCover
	self                 int
	roots                []ReclaimableRoot
	readUsage            func(path string) (volumeUsage, error)
	boundReport          func(report shimwire.LauncherVolumeReport) shimwire.LauncherVolumeReport
	measure              func(ctx context.Context, dir *dirHandle, name string, at time.Time) measured
	removals             func(cover RoleCover, dirs []*sweepDir) (entryRemover, error)

	episode        int
	raisedBy       string
	aboveHigh      bool
	anchor         float64
	anchored       bool
	lastStart      float64
	pause          int
	last           volumeUsage
	faults         []string
	faultsDropped  int
	refusedReads   []string
	refusedDropped int
	doing          faultRow
	inARow         [sweepRow + 1]int
	held           *shimwire.LauncherVolumeReport
	walk           walkResult
	said           string
	saidRead       string
}

func newTrimmer(
	settings func() *shimwire.LauncherVolumeTrim,
	trimming func() bool,
	send func(shimwire.LauncherVolumeReport) error,
	logf func(format string, args ...any),
	cover RoleCover,
	removals func(RoleCover, []*sweepDir) (entryRemover, error),
) *trimmer {
	t := &trimmer{
		id:         randomID(),
		settings:   settings,
		trimming:   trimming,
		send:       send,
		now:        time.Now,
		ticks:      tickerChannel,
		walkTicks:  tickerChannel,
		logf:       logf,
		volumeRoot: VolumeRoot,
		procRoot:   "/proc",
		cover:      cover,
		self:       os.Getpid(),
		roots:      ReclaimableRoots,
		readUsage:  readVolumeUsage,
		measure:    measureTree,
		removals:   removals,
	}
	t.boundReport = t.bound
	return t
}

func tickerChannel(every time.Duration) (<-chan time.Time, func()) {
	ticker := time.NewTicker(every)
	return ticker.C, ticker.Stop
}

type trimEnding int

const (
	trimGoesOn trimEnding = iota
	trimWaits
	trimOff
	trimStopping
)

func (t *trimmer) run(ctx context.Context) {
	ending := trimGoesOn
	for ending == trimGoesOn {
		if recovered, stack := contain(func() { ending = t.live(ctx) }); recovered != nil {
			contain(func() { t.fault(recovered, stack) })
			t.doing = readingRow
			if _, off := t.switchedOffBy(); off {
				ending = trimOff
			}
		}
	}
	if ending != trimOff {
		return
	}
	recovered, stack := contain(t.switchOff)
	contain(func() {
		row, _ := t.switchedOffBy()
		t.logf(volumeTrimLog+"%d panics in a row of %s: the trimmer is off for the life of this launcher process", t.inARow[row], row)
	})
	if recovered != nil && t.held != nil && t.held.SwitchedOff {
		contain(func() {
			t.logf(volumeTrimLog+"the last report of the switched-off trimmer is held, and a line written once it was held panicked; the report is still tried until a connection takes it, the container stops or an answer with no settings discards it: %v\n%s",
				recovered, stack)
		})
		recovered = nil
	}
	if recovered == nil {
		recovered, stack = contain(func() { t.deliverLast(ctx) })
	}
	if recovered != nil {
		contain(func() {
			t.logf(volumeTrimLog+"the last report of the switched-off trimmer panicked, and the trimmer ends here without trying it again: %v\n%s",
				recovered, stack)
		})
	}
}

func (t *trimmer) live(ctx context.Context) trimEnding {
	for {
		inForce, ending := t.awaitSettings(ctx)
		if ending != trimGoesOn {
			return ending
		}
		if ending := t.intervals(ctx, inForce); ending != trimWaits {
			return ending
		}
	}
}

func contain(work func()) (recovered any, stack []byte) {
	defer func() {
		if recovered = recover(); recovered != nil {
			stack = debug.Stack()
		}
	}()
	work()
	return nil, nil
}

func (t *trimmer) awaitSettings(ctx context.Context) (shimwire.LauncherVolumeTrim, trimEnding) {
	var ticks <-chan time.Time
	stop := func() {}
	defer func() { stop() }()
	for {
		set := t.settingsInForce()
		var refusals []string
		reason := "no settings are in force"
		if set != nil {
			refusals = refusedTrimSettings(*set)
			if len(refusals) == 0 {
				t.saidNothing()
				return *set, trimGoesOn
			}
			reason = strings.Join(refusals, "; ")
		}
		if t.news(reason) {
			if refusals == nil {
				t.logf(volumeTrimLog + "no settings are in force, so the trimmer stays off until the daemon sends settings it can run")
			} else {
				t.refuse(refusals)
			}
			t.said = reason
			if refusals != nil {
				t.flush()
			}
		}
		if ticks == nil {
			ticks, stop = t.ticks(volumeSettingsWait)
		}
		select {
		case <-ctx.Done():
			return shimwire.LauncherVolumeTrim{}, trimStopping
		case <-ticks:
		}
	}
}

func (t *trimmer) settingsInForce() *shimwire.LauncherVolumeTrim {
	set := t.settings()
	if set == nil {
		t.held = nil
	}
	return set
}

func (t *trimmer) intervals(ctx context.Context, inForce shimwire.LauncherVolumeTrim) trimEnding {
	t.logf(volumeTrimLog+"started: trimmer %s, high %d%%, low %d%%, minimum age %d min, interval %d s, volume %s",
		t.id, inForce.HighPercent, inForce.LowPercent, inForce.MinAgeMinutes, inForce.IntervalSeconds, t.volumeRoot)
	t.saidRead = ""
	ticks, stop := t.ticks(settingsInterval(inForce))
	defer func() { stop() }()
	for {
		select {
		case <-ctx.Done():
			return trimStopping
		case <-ticks:
		}
		restart, ending := t.tick(ctx, &inForce)
		if ending != trimGoesOn {
			return ending
		}
		if restart {
			stop()
			ticks, stop = t.ticks(settingsInterval(inForce))
		}
	}
}

func (t *trimmer) refuse(refusals []string) {
	for _, refusal := range refusals {
		t.logf(volumeTrimLog+"refusing the settings: %s", refusal)
	}
	t.logf(volumeTrimLog + "the trimmer stays off until the daemon sends settings it can run: it starts no ticker on refused settings")
}

func (t *trimmer) news(state string) bool {
	return state != t.said
}

func (t *trimmer) saidNothing() {
	t.said = ""
}

func settingsInterval(set shimwire.LauncherVolumeTrim) time.Duration {
	return time.Duration(set.IntervalSeconds) * time.Second
}

func (t *trimmer) tick(ctx context.Context, inForce *shimwire.LauncherVolumeTrim) (restart bool, ending trimEnding) {
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		if t.fault(recovered, debug.Stack()) {
			ending = trimOff
		}
	}()

	next := t.settings()
	if next == nil {
		ending = trimWaits
		t.logf(volumeTrimLog + "no settings are in force: the trimmer sweeps nothing more until they come back, and a report it was holding is discarded")
		return false, trimWaits
	}
	if len(refusedTrimSettings(*next)) > 0 {
		return false, trimWaits
	}
	t.saidNothing()
	left := t.pause
	if left > 0 {
		t.pause--
	}
	if *next != *inForce {
		restart = next.IntervalSeconds != inForce.IntervalSeconds
		*inForce = *next
		t.logf(volumeTrimLog+"new settings: high %d%%, low %d%%, minimum age %d min, interval %d s",
			next.HighPercent, next.LowPercent, next.MinAgeMinutes, next.IntervalSeconds)
	}
	set := *inForce

	t.flush()
	reading, sweeping := t.intervalReading(set, left)
	t.ran(readingRow)
	if !sweeping {
		return restart, trimGoesOn
	}

	t.doing = sweepRow
	restart = true
	out := t.sweep(ctx, set, reading)
	t.last = out.last
	t.episodeOf(out.last.Percent(), set)
	if out.settingsStop {
		ending = trimWaits
		t.logf(volumeTrimLog + "the settings stopped the trimmer: the sweep ended at an entry boundary with its deletions standing, and no report is sent for it")
		t.ran(sweepRow)
		return false, trimWaits
	}
	if out.freedPoints < volumeSweepMinFreedPoints {
		t.pause = volumeQuietIntervals
	}
	if out.report {
		t.riseAt(reading.Percent())
	}
	freed := fmt.Sprintf("%d B freed", out.freed)
	if out.freed < 0 {
		freed = fmt.Sprintf("the volume grew by %d B while the sweep ran", uint64(-out.freed))
	}
	t.logf(volumeTrimLog+"the sweep ended: %s. %d entries deleted, %s, leaving the volume at %.1f%% (used %d B, free %d B)",
		out.reason, out.deletions, freed, out.last.Percent(), out.last.UsedBytes, out.last.AvailableBytes)
	if out.freedPoints < volumeSweepMinFreedPoints {
		if out.freedPoints < 0 {
			t.logf(volumeTrimLog+"the volume grew by %.2f points while the sweep ran, so the sweep freed under %.0f: no new sweep for the next %d intervals",
				-out.freedPoints, volumeSweepMinFreedPoints, volumeQuietIntervals)
		} else {
			t.logf(volumeTrimLog+"the sweep freed %.2f points of the volume, under %.0f: no new sweep for the next %d intervals",
				out.freedPoints, volumeSweepMinFreedPoints, volumeQuietIntervals)
		}
	}
	if out.report {
		t.deliver(t.report(ctx, out))
	}
	t.ran(sweepRow)
	return true, trimGoesOn
}

func (t *trimmer) intervalReading(set shimwire.LauncherVolumeTrim, left int) (volumeUsage, bool) {
	reading, err := t.readUsage(t.volumeRoot)
	if err != nil {
		if why := err.Error(); why != t.saidRead {
			t.logf(volumeTrimLog+"the volume at %s could not be read: %v", t.volumeRoot, err)
			t.saidRead = why
		}
		return volumeUsage{}, false
	}
	t.saidRead = ""
	t.last = reading
	percent := reading.Percent()
	t.episodeOf(percent, set)
	switch {
	case left > 0:
		t.logf(volumeTrimLog+"the volume is %.1f%% full (used %d B, free %d B): no sweep for another %d intervals, since the last one freed under %.0f point",
			percent, reading.UsedBytes, reading.AvailableBytes, left, volumeSweepMinFreedPoints)
		return reading, false
	case percent < float64(set.HighPercent):
		t.logf(volumeTrimLog+"the volume is %.1f%% full (used %d B, free %d B): below the high mark %d%%, nothing to sweep",
			percent, reading.UsedBytes, reading.AvailableBytes, set.HighPercent)
		return reading, false
	}
	t.logf(volumeTrimLog+"the volume is %.1f%% full (used %d B, free %d B): at or above the high mark %d%%, sweeping to %d%%",
		percent, reading.UsedBytes, reading.AvailableBytes, set.HighPercent, set.LowPercent)
	return reading, true
}

func (t *trimmer) episodeOf(percent float64, set shimwire.LauncherVolumeTrim) {
	if percent >= float64(set.HighPercent) {
		t.aboveHigh = true
	}
	switch {
	case t.episode == 0:
		if percent < float64(set.HighPercent) {
			return
		}
		t.episode, t.raisedBy = 1, shimwire.VolumeEpisodeFirst
		t.logf(volumeTrimLog+"episode %d (%s): the volume reached the high mark %d%% at %.1f%%",
			t.episode, t.raisedBy, set.HighPercent, percent)
	case t.aboveHigh && percent <= float64(set.LowPercent):
		t.episode, t.raisedBy, t.aboveHigh, t.anchored = t.episode+1, shimwire.VolumeEpisodeRecovery, false, false
		t.logf(volumeTrimLog+"episode %d (%s): the volume fell to %.1f%%, at or below the low mark %d%%",
			t.episode, t.raisedBy, percent, set.LowPercent)
	}
}

func (t *trimmer) riseAt(start float64) {
	prev := t.lastStart
	t.lastStart = start
	switch floor := min(prev, start); {
	case !t.anchored:
		t.anchor, t.anchored = start, true
	case floor >= t.anchor+volumeRisePoints:
		anchor := t.anchor
		t.episode, t.raisedBy, t.anchor = t.episode+1, shimwire.VolumeEpisodeRise, floor
		t.logf(volumeTrimLog+"episode %d (%s): the floor of the last two reported sweep starts, %.1f%% and %.1f%%, is %.1f%%, %.1f points above the %.1f%% the last episode was anchored at, where %.0f points raise a new episode",
			t.episode, t.raisedBy, prev, start, floor, floor-anchor, anchor, volumeRisePoints)
	case t.raisedBy != shimwire.VolumeEpisodeRise:
		t.anchor = min(t.anchor, start)
	}
}

type faultRow int

const (
	readingRow faultRow = iota
	sweepRow
)

func (row faultRow) String() string {
	if row == sweepRow {
		return "sweeps and reports"
	}
	return "readings"
}

func (t *trimmer) fault(recovered any, stack []byte) bool {
	row := t.doing
	t.inARow[row]++
	t.faults = append(t.faults, fmt.Sprintf("%v\n%s", recovered, stack))
	t.keepNewestFaults()
	t.logf(volumeTrimLog+"recovered a panic in the trimmer's own work (%d in a row of %s), passing over what it was doing: %v\n%s",
		t.inARow[row], row, recovered, stack)
	t.doing = readingRow
	return t.inARow[row] >= volumeFaultLimit
}

func (t *trimmer) ran(row faultRow) {
	t.inARow[row] = 0
	t.doing = readingRow
}

func (t *trimmer) switchedOffBy() (faultRow, bool) {
	for row, faults := range t.inARow {
		if faults >= volumeFaultLimit {
			return faultRow(row), true
		}
	}
	return readingRow, false
}

func (t *trimmer) keepNewestFaults() {
	if over := len(t.faults) - shimwire.VolumeReportFaults; over > 0 {
		t.faultsDropped += over
		t.faults = slices.Delete(t.faults, 0, over)
	}
}

func cutEach(list []string, runes int) []string {
	if len(list) == 0 {
		return nil
	}
	out := make([]string, len(list))
	for at, one := range list {
		out[at] = redact.Runes(one, runes)
	}
	return out
}

func (t *trimmer) sizes(ctx context.Context) walkResult {
	if !t.walk.At.IsZero() && t.now().Sub(t.walk.At) < volumeWalkInterval {
		return t.walk
	}
	t.walk = sizeWalk{
		root:     t.volumeRoot,
		freeable: freeableTargets(t.volumeRoot, t.roots),
		now:      t.now,
		after:    t.walkTicks,
		budget:   volumeWalkBudget,
		measure:  t.measure,
	}.run(ctx)
	if line := walkShortfall(t.walk); line != "" {
		t.logf(volumeTrimLog+"%s", line)
	}
	return t.walk
}

func walkShortfall(walk walkResult) string {
	var partly, short []string
	for _, size := range walk.Sizes {
		if size.Cut {
			short = append(short, strconv.Quote(redact.Runes(size.Path, volumeReportPathRunes)))
		}
		if size.Refused != "" {
			partly = append(partly, fmt.Sprintf("%q at %q",
				redact.Runes(size.Path, volumeReportPathRunes), redact.Runes(size.Refused, volumeReportPathRunes)))
		}
	}
	partlyAll := len(partly) + walk.PartlyOmitted
	shortAll := len(short) + walk.CutOmitted
	if !walk.Partial && partlyAll == 0 && shortAll == 0 && len(walk.Missing) == 0 {
		return ""
	}
	var line strings.Builder
	line.WriteString("the size walk ")
	if walk.Partial {
		line.WriteString("was cut by its budget or the container's stop before it reached every target: it ")
	}
	fmt.Fprintf(&line, "measured %d sizes", len(walk.Sizes)+walk.SizesOmitted)
	if shortAll > 0 {
		fmt.Fprintf(&line, ", %d of them cut short when their time was over", shortAll)
		if len(short) > 0 {
			fmt.Fprintf(&line, " (%s", strings.Join(short, ", "))
			if walk.CutOmitted > 0 {
				fmt.Fprintf(&line, ", and %d more", walk.CutOmitted)
			}
			line.WriteString(")")
		}
	}
	if partlyAll > 0 {
		fmt.Fprintf(&line, ", %d of them only in part, a read under each refused by the kernel or deeper than the walk descends", partlyAll)
		if len(partly) > 0 {
			fmt.Fprintf(&line, " (%s", strings.Join(partly, ", "))
			if walk.PartlyOmitted > 0 {
				fmt.Fprintf(&line, ", and %d more", walk.PartlyOmitted)
			}
			line.WriteString(")")
		}
	}
	if len(walk.Missing) > 0 {
		missing := make([]string, len(walk.Missing))
		for at, one := range walk.Missing {
			missing[at] = strconv.Quote(redact.Runes(one.Path, volumeReportPathRunes))
			if one.Reason != "" {
				missing[at] += " (" + strconv.Quote(redact.Runes(one.Reason, volumeReportPathRunes)) + ")"
			}
		}
		and := " and"
		if partlyAll > 0 || shortAll > 0 {
			and = ", and"
		}
		fmt.Fprintf(&line, "%s left %d unmeasured (%s", and, len(walk.Missing)+walk.MissingOmitted, strings.Join(missing, ", "))
		if walk.MissingOmitted > 0 {
			fmt.Fprintf(&line, ", and %d more", walk.MissingOmitted)
		}
		line.WriteString(")")
	}
	return line.String()
}

type sweepOutcome struct {
	last         volumeUsage
	freed        int64
	freedPoints  float64
	reason       string
	deletions    int
	report       bool
	settingsStop bool
}

type sweepDir struct {
	root   ReclaimableRoot
	shard  string
	handle *dirHandle
}

func (d *sweepDir) pathOf(name string) string {
	return filepath.Join(d.root.Path, d.shard, name)
}

type sweepEntry struct {
	path  string
	dir   *sweepDir
	name  string
	at    time.Time
	isDir bool
}

func (t *trimmer) sweep(ctx context.Context, set shimwire.LauncherVolumeTrim, first volumeUsage) sweepOutcome {
	start := t.now()
	deadline := start.Add(volumeSweepBudget)
	cutoff := start.Add(-time.Duration(set.MinAgeMinutes) * time.Minute)
	out := sweepOutcome{last: first}
	under := make([]string, len(t.roots))
	for at, root := range t.roots {
		under[at] = filepath.Clean(root.Path)
	}
	passed := &passedOver{logf: t.logf, roots: t.roots, count: map[string]int{}}
	defer contain(passed.said)

	used := readUsedPaths(t.procRoot, under, t.self)
	usedAt := t.now()
	if len(used.Refused) > 0 {
		t.carryRefused(used.Refused)
		out.reason = fmt.Sprintf("a /proc read the kernel refused before anything was deleted, so nothing was (%s)", refusalsSaid(used.Refused))
		out.report = first.Percent() > float64(set.LowPercent)
		return out
	}

	var dirs []*sweepDir
	defer func() { closeDirs(dirs) }()
	entries, cut, bySettings := t.list(ctx, used, cutoff, deadline, passed, &dirs)
	if cut != "" {
		out.reason = cut
		out.settingsStop = bySettings
		out.report = first.Percent() > float64(set.LowPercent)
		return out
	}
	slices.SortStableFunc(entries, func(a, b sweepEntry) int {
		return cmp.Or(a.at.Compare(b.at), strings.Compare(a.path, b.path))
	})
	var remover entryRemover
	if len(entries) > 0 {
		started, err := t.removals(t.cover, dirs)
		if err != nil {
			out.reason = fmt.Sprintf("the sweep's deleter could not be started, so nothing was deleted: %v", err)
			out.report = first.Percent() > float64(set.LowPercent)
			contain(func() { t.logf(volumeTrimLog+"%s", out.reason) })
			return out
		}
		remover = started
		defer remover.close()
	}

	previous := first
	stalled := 0
	sinceRead := 0
	readFailed := false
	halt := t.haltCheck(ctx, deadline)
	var heldSaid []string
	guard := func(entry sweepEntry) (bool, error) {
		if t.now().Sub(usedAt) >= volumeUsedPathsMaxAge {
			used = readUsedPaths(t.procRoot, under, t.self, remover.process())
			usedAt = t.now()
			if len(used.Refused) > 0 {
				t.carryRefused(used.Refused)
				return false, &sweepHalt{reason: fmt.Sprintf("a /proc read the kernel refused while the sweep ran, so it kept what it had deleted and stopped (%s)", refusalsSaid(used.Refused))}
			}
		}
		if used.Holds(entry.dir.root.Path) {
			if !slices.Contains(heldSaid, entry.dir.root.Path) {
				heldSaid = append(heldSaid, entry.dir.root.Path)
				t.logf(volumeTrimLog+"the reclaimable root %s was taken open by a process of the pod after the listing and its entries are skipped while it is held", entry.dir.root.Path)
			}
			return false, nil
		}
		return !used.Covers(entry.path), nil
	}
	for _, entry := range entries {
		if reason, settingsStop := t.halted(ctx, deadline); reason != "" {
			out.reason, out.settingsStop = reason, settingsStop
			break
		}
		clear, err := guard(entry)
		if err != nil {
			out.reason = err.Error()
			break
		}
		if !clear {
			continue
		}
		removed, ended := t.remove(remover, entry, passed, halt, guard)
		var stopped *sweepHalt
		if errors.As(ended, &stopped) {
			out.reason, out.settingsStop = stopped.reason, stopped.bySettings
			break
		}
		if ended != nil {
			out.reason = fmt.Sprintf("the sweep's deleter ended after %d deletions, so the sweep kept what it had deleted and stopped: %v", out.deletions, ended)
			contain(func() { t.logf(volumeTrimLog+"%s", out.reason) })
			break
		}
		if !removed {
			continue
		}
		out.deletions++
		sinceRead++
		if sinceRead < volumeSweepReadEvery {
			continue
		}
		reading, err := t.readUsage(t.volumeRoot)
		if err != nil {
			out.reason = fmt.Sprintf("the volume could not be read after %d deletions: %v", out.deletions, err)
			readFailed = true
			break
		}
		sinceRead = 0
		out.last = reading
		if reading.Percent() <= float64(set.LowPercent) {
			out.reason = fmt.Sprintf("the volume is back at the low mark %d%%", set.LowPercent)
			break
		}
		if reading.UsedBytes >= previous.UsedBytes {
			stalled++
		} else {
			stalled = 0
		}
		previous = reading
		if stalled >= volumeSweepStallReadings {
			out.reason = fmt.Sprintf("%d readings in a row showed no decrease, so deleting more of the cache frees nothing", stalled)
			break
		}
	}
	if out.reason == "" {
		out.reason = fmt.Sprintf("no entry is eligible: every one of the %d the sweep listed was deleted or skipped", len(entries))
	}
	if sinceRead > 0 && !readFailed {
		if reading, err := t.readUsage(t.volumeRoot); err != nil {
			contain(func() { t.logf(volumeTrimLog+"the volume could not be read at the end of the sweep: %v", err) })
		} else {
			out.last = reading
		}
	}
	out.freed = int64(first.UsedBytes) - int64(out.last.UsedBytes)
	out.freedPoints = first.Percent() - out.last.Percent()
	out.report = out.last.Percent() > float64(set.LowPercent)
	return out
}

func (t *trimmer) halted(ctx context.Context, deadline time.Time) (reason string, bySettings bool) {
	switch {
	case ctx.Err() != nil:
		return "the container is stopping", false
	case !t.trimming():
		return "the trimmer was stopped", true
	case !t.now().Before(deadline):
		return fmt.Sprintf("the sweep's %s budget ran out", volumeSweepBudget), false
	}
	return "", false
}

type sweepHalt struct {
	reason     string
	bySettings bool
}

func (h *sweepHalt) Error() string { return h.reason }

func (t *trimmer) haltCheck(ctx context.Context, deadline time.Time) func() error {
	return func() error {
		if reason, bySettings := t.halted(ctx, deadline); reason != "" {
			return &sweepHalt{reason: reason, bySettings: bySettings}
		}
		return nil
	}
}

func refusalsSaid(refused []string) string {
	if len(refused) <= shimwire.VolumeReportRefusedReads {
		return strings.Join(refused, "; ")
	}
	return fmt.Sprintf("%s; and %d more", strings.Join(refused[:shimwire.VolumeReportRefusedReads], "; "), len(refused)-shimwire.VolumeReportRefusedReads)
}

type passedOver struct {
	logf  func(format string, args ...any)
	roots []ReclaimableRoot
	count map[string]int
}

func (p *passedOver) say(root ReclaimableRoot, format string, args ...any) {
	p.count[root.Path]++
	if p.count[root.Path] <= volumePassedOverLines {
		p.logf(format, args...)
	}
}

func (p *passedOver) said() {
	for _, root := range p.roots {
		if more := p.count[root.Path] - volumePassedOverLines; more > 0 {
			p.logf(volumeTrimLog+"%d more entries of the reclaimable root %s were passed over in this sweep, past the first %d named above", more, root.Path, volumePassedOverLines)
		}
	}
}

func (t *trimmer) list(ctx context.Context, used usedPaths, cutoff, deadline time.Time, passed *passedOver, dirs *[]*sweepDir) (entries []sweepEntry, cut string, bySettings bool) {
	halt := t.haltCheck(ctx, deadline)
	add := func(from *sweepDir, name string, isDir bool) bool {
		if reason, settingsStop := t.halted(ctx, deadline); reason != "" {
			cut, bySettings = reason, settingsStop
			return false
		}
		path := from.pathOf(name)
		switch ok, why, err := entryKindOK(from.handle, name, from.root.Entry); {
		case errors.Is(err, fs.ErrNotExist):
			return true
		case err != nil:
			passed.say(from.root, volumeTrimLog+"%q could not be read and is passed over: %v", path, err)
			return true
		case !ok:
			passed.say(from.root, volumeTrimLog+"%q is passed over: %s", path, why)
			return true
		}
		at, err := newestModTime(from.handle, name, halt)
		var stopped *sweepHalt
		switch {
		case errors.As(err, &stopped):
			cut, bySettings = stopped.reason, stopped.bySettings
			return false
		case errors.Is(err, fs.ErrNotExist):
			return true
		case err != nil:
			passed.say(from.root, volumeTrimLog+"the age of %q could not be read and it is passed over: %v", path, err)
			return true
		}
		eligible := cutoff
		if from.root.Entry == GoCacheEntries {
			eligible = cutoff.Add(-goCacheMtimeSlack)
		}
		if at.After(eligible) {
			return true
		}
		entries = append(entries, sweepEntry{path: path, dir: from, name: name, at: at, isDir: isDir})
		return true
	}

	for _, reclaimable := range t.roots {
		handle, err := openVolumeDir(reclaimable.Path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			t.logf(volumeTrimLog+"the reclaimable root %s is not there and is skipped", reclaimable.Path)
			continue
		case err != nil:
			t.logf(volumeTrimLog+"the reclaimable root %s could not be opened and is skipped: %v", reclaimable.Path, err)
			continue
		}
		root := &sweepDir{root: reclaimable, handle: handle}
		*dirs = append(*dirs, root)
		if used.Holds(reclaimable.Path) {
			t.logf(volumeTrimLog+"the reclaimable root %s is held open by a process of the pod and is skipped whole", reclaimable.Path)
			continue
		}
		children, err := handle.ReadDir()
		if err != nil {
			t.logf(volumeTrimLog+"the reclaimable root %s could not be listed and is skipped: %v", reclaimable.Path, err)
			continue
		}
		if reclaimable.Entry == GoCacheEntries {
			if others := goCacheNotShards(children); others > 0 {
				t.logf(volumeTrimLog+"the Go build cache root %s holds %d directories not named as a shard is, two lowercase hex digits, and they are passed over", reclaimable.Path, others)
			}
		}
		for _, child := range children {
			switch reclaimable.Entry {
			case GoBuildTrees:
				if !isGoBuildTree(child.Name()) {
					continue
				}
			case GoCacheEntries:
				if !child.IsDir() || !isGoCacheShard(child.Name()) {
					continue
				}
				listed, shard := t.listShard(root, child.Name(), dirs)
				if shard == nil {
					continue
				}
				for _, name := range listed {
					if !strings.HasSuffix(name.Name(), "-a") && !strings.HasSuffix(name.Name(), "-d") {
						continue
					}
					if !add(shard, name.Name(), name.IsDir()) {
						return entries, cut, bySettings
					}
				}
				continue
			case ImmediateChildren:
				if slices.Contains(reclaimable.Except, child.Name()) {
					continue
				}
			}
			if !add(root, child.Name(), child.IsDir()) {
				return entries, cut, bySettings
			}
		}
	}
	return entries, cut, bySettings
}

func isGoCacheShard(name string) bool {
	const hex = "0123456789abcdef"
	return len(name) == 2 && strings.IndexByte(hex, name[0]) >= 0 && strings.IndexByte(hex, name[1]) >= 0
}

func isGoBuildTree(name string) bool {
	digits, found := strings.CutPrefix(name, "go-build")
	if !found || digits == "" {
		return false
	}
	for _, digit := range []byte(digits) {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

func goCacheNotShards(children []fs.DirEntry) int {
	others := 0
	for _, child := range children {
		if child.IsDir() && !isGoCacheShard(child.Name()) {
			others++
		}
	}
	return others
}

func (t *trimmer) listShard(root *sweepDir, name string, dirs *[]*sweepDir) ([]fs.DirEntry, *sweepDir) {
	path := root.pathOf(name)
	handle, err := root.handle.open(name)
	if err != nil {
		t.logf(volumeTrimLog+"the shard %q could not be opened and is skipped: %v", path, err)
		return nil, nil
	}
	shard := &sweepDir{root: root.root, shard: name, handle: handle}
	*dirs = append(*dirs, shard)
	children, err := handle.ReadDir()
	if err != nil {
		t.logf(volumeTrimLog+"the shard %q could not be listed and is skipped: %v", path, err)
		return nil, shard
	}
	return children, shard
}

func closeDirs(dirs []*sweepDir) {
	for _, dir := range dirs {
		_ = dir.handle.Close()
	}
}

func (t *trimmer) remove(remover entryRemover, entry sweepEntry, passed *passedOver, halt func() error, guard func(sweepEntry) (bool, error)) (removed bool, ended error) {
	switch ok, why, err := entryKindOK(entry.dir.handle, entry.name, entry.dir.root.Entry); {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		passed.say(entry.dir.root, volumeTrimLog+"%q could not be read and is passed over: %v", entry.path, err)
		return false, nil
	case !ok:
		passed.say(entry.dir.root, volumeTrimLog+"%q is passed over: %s", entry.path, why)
		return false, nil
	}
	var stopped *sweepHalt
	switch moved, err := t.moved(entry, halt); {
	case errors.As(err, &stopped):
		return false, err
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		passed.say(entry.dir.root, volumeTrimLog+"%q could not be read again before the delete and is passed over: %v", entry.path, err)
		return false, nil
	case moved:
		return false, nil
	}
	if clear, err := guard(entry); err != nil || !clear {
		return false, err
	}
	if err := remover.removeAll(entry.dir, entry.name); err != nil {
		if errors.Is(err, errRemoverGone) {
			return false, err
		}
		passed.say(entry.dir.root, volumeTrimLog+"removing %q failed part way and the sweep passed it over: %v", entry.path, err)
		return false, nil
	}
	return true, nil
}

func (t *trimmer) moved(entry sweepEntry, halt func() error) (bool, error) {
	if entry.isDir {
		return newerThan(entry.dir.handle, entry.name, entry.at, halt)
	}
	info, err := entry.dir.handle.Lstat(entry.name)
	if err != nil {
		return false, err
	}
	return info.ModTime().After(entry.at), nil
}
