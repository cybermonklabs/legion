package memoryguard

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

type Guest struct {
	killWriter
	proc                string
	cgroupDir           string
	classify            Classifier
	clock               Clock
	self                int
	pageSize            uint64
	writeScore          func(path string, value []byte) error
	watchModified       func(path string) (*fileWatch, error)
	pause               func(time.Duration)
	processesStatusRead func(pid int)

	cgroup        cgroupFiles
	watching      bool
	start         int64
	startText     []byte
	scoreFailures map[int]uint64
	countsKills   bool
	kills         uint64
	wakes         *fileWatch
	rereadsRun    bool
	known         map[procKey]*watched
	sessionDrain  time.Duration
	sessionLeft   map[string]time.Time
	pending       uint64
	deadline      time.Time
	riseAt        time.Time
	riseMemory    killMemory
	window        guestWindow
	owed          uint64
	usage         figure
	stat          cgroupStat
	limit         figure
	statAt        time.Time
	small         []byte
	status        []byte
}

type GuestConfig struct {
	Proc         string
	Cgroup       string
	Classify     Classifier
	Sink         func(Kill)
	Logf         func(format string, args ...any)
	Clock        Clock
	SessionDrain time.Duration
	// Self is the PID of the watch's own process, which it never raises; zero is os.Getpid(). A test
	// sets a PID no kernel assigns, so the processes of its fake /proc can carry any PID.
	Self int
}

const guestInterval = time.Duration(shimwire.MemoryGuardIntervalDefault) * time.Millisecond

const guestStatEvery = 5 * time.Second

const guestKillWait = 2 * time.Second

const raisedScore = 1000

var raisedScoreText = []byte(strconv.Itoa(raisedScore))

type watched struct {
	key        procKey
	class      Class
	executable string
	resident   uint64
	evidence   evidence
}

type evidence uint8

const (
	unshown evidence = iota
	shown
	settled
	counted
)

type fileWatch struct {
	modified <-chan struct{}
	stop     func()
	err      error
}

var errWatchIgnored = errors.New("the kernel dropped the watch (IN_IGNORED), as it does once the file goes away")

type killMemory struct{ reading, counter, shmem, limit uint64 }

type guestWindow struct {
	start, end           time.Time
	current, currentHigh figure
	currentHighAt        time.Time
	workingSet           figure
	workingSetHigh       figure
	workingSetHighAt     time.Time
	oomKills, unnamed    uint64
	raised, unraised     uint64
}

func NewGuest(cfg GuestConfig) *Guest {
	g := &Guest{
		killWriter:    newKillWriter(cfg.Logf, cfg.Sink),
		proc:          cmp.Or(cfg.Proc, "/proc"),
		cgroupDir:     cfg.Cgroup,
		classify:      cfg.Classify,
		clock:         cfg.Clock,
		self:          cmp.Or(cfg.Self, os.Getpid()),
		pageSize:      uint64(os.Getpagesize()),
		writeScore:    writeScoreFile,
		watchModified: watchModified,
		pause:         time.Sleep,
		scoreFailures: map[int]uint64{},
		known:         map[procKey]*watched{},
		sessionDrain:  cfg.SessionDrain,
		sessionLeft:   map[string]time.Time{},
		small:         make([]byte, 64),
	}
	if g.clock == nil {
		g.clock = &wallClock{}
	}
	return g
}

func (g *Guest) ID() string { return g.id }

func (g *Guest) Run(ctx context.Context) {
	defer g.cgroup.close()
	defer g.stopWake()
	if !g.step(g.begin) {
		<-ctx.Done()
		return
	}
	scan := g.clock.After(guestInterval)
	for {
		var modified <-chan struct{}
		if g.wakes != nil {
			modified = g.wakes.modified
		}
		on := true
		select {
		case <-ctx.Done():
			return
		case _, open := <-modified:
			if !open {
				ended := g.wakes.err
				g.stopWake()
				g.logf(guestWakeOffLine, fmt.Sprintf("the watch of %s ended: %v", g.cgroup.kills.path, ended))
				continue
			}
			on = g.step(func() { g.wake(g.clock.Now()) })
		case <-scan:
			if on = g.step(func() { g.tick(g.clock.Now()) }); on {
				scan = g.clock.After(guestInterval)
			}
		}
		if !on {
			<-ctx.Done()
			return
		}
	}
}

func (g *Guest) step(run func()) (on bool) {
	defer func() {
		if p := recover(); p != nil {
			g.logf(guestOffLine, panicReason("panic", p))
			g.stopWake()
			on = false
		}
	}()
	run()
	return true
}

func (g *Guest) begin() {
	now := g.clock.Now()
	version, dir, cgroupErr := g.findCgroup()
	g.cgroup = newCgroupFiles(version, dir)
	scorePath := filepath.Join(g.proc, "self", "oom_score_adj")
	start, startErr := readScore(scorePath, g.small)
	score := "-"
	if startErr == nil {
		g.start, g.startText = start, strconv.AppendInt(nil, start, 10)
		score = string(g.startText)
	}
	g.logf(guestStartLine, cmp.Or(version, "-"), cmp.Or(dir, "-"), g.cgroup.oomGroup(), score)
	if cgroupErr == nil {
		g.kills, cgroupErr = g.cgroup.readKills()
	}
	if cgroupErr != nil {
		g.logf(guestKillsUnnamedLine, cgroupErr)
	} else {
		g.countsKills = true
		g.watchKills()
	}
	if startErr != nil {
		g.logf(guestOffLine, fmt.Sprintf("no readable starting score in %s: %v", scorePath, startErr))
	} else {
		g.watching = true
	}
	g.window = guestWindow{start: now, end: now.Add(time.Hour)}
	g.tick(now)
}

func (g *Guest) watchKills() {
	if g.cgroup.version != cgroupV2 {
		g.logf(guestWakeOffLine, "cgroup v1's memory.oom_control raises no file-modified event")
		return
	}
	wakes, err := g.watchModified(g.cgroup.kills.path)
	if err != nil {
		g.logf(guestWakeOffLine, err)
		return
	}
	g.wakes = wakes
}

func (g *Guest) stopWake() {
	if g.wakes != nil {
		g.wakes.stop()
	}
	g.wakes = nil
}

func (g *Guest) findCgroup() (version, dir string, err error) {
	if g.cgroupDir == "" {
		return findCgroup(g.proc)
	}
	if version := cgroupVersionOf(g.cgroupDir); version != "" {
		return version, g.cgroupDir, nil
	}
	return "", g.cgroupDir, fmt.Errorf("%s holds no memory cgroup file", g.cgroupDir)
}

func (g *Guest) tick(now time.Time) {
	g.hour(now)
	t, classes := g.look()
	if g.countsKills {
		g.nameKills(now, t, classes)
	}
	g.writeOwed(now)
}

func (g *Guest) nameKills(now time.Time, t *Table, classes map[int]Class) {
	g.count(now)
	if t == nil {
		g.unnamed(g.pending)
		return
	}
	if g.pending > 0 {
		g.attribute(now)
	}
	g.snapshot(now, t, classes)
}

var wakeRereads = [...]time.Duration{
	1 * time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond, 8 * time.Millisecond, 16 * time.Millisecond,
}

func (g *Guest) wake(now time.Time) {
	g.count(now)
	if g.pending == 0 || g.rereadsRun {
		return
	}
	g.rereadsRun = true
	if !g.watching {
		g.unnamed(g.pending)
		return
	}
	g.attribute(now)
	for _, d := range wakeRereads {
		if g.pending == 0 {
			return
		}
		g.pause(d)
		g.attribute(now)
	}
}

func (g *Guest) look() (*Table, map[int]Class) {
	if !g.watching {
		return nil, nil
	}
	t, err := Scan(g.proc)
	if err != nil {
		g.watching = false
		clear(g.known)
		g.logf(guestOffLine, fmt.Sprintf("cannot list the processes in %s: %v", g.proc, err))
		return nil, nil
	}
	classes := g.classify.classes(t)
	g.score(t, classes)
	return t, classes
}

func (g *Guest) score(t *Table, classes map[int]Class) {
	for pid, start := range g.scoreFailures {
		if p, held := t.byPID[pid]; !held || p.StartTime != start {
			delete(g.scoreFailures, pid)
		}
	}
	for pid, p := range t.byPID {
		class := classes[pid]
		protected := class.Protected || pid == g.self
		if !protected && class.Role == "" {
			continue
		}
		if _, failed := g.scoreFailures[pid]; failed {
			continue
		}
		path := filepath.Join(g.proc, strconv.Itoa(pid), "oom_score_adj")
		adj, err := readScore(path, g.small)
		if err != nil {
			continue
		}
		want, text := int64(raisedScore), raisedScoreText
		if protected {
			if adj <= g.start {
				continue
			}
			want, text = g.start, g.startText
		} else if adj >= raisedScore {
			continue
		}
		if start, err := ReadStartTime(g.proc, pid); err != nil || start != p.StartTime {
			continue
		}
		if err := g.writeScore(path, text); err != nil {
			g.scoreFailures[pid] = p.StartTime
			g.window.unraised++
			g.logf(guestScoreFailedLine, pid, p.StartTime, want, err)
			continue
		}
		g.window.raised++
	}
}

func (g *Guest) count(now time.Time) {
	n, err := g.cgroup.readKills()
	if err != nil || n == g.kills {
		return
	}
	if n < g.kills {
		g.kills = n
		return
	}
	rise := n - g.kills
	g.kills = n
	g.window.oomKills += rise
	if g.pending == 0 {
		g.riseAt, g.riseMemory = now, g.memoryNow()
	}
	g.pending += rise
	g.deadline = now.Add(guestKillWait)
	g.rereadsRun = false
}

func (g *Guest) snapshot(now time.Time, t *Table, classes map[int]Class) {
	for pid, p := range t.byPID {
		key := procKey{pid: pid, start: p.StartTime}
		w := g.known[key]
		if w == nil {
			w = &watched{key: key, executable: processName(p)}
			if g.showsKill(w) {
				w.evidence = settled
				if g.pending > 0 {
					w.evidence = counted
				}
			}
			g.known[key] = w
		} else if w.evidence != unshown {
			continue
		}
		w.class = classes[pid]
		w.resident = p.Resident * g.pageSize
	}
	for key, w := range g.known {
		p, held := t.byPID[key.pid]
		if held && p.StartTime == key.start {
			continue
		}
		if _, unread := t.unread[key.pid]; !held && unread {
			continue
		}
		if w.evidence == shown {
			continue
		}
		if (w.session() || w.evidence == counted) && !g.gone(w) {
			continue
		}
		if w.session() {
			g.leftAt(w, now)
		}
		delete(g.known, key)
	}
}

func (g *Guest) attribute(now time.Time) {
	for _, w := range g.known {
		if w.evidence == unshown && g.showsKill(w) {
			w.evidence = shown
		}
	}
	g.departed(now)
	var candidates []*watched
	var neverNamed uint64
	for _, w := range g.known {
		if w.evidence == counted {
			neverNamed++
			continue
		}
		if w.evidence != shown {
			continue
		}
		if g.sessionEnded(w.class.Role) {
			w.evidence = settled
			continue
		}
		candidates = append(candidates, w)
	}
	if neverNamed+uint64(len(candidates)) > g.pending {
		before := g.pending
		g.count(now)
		if g.pending > before {
			return
		}
		for _, w := range candidates {
			w.evidence = counted
		}
	} else {
		slices.SortFunc(candidates, func(a, b *watched) int { return cmp.Compare(a.key.pid, b.key.pid) })
		for _, w := range candidates {
			w.evidence = settled
			g.report(w)
		}
		g.pending -= uint64(len(candidates))
	}
	if !now.Before(g.deadline) {
		g.unnamed(g.pending)
	}
}

func (g *Guest) departed(now time.Time) {
	for _, w := range g.known {
		if w.session() && !g.sessionEnded(w.class.Role) && g.gone(w) {
			g.leftAt(w, now)
		}
	}
}

func (w *watched) session() bool { return w.class.Session && w.class.Role != "" }

func (g *Guest) leftAt(w *watched, at time.Time) { g.sessionLeft[w.class.Role] = at }

func (g *Guest) sessionEnded(role string) bool {
	left, ok := g.sessionLeft[role]
	return ok && !left.Before(g.riseAt.Add(-g.sessionDrain))
}

func (g *Guest) gone(w *watched) bool {
	start, err := ReadStartTime(g.proc, w.key.pid)
	if err != nil {
		return fault.ProcError(fault.ProcAlive, err).Class == fault.Gone
	}
	return start != w.key.start
}

func (g *Guest) showsKill(w *watched) bool {
	status, err := g.readStatus(w.key.pid)
	if err != nil || !sigkillPending(status) {
		return false
	}
	start, err := ReadStartTime(g.proc, w.key.pid)
	return err == nil && start == w.key.start
}

const sigkillBit = 1 << (syscall.SIGKILL - 1)

func sigkillPending(status []byte) bool {
	mask, ok := keyValue(status, "ShdPnd")
	if !ok {
		return false
	}
	n, err := strconv.ParseUint(string(bytes.TrimSpace(mask)), 16, 64)
	return err == nil && n&sigkillBit != 0
}

func (g *Guest) report(w *watched) {
	m := g.riseMemory
	cause := shimwire.MemoryKillCauseKernel
	if w.class.Protected {
		cause = shimwire.MemoryKillCauseKernelProtected
	}
	g.writeKill(Kill{
		LauncherMemoryKill: shimwire.LauncherMemoryKill{
			PID: w.key.pid, Executable: w.executable, SizeBytes: w.resident,
			ReadingBytes: m.reading, CounterBytes: m.counter, LimitBytes: m.limit, At: g.riseAt, Cause: cause,
		},
		Role: w.class.Role, Rule: ruleKernel, Sizes: sizesKernel,
	}, m.shmem, true)
	g.owed++
}

func (g *Guest) unnamed(n uint64) {
	g.endBurst()
	if n == 0 {
		return
	}
	g.window.unnamed += n
	m := g.riseMemory
	g.logf(guestKilledUnnamedLine, n, g.kills, m.reading, m.counter, m.shmem, m.limit)
	g.owed += n
}

func (g *Guest) endBurst() {
	g.pending = 0
	for _, w := range g.known {
		if w.evidence == counted {
			w.evidence = settled
		}
	}
}

func (g *Guest) memoryNow() killMemory {
	g.stat, g.limit = g.cgroup.readStat(), g.cgroup.readLimit()
	return killMemory{reading: g.stat.anon.n, counter: g.cgroup.readUsage().n, shmem: g.stat.shmem.n, limit: g.reportLimit()}
}

func (g *Guest) reportLimit() uint64 {
	if g.limit.ok {
		return g.limit.n
	}
	data, err := os.ReadFile(filepath.Join(g.proc, "meminfo"))
	if err != nil {
		return 0
	}
	total, _ := meminfoBytes(data, "MemTotal")
	return total
}

func (g *Guest) hour(now time.Time) {
	if !now.Before(g.window.end) {
		g.closeWindow(now)
		start, end := nextWindow(g.window.end, now)
		g.window = guestWindow{start: start, end: end}
	}
	if g.statAt.IsZero() || now.Sub(g.statAt) >= guestStatEvery {
		g.statAt = now
		g.stat, g.limit = g.cgroup.readStat(), g.cgroup.readLimit()
	}
	g.usage = g.cgroup.readUsage()
	if !g.usage.ok {
		return
	}
	w := &g.window
	w.current = g.usage
	if !w.currentHigh.ok || g.usage.n > w.currentHigh.n {
		w.currentHigh, w.currentHighAt = g.usage, now
	}
	if !g.stat.inactiveFile.ok {
		return
	}
	w.workingSet = figure{n: g.usage.n - min(g.usage.n, g.stat.inactiveFile.n), ok: true}
	if !w.workingSetHigh.ok || w.workingSet.n > w.workingSetHigh.n {
		w.workingSetHigh, w.workingSetHighAt = w.workingSet, now
	}
}

func (g *Guest) closeWindow(now time.Time) {
	w := &g.window
	g.logf(guestHourLine, stamp(w.start), stamp(w.end),
		w.current, w.currentHigh, stampOrDash(w.currentHighAt),
		w.workingSet, w.workingSetHigh, stampOrDash(w.workingSetHighAt),
		g.stat.anon, g.stat.file, g.stat.inactiveFile, g.stat.shmem, g.limit,
		figure{n: w.oomKills, ok: g.countsKills}, figure{n: w.unnamed, ok: g.countsKills},
		figure{n: w.raised, ok: g.watching}, figure{n: w.unraised, ok: g.watching})
	g.writeProcesses(triggerHour, w.start, now)
}

func (g *Guest) writeOwed(now time.Time) {
	for ; g.owed > 0; g.owed-- {
		g.writeProcesses(triggerKill, g.window.start, now)
	}
}

func (g *Guest) writeProcesses(trigger string, window, now time.Time) {
	reading, limit := g.cgroup.readUsage(), g.cgroup.readLimit()
	var ps []scannedProcess
	var unread int
	if g.watching {
		if t, err := Scan(g.proc); err == nil {
			ps, unread = g.sizeAll(t)
		}
	}
	head := fmt.Sprintf(guestProcessesLine, trigger, stamp(window), stamp(now), reading, limit)
	g.logf("%s", processesLineOf(head, ps, unread, 0))
}

func (g *Guest) sizeAll(t *Table) (ps []scannedProcess, unread int) {
	classes := g.classify.classes(t)
	ps = make([]scannedProcess, 0, len(t.byPID))
	for pid, p := range t.byPID {
		if g.processesStatusRead != nil {
			g.processesStatusRead(pid)
		}
		status, err := g.readStatus(pid)
		if err != nil {
			unread++
			continue
		}
		size, ok := statusSize(status)
		if !ok {
			unread++
			continue
		}
		ps = append(ps, scannedProcess{key: procKey{pid: pid, start: p.StartTime}, class: classes[pid], size: size, executable: processName(p),
			cpuTicks: p.cpuTicks, cpuRead: p.cpuRead})
	}
	unread += t.unlistedUnread()
	rankScanned(ps)
	return ps, unread
}

func (g *Guest) readStatus(pid int) ([]byte, error) {
	status, err := readAll(filepath.Join(g.proc, strconv.Itoa(pid), "status"), g.status)
	g.status = status
	return status, err
}

func statusSize(status []byte) (uint64, bool) {
	anon, ok := meminfoBytes(status, "RssAnon")
	if !ok {
		return 0, false
	}
	shmem, ok := meminfoBytes(status, "RssShmem")
	if !ok {
		return 0, false
	}
	return anon + shmem, true
}

func stampOrDash(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return stamp(t)
}

func readScore(path string, buf []byte) (int64, error) {
	data, err := readHead(path, buf)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(string(bytes.TrimSpace(data)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s reads %q", path, data)
	}
	return n, nil
}

func writeScoreFile(path string, value []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = f.Write(value)
	return errors.Join(err, f.Close())
}
