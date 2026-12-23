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

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Guest is the memory watch of a pod that runs in a GKE Sandbox microVM (INFRA-3729), which a
// launcher runs in place of the guard (Guard): the microVM's kernel is the pod's own, and its
// out-of-memory killer stops one process rather than the whole sandbox, so the launcher ends
// nothing itself. It steers that kernel, names what the kernel stopped, and logs the pod's memory,
// from what an unprivileged container can read and write.
//
// The score. At each scan, every process of a role (a non-empty Class.Role) that the classifier
// does not protect is raised to oom_score_adj 1000 where it reads lower, its start time read
// again first so that a pid another process took is not raised; so the kernel picks an external
// program a command runs, a language server or an eval kernel before any protected process. Every
// protected process, and the watch's own, that reads above the watch's own starting oom_score_adj
// (its process's, read once at start) is set back to it, which needs no privilege: an agent that
// raises its own score in its in-process shell does not stay raised. A process of no role that the
// classifier does not protect is left as it is. A write that fails is counted, logged once for
// that process (its pid with its start time) and not tried again for as long as it lives. A
// process Oh My Pi starts as a tool process (its bash tool's external programs, the eval kernels,
// `direnv`) writes 1000 into its own oom_score_adj as it starts from Oh My Pi
// 18.18.6-sami.20261128-225428 on (`packages/utils/src/oom-score.ts` there), so the scan finds it
// raised already; any other external program runs at its parent's score until the next scan,
// guestInterval at most.
//
// The kills. The kernel counts each process it kills in the cgroup's oom_kill (memory.events in v2,
// memory.oom_control in v1), and a killed grandchild's exit goes to its parent, not to the
// launcher. So each scan reads the counter after it reads the processes, and keeps every process it
// read, by pid and start time, with what the classifier said of it (Class), its name and its
// resident size (stat's rss). The watch reads the Class and the size again at each scan until a
// pass has read SIGKILL pending in the process (snapshot), so a victim the watch already knew is
// reported with its reads from the last scan whose snapshot came before the pass that showed its
// kill, its size before the kernel freed it. A process a scan reads first has its status read then,
// and one that already shows SIGKILL pending is never named. It counts against the kills pending of
// the burst it was first read in alone, whatever its role, from the pass after that scan on, until
// the first scan after it has left /proc, and for no burst where none was pending then (snapshot).
// What that first read costs is in the rule's one limit (below). A process is named as killed only
// on the evidence the kernel's kill leaves, read after the counter rose: the out-of-memory kill
// raises the counter, then sends SIGKILL to the victim's thread group, and that SIGKILL stays
// pending in the victim's ShdPnd, the signals pending for its whole thread group, while its memory
// is freed, through its exit and while it is a zombie, until its parent reaps it. SigPnd, a
// thread's own, is no evidence: the kernel adds SIGKILL to it in each thread of a process that any
// fatal signal is ending, such as the SIGTERM of role-init's drain (sigkillPending).
//
// So while kills are pending, each evidence pass (attribute) reads the status of every process the
// watch holds (a zombie among them, which the scan leaves out) that has not shown the kill, and one
// whose ShdPnd has SIGKILL, and whose stat, read after that status, has the start time the watch
// holds, has shown it. Its status is never read again, and it is a candidate of every pass until
// one settles it, by naming it or setting it aside; a settled process is evidence for no kill while
// the watch holds it, so a victim still freeing its memory, or a zombie, is evidence for one kill
// alone. The rule of every pass is one: it names a process only on the evidence that process shows,
// so a delay may leave a kill unnamed, and it names a wrong process only within the rule's one
// limit (below). Each pass first sets aside the candidates of a role whose session has ended
// (below), and names the rest, in pid order, one kill each, where they, counted with each process
// of the burst that shows SIGKILL and that no pass may name (counted), are no more than the kills
// pending. Where they are more, it reads the counter again. Where that read rose, the kernel has
// killed again since the last read: the pass names and settles none of the rest, and leaves them,
// with every read of them, to the next pass, which judges them against the larger count. That is
// the one case where a pass carries, and it carries after it has set aside the candidates of a role
// whose session has ended, which the next pass would set aside as well: a role's session that has
// ended stays ended for the burst (sessionEnded). Where that read did not rise, the evidence does
// not say which of them the kernel killed, and the pass sets the rest all aside, to count until the
// burst ends, or each until the first scan after it has left /proc. A pass that does not carry so
// decides every candidate, and a burst never ends with one left. A burst ends once no kill of it is
// pending. The end of its wait (unnamed) ends it and settles each process it counted (endBurst), so
// a later burst neither names nor counts it. A pass that names every kill pending ends it too, and
// has nothing to settle: it names only where its candidates and the counted processes are no more
// than the kills pending, so it held no counted process. A process is never named because it left
// /proc, or because it ranked first before the rise: a command that exits by itself in that second
// leaves as well.
//
// A role's session ends with a SIGKILL its role-init sends: once the role's shim has exited,
// role-init sends SIGTERM to every process of the role, waits up to its drain for them to go, and
// sends SIGKILL to each one left, a descendant of its own, through a pidfd on it
// (internal/launcher's killDescendants; the launcher's sweep of the role's user namespace ends
// whatever outlives role-init), which shows in ShdPnd as the kernel's does; on the stop path it
// sends that SIGKILL as soon as it has reaped the shim. So the watch keeps,
// for each role, the time it last saw a session process of that role (Class.Session) leave /proc
// (leftAt): its stat gone or back with another start time (gone), where a zombie has not left.
// Every such SIGKILL comes after a session process of its role has left, so each pass reads the
// session processes it holds once, after its status reads, and records each departure that read
// sees before it judges any candidate: a SIGKILL of role-init's that a status read saw came after
// its role's departure, which that later read sees, and the departure ends the role's session at
// that same pass. Each such SIGKILL reaches the role's own processes alone, so the pass judges
// every other role's candidates as ever. A scan lets go of a session process it no longer holds
// only once it has left, and records the departure then; it keeps a zombie. A role whose session
// process left no earlier than GuestConfig.SessionDrain before the burst's first rise, or during
// its wait, names nothing for the rest of the burst (sessionEnded): each of its candidates is set
// aside, and counts against no kill, so that the set-aside does not block another role's real
// victim. The kills stay pending, to end unnamed, unless a pass names another process in the
// victim's place within the rule's one limit (below). A process of that role that the watch counts
// already is not set aside, and goes on counting, within the same limit. In an issue pod the
// launcher sets SessionDrain to 3 s, role-init's 2 s drain and a second more for its kill to land.
// The controller's pod has no role-init: once its shim has exited, the launcher, PID 1, drains the
// exited generation itself, with SIGTERM over the container's processes, up to its stop grace for
// them to go, and SIGKILL to each one left. That drain's SIGKILL is the session's end there, read
// as role-init's is above, so there the launcher sets SessionDrain to its stop grace and a second
// more (controllerSessionDrain, packages/daemon/internal/launcher/memoryguard.go). The launcher's
// classifier counts every direct child of the shim as a session process, by its place in the tree,
// the agent and the shim's other children (the secrets renewer, the jj of a workspace read, the
// CodeGraph warm-up) alike, which costs kills left unnamed, and a wrong name only within the rule's
// one limit (below). A session process that shows the kill before it leaves, as an agent the kernel
// killed does while it is a zombie its shim has not reaped, is named as any process is, unless the
// watch sees a session process of its role leave, itself among them, before the pass that settles
// it has read the session processes after its status reads: that departure sets it aside, as above.
//
// The kernel shows that evidence only while it reaps the victim, 51 to 85 ms for a 1.5 GiB
// process its parent reaps at once, and a scan every guestInterval alone named such a victim 3
// times of 5. So on cgroup v2 the watch also wakes on the file-modified event of memory.events,
// which the kernel raises whenever one of its counters changes (wake): it reads the counter at
// once, and while kills are pending it runs the evidence pass at once over the processes the last
// scan left it, and again after each pause of wakeRereads while kills stay pending, since the
// kernel raises the counter just before it sends the SIGKILL. It runs those passes once for each
// rise of the counter: at the wake whose read rose, or at the first wake after a scan that read
// the rise, since the rise's own event can come just after that scan's read. Any other wake while
// kills are pending reads the counter alone, so a stream of max and high events from a pod under
// pressure does not read statuses for the whole wait, and the scans go on reading. The scan stays
// the fallback, and it is the only pass where the cgroup is v1, whose memory.oom_control raises no
// such event, or where the watch of the event cannot start or ends, each of which has one line.
// The scan and the wake run the same pass, and neither depends on a pass having completed. The
// kills no process has been named for by guestKillWait after the burst's latest rise have one
// unnamed line, with the pod's memory at its first rise, and no role is told of them.
//
// The rule has one documented limit, where a pass can name a process in a kernel victim's place
// or leave the victim's kill unnamed. docs/kubernetes/memory-in-a-microvm-pod.md ("What the sign does not show") is its
// one statement: its class, its known cases and the SIGKILL senders of a microVM pod. This
// package's comments, and the launcher's, refer to that statement and do not repeat it.
//
// Each killed process has the guard's own endedLine, with its resident size at the last scan whose
// snapshot came before the pass that showed its kill and the pod's memory at the burst's first
// rise, the kernel as its rule and its sizes (ruleKernel, sizesKernel: the kernel chose it, by
// sizes of its own), no parent's size taken off (less_parent=0), no read at the mark (new_read=-),
// and no warm-up set and no first kill (warm_up=- first=-), since no decision of the guard's chose
// it and the watch ignores Class.WarmUp, and a Kill to the sink with its role, ""
// for a process of no role, the watch's id and its own sequence from 1, as the guard's kills have
// (writeKill), and Cause shimwire.MemoryKillCauseKernel, or shimwire.MemoryKillCauseKernelProtected
// for a process the classifier protected: one of the processes that run the role's session, whose
// end the role is told of in its own words.
//
// The hour. Each hour from its start, one line gives the cgroup's usage, its working set (the usage
// less the inactive file pages, cAdvisor's figure), each with its high and when, memory.stat's
// anonymous, file, inactive file and shared memory figures, the limit, and the hour's kills,
// unnamed kills, score writes and failed score writes. The usage is read at every scan and
// memory.stat with the limit every guestStatEvery.
//
// The processes. Each hour line, and each process the kernel killed, named or not, has a line
// after it that names each large process of the pod with its role, its size and its executable,
// the guard's processes line with the watch's prefix (guestProcessesLine), each from a read of
// every process made as it is written. The hour line's comes right after it (closeWindow).
// A kill's comes after the kill's own line, named or unnamed: report and unnamed only count each
// kill as owed one, and the scan writes the lines owed once its own work is done, the kills of its
// own pass at once and those of a wake at the first scan after it (writeOwed), so a wake's evidence
// passes, which run while the kernel reaps its victim, read nothing for them and do not wait. A
// process's size is the RssAnon plus the RssShmem of its status, its resident anonymous and shared
// memory (statusSize): the guest kernel is Linux, whose status gives both, where gVisor's status
// gives neither and the guard reads each process's smaps instead.
//
// Without a readable kill counter the watch logs one line and names nothing, and goes on with the
// score and the hour, which do not depend on it. Without a readable /proc it logs one line, raises
// and names nothing, writes each rise of the counter as one unnamed line at once, and goes on with
// the hour from the cgroup, its processes lines naming no process.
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

// GuestConfig is what a guest watch reads, whom it asks, and where it reports.
type GuestConfig struct {
	Proc         string
	Cgroup       string
	Classify     Classifier
	Sink         func(Kill)
	Logf         func(format string, args ...any)
	Clock        Clock
	SessionDrain time.Duration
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

// NewGuest is a guest watch of cfg, with an id of its own.
func NewGuest(cfg GuestConfig) *Guest {
	g := &Guest{
		killWriter:    newKillWriter(cfg.Logf, cfg.Sink),
		proc:          cmp.Or(cfg.Proc, "/proc"),
		cgroupDir:     cfg.Cgroup,
		classify:      cfg.Classify,
		clock:         cfg.Clock,
		self:          os.Getpid(),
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

// ID is the watch's own id, random for each watch, which every kill report carries: with the
// report's sequence it names one kill, so a report sent twice is applied once.
func (g *Guest) ID() string { return g.id }

// Run watches until ctx ends: one start line, then a scan every guestInterval, and between two
// scans a wake at each file-modified event of memory.events (wake), on this one goroutine, so the
// wake and the scan share the watch's state with no lock. A wake does not move the next scan, which
// comes guestInterval after the last one however many events come between. Where the event's watch
// ends, the watch has one line, with the error that ended it, and goes on with the scan alone. A
// step that panics turns the watch off for good with one line and stops its wake (step), and Run
// waits for ctx.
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
