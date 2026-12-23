//go:build linux

package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"golang.org/x/sys/unix"
)

const (
	memoryGuardLiveEnv        = "LEGION_MEMORY_GUARD_LIVE"
	controllerLiveScenarioEnv = "LEGION_CONTROLLER_LIVE_SCENARIO"
	controllerLiveEnv         = "LEGION_CONTROLLER_LIVE_TEST"
	controllerLiveDirEnv      = "LEGION_CONTROLLER_LIVE_DIR"
	controllerLiveAgentEnv    = "LEGION_CONTROLLER_LIVE_AGENT"
	controllerLiveHoldEnv     = "LEGION_CONTROLLER_LIVE_HOLD"
	controllerLiveRunEnv      = "LEGION_CONTROLLER_LIVE_RUN"
	controllerLiveSizesEnv    = "LEGION_CONTROLLER_LIVE_SIZES"
)

func init() {
	mainHelpers[controllerLiveEnv] = controllerLiveHelper
	mainHelpers[issueLiveEnv] = issueLiveHelper
	guardKeep = append(guardKeep, memoryGuardLiveEnv, controllerLiveScenarioEnv, controllerLiveSizesEnv, issueLiveAgentKillsEnv, issueLiveGrowCapEnv, issueLiveScenarioEnv)
}

const (
	issueLiveAgentKillsEnv = "LEGION_ISSUE_LIVE_AGENT_KILLS"
	issueLiveGrowCapEnv    = "LEGION_ISSUE_LIVE_GROW_CAP_PERCENT"
	issueLiveScenarioEnv   = "LEGION_ISSUE_LIVE_SCENARIO"
	issueLiveEnv           = "LEGION_ISSUE_LIVE_TEST"
	issueLiveDirEnv        = "LEGION_ISSUE_LIVE_DIR"
	issueLiveHoldEnv       = "LEGION_ISSUE_LIVE_HOLD"
	issueLiveCapEnv        = "LEGION_ISSUE_LIVE_CAP"
)

const (
	controllerLiveProc               = "/proc"
	controllerLiveCgroup             = "/sys/fs/cgroup/memory"
	controllerLiveNoLimit            = 1 << 62
	controllerLiveSampleEvery        = 100 * time.Millisecond
	controllerLivePrintEvery         = 10
	controllerLiveStartBound         = 2 * time.Minute
	controllerLiveKillBound          = 5 * time.Minute
	controllerLiveExitBound          = time.Minute
	controllerLiveFallBound          = shimwire.MemoryGuardWaitMax * time.Second
	controllerLiveSettle             = 2 * shimwire.MemoryGuardControllerWaitDefault * time.Second
	controllerLiveReportGrace        = 5 * time.Second
	controllerLiveMappedBound        = 30 * time.Minute
	controllerLivePoolBound          = 5 * time.Minute
	controllerLivePoolGrowers        = 6
	controllerLiveGrowerStep         = 16 << 20
	controllerLiveBandPercent        = 10
	controllerLiveBandBelowMark      = 5
	controllerLiveBandWindow         = time.Minute
	controllerLiveBandHold           = controllerLiveBandWindow + 10*time.Second
	controllerLiveExitSlice          = 5 * time.Millisecond
	controllerLiveStopGrace          = 5 * time.Second
	controllerLiveStopBound          = 30 * time.Second
	controllerLiveDeadlineMargin     = 15 * time.Second
	controllerLiveLineBytes          = 64 << 10
	controllerLiveStamp              = "2006-01-02T15:04:05.000Z07:00"
	controllerLiveOffPrefix          = "launcher: memory guard: off"
	controllerLiveStartedPrefix      = "launcher: memory guard: started "
	controllerLiveEndedPrefix        = "launcher: memory guard: ended "
	controllerLiveFirstKillIntervals = 2

	controllerLiveDeadlineReason = "the test binary's deadline came first: run it with a longer -test.timeout"
)

const (
	controllerLiveGrowScript   = "import time; b=[]; [(b.append(bytearray(64<<20)), time.sleep(0.25)) for _ in iter(int, 1)]"
	controllerLiveMappedScript = `import mmap, os, sys, time
path, n = sys.argv[1], int(sys.argv[2])
fd = os.open(path, os.O_RDWR | os.O_CREAT | os.O_TRUNC, 0o600)
chunk = memoryview(bytes(64 << 20))
written = 0
while written < n:
    written += os.write(fd, chunk[:min(len(chunk), n - written)])
print("mapped: wrote", written, "bytes to", path, flush=True)
m = mmap.mmap(fd, n, mmap.MAP_SHARED, mmap.PROT_READ)
total = 0
for offset in range(0, n, mmap.PAGESIZE):
    total += m[offset]
print("mapped: read", n // mmap.PAGESIZE, "pages, byte sum", total, "- keeping them mapped for 60 s", flush=True)
time.sleep(60)
m.close()
os.close(fd)
print("mapped: done", flush=True)
`
	controllerLiveSharedScript = `import os, signal, subprocess, sys, time
n, pids, grow = int(sys.argv[1]), sys.argv[2], sys.argv[3]
b = bytearray(n)
for i in range(0, n, 4096):
    b[i] = 1
kids = []
for _ in range(3):
    pid = os.fork()
    if pid == 0:
        time.sleep(3600)
        os._exit(0)
    kids.append(pid)
print("shared: parent", os.getpid(), "sleepers", kids, "shared_bytes", n, flush=True)
g = subprocess.Popen([sys.executable, "-c", grow])
print("shared: grower", g.pid, flush=True)
with open(pids + ".tmp", "w") as f:
    f.write("parent %d\nsleeper %s\ngrower %d\n" % (os.getpid(), " ".join(map(str, kids)), g.pid))
os.replace(pids + ".tmp", pids)
g.wait()
print("shared: grower returncode", g.returncode, flush=True)
for k in kids:
    try:
        os.kill(k, signal.SIGKILL)
    except ProcessLookupError:
        print("shared: sleeper", k, "already gone", flush=True)
print("shared: done", flush=True)
`
	controllerLivePoolScript = `import os, subprocess, sys
n, pids, grow = int(sys.argv[1]), sys.argv[2], sys.argv[3]
kids = [subprocess.Popen([sys.executable, "-c", grow]) for _ in range(n)]
print("pool: parent", os.getpid(), "growers", " ".join(str(k.pid) for k in kids), flush=True)
with open(pids + ".tmp", "w") as f:
    f.write("parent %d\ngrower %s\n" % (os.getpid(), " ".join(str(k.pid) for k in kids)))
os.replace(pids + ".tmp", pids)
for k in kids:
    k.wait()
    print("pool: grower", k.pid, "returncode", k.returncode, flush=True)
print("pool: done", flush=True)
`
	controllerLiveBandScript = `import os, sys, time
target, held, hold = int(sys.argv[1]), sys.argv[2], float(sys.argv[3])
def anon_pages():
    with open("/proc/meminfo") as f:
        for line in f:
            if line.startswith("AnonPages:"):
                return int(line.split()[1]) << 10
    sys.exit("band: no AnonPages line in /proc/meminfo")
blocks = []
while True:
    short = target - anon_pages()
    if short < 1 << 20:
        break
    b = bytearray(min(short, 64 << 20))
    for i in range(0, len(b), 4096):
        b[i] = 1
    blocks.append(b)
reading = anon_pages()
print("band: holds", sum(map(len, blocks)), "bytes at AnonPages", reading, "for the target", target, "-", hold, "s with nothing growing", flush=True)
with open(held + ".tmp", "w") as f:
    f.write("%d\n" % reading)
os.replace(held + ".tmp", held)
time.sleep(hold)
print("band: done", flush=True)
`
	controllerLiveSharedPoolScript = `import os, signal, subprocess, sys, time
pids, shared_n = sys.argv[1], int(sys.argv[2])
grow = "import time; b=[]; [(b.append(bytearray(64<<20)), time.sleep(0.25)) for _ in iter(int, 1)]"
sleepers = []
if shared_n:
    b = bytearray(shared_n)
    for i in range(0, shared_n, 4096):
        b[i] = 1
    for _ in range(3):
        pid = os.fork()
        if pid == 0:
            time.sleep(3600)
            os._exit(0)
        sleepers.append(pid)
growers = [subprocess.Popen([sys.executable, "-c", grow]) for _ in range(6)]
with open(pids + ".tmp", "w") as f:
    f.write("parent %d\nsleeper %s\ngrower %s\n" % (os.getpid(), " ".join(map(str, sleepers)), " ".join(str(g.pid) for g in growers)))
os.replace(pids + ".tmp", pids)
print("trace: growers", [g.pid for g in growers], "sleepers", sleepers, flush=True)
for g in growers:
    g.wait()
for p in sleepers:
    try:
        os.kill(p, signal.SIGKILL)
    except ProcessLookupError:
        pass
print("trace: done", flush=True)
`
	controllerLiveLatePoolScript = `import os, signal, subprocess, sys, time
pids, held, go = sys.argv[1], sys.argv[2], sys.argv[3]
shared_n, idle_n, idle_bytes, target = int(sys.argv[4]), int(sys.argv[5]), int(sys.argv[6]), int(sys.argv[7])
grow = "import time; b=[]; [(b.append(bytearray(64<<20)), time.sleep(0.25)) for _ in iter(int, 1)]"
def anon():
    with open("/proc/meminfo") as f:
        for l in f:
            if l.startswith("AnonPages:"):
                return int(l.split()[1]) << 10
sleepers = []
if shared_n:
    b = bytearray(shared_n)
    for i in range(0, shared_n, 4096):
        b[i] = 1
    for _ in range(3):
        pid = os.fork()
        if pid == 0:
            time.sleep(3600)
            os._exit(0)
        sleepers.append(pid)
idle_src = "import time; b=bytearray(%d)\nfor i in range(0, len(b), 4096): b[i] = 1\ntime.sleep(3600)" % idle_bytes
idle = [subprocess.Popen([sys.executable, "-c", idle_src]) for _ in range(idle_n)]
if idle:
    time.sleep(5)
blocks = []
while target:
    short = target - anon()
    if short < (1 << 20):
        break
    x = bytearray(min(short, 64 << 20))
    for i in range(0, len(x), 4096):
        x[i] = 1
    blocks.append(x)
with open(held + ".tmp", "w") as f:
    f.write("%d\n" % anon())
os.replace(held + ".tmp", held)
print("probe: held at AnonPages", anon(), "sleepers", sleepers, "idle", len(idle), flush=True)
while not os.path.exists(go):
    time.sleep(0.05)
growers = [subprocess.Popen([sys.executable, "-c", grow]) for _ in range(6)]
with open(pids + ".tmp", "w") as f:
    f.write("parent %d\nsleeper %s\nidle %s\ngrower %s\n" % (os.getpid(), " ".join(map(str, sleepers)),
            " ".join(str(p.pid) for p in idle), " ".join(str(g.pid) for g in growers)))
os.replace(pids + ".tmp", pids)
print("probe: growers", [g.pid for g in growers], flush=True)
for g in growers:
    g.wait()
    print("probe: grower", g.pid, "returncode", g.returncode, flush=True)
for p in sleepers:
    try:
        os.kill(p, signal.SIGKILL)
    except ProcessLookupError:
        print("probe: sleeper", p, "already gone", flush=True)
for p in idle:
    p.kill()
print("probe: done", flush=True)
`
	controllerLiveCommandPIDs = "command-pids"
	controllerLiveBandHeld    = "band-held"
	controllerLiveLateHeld    = "late-held"
	controllerLiveLateGo      = "late-go"
)

// TestControllerPodMemoryGuardLiveSandbox runs the controller pod's memory guard for real, in the
// launcher that is this container's first process, on the container's own /proc and memory
// cgroup, against one scenario (controllerLiveScenarioEnv). INFRA-3531's Jobs run it in gVisor
// pods of 4 GiB and 8 GiB, whose script builds the test binary with `go test -c` and execs it, so
// the binary is PID 1 and containerInit holds of it as it holds of a deployed launcher: nothing
// here fakes the guard's /proc, cgroup, clock, kill or classifier.
//
// The test runs launcher.Run's single-role form against a daemon end of its own on a TCP
// listener, which answers the hello with the controller pod's default settings
// (memoryguard.ControllerDefaults), reads the launcher's state, and starts one generation: the
// test binary run as `worker-shim`, the shim, whose child is the agent, the test binary copied to
// a path of its own and run as Oh My Pi is. The agent holds a quarter of the limit in anonymous
// memory, every page written, and starts the scenario's command as its own child, as Oh My Pi
// starts a command it runs, and waits on it. The daemon end reads every launcher_memory_kill frame
// the launcher sends. The guard the launcher builds also hands the test each reading it takes and
// each kill, on its own loop (controllerLiveWatch): every scenario prints the time from the
// guard's first reading at or above the mark to its first kill, or that none came, and one that
// kills passes only where that time is within two intervals, the settings' Interval twice, and
// prints whether it came within one; beside it the line prints the kill's own processing, from the
// reading it acted on to the kill (markToKill).
//
// `grow` is a python3 that adds 64 MiB every quarter second. It passes where the command ends by
// SIGKILL (the agent's wait reads the status), the shim and the agent live, and exactly one
// launcher_memory_kill reaches the daemon, naming the grower. `mapped` is a python3 that writes,
// maps and reads a file on the pod's disk (TMPDIR) of 1.5 times the act share of the limit and
// keeps it mapped for 60 seconds. It passes where the guard said it started and nothing ends: no
// report, and the reader exits 0 on its own.
//
// `shared` is the shared-page probe of INFRA-3531's tester: a python3 parent writes a block of 3/8
// of the limit and forks three children that only sleep, each of which, as the parent does, reads
// under gVisor larger than the grower it starts next, `grow`'s. It passes where the first process
// the guard ends is the grower, the one that grew the most and not the largest, the pod lived to
// the verdict line, and the shim and the agent live, and it prints every kill by what the probe
// says the process is.
//
// `pool`, `protpool`, `sharedpool` and `latepool` are the tester's probes of a fast rise, six of
// `grow`'s growers started at once, about 1.5 GiB a second together. In `pool` a python3 starts
// them beside the agent's usual quarter of the limit. In `protpool` the agent holds 60% of the
// limit, protected as Oh My Pi is. In `sharedpool` a python3 parent writes a block of 3/8 of the
// limit and forks three children that only sleep, then starts the growers, beside the agent's
// usual quarter. In `latepool` such a block holds the pod's AnonPages at about 83% of the limit,
// in the band and below the mark, and once the test has read that it holds there, six fresh
// growers start, whose first reads come at or near the mark. Each passes where all of these hold,
// and fails naming the first that does not (awaitTraced): every grower the probe started exited
// within controllerLivePoolBound, a grower still alive there failing the run by its pid, so the pod
// lived through the guard's end of the last of them, also where the guard ended the probe's parent
// first (awaitGrowers); the pod lived to the verdict line and the shim and the agent live; the
// guard's first kill came within two intervals of its first reading at or above the mark
// (markToKill); the guard went on as R1 says (judgeTrace): for the kills of each reading, one, or
// at a reading at or above the urgent share every process the guard may end that grew over its
// window and, where the decision holds one that is not new to the stay, every one new to it with
// memory of its own (R1 of spec versions 39, 41 and 42), whose processes had all exited before a
// later reading of the
// guard's at or above the mark and controllerLiveGrowerStep or more above the reading at those
// kills, while a grower lived, the guard's next kill acted on the first such reading; and the first
// kill of each reading that followed a kill of the same rise (no reading of the guard's below the
// mark between them), at a reading controllerLiveGrowerStep or more above that kill's while a
// grower lived, ended a grower. What the first kill of a run ended fails no run, latepool's
// included: c-gvisor-real counts across a wave the latepool runs at 4 GiB whose first kill ended a
// grower within one interval (6 of 7), and asks the rule of each other's, so each traced scenario
// prints its first kill, whether it came within one interval, what it ended and the rule and the
// sizes the guard's ended line names (`live: first kill …`, printFirstKill). The guard ranks the
// processes new to this stay in the band, those it has read at most once since the band's
// second-to-last reading, right after growth over its window, the largest first, and at the mark
// takes as new those its reads there reached, the band's processes it read once and those started
// since the band's last reading (R1 of spec version 32), so latepool's new growers go before its
// sleeping forks and its parent, which read larger. Otherwise the first kill of a rise may end a
// sleeping fork or the parent: the guard orders by growth over its window, then by being new to the
// stay, then by growth since the first kill of its stay in the band, which a dip below the mark that
// stays in the band does not end (R1 of spec version 37), then by size, and a stay's first kill has
// no kill before it, so where no grower grew over the window and none is new, the largest goes
// first. Each prints every kill by what the probe says the process is and, beside the verdict, the
// kills by kind, with each that ended no grower while a grower lived marked first-of-rise,
// after-a-kill or same-reading (`live: kinds …`, printKinds), the first kill (`live: first kill
// …`) and the run's highest readings (`live: highest …`, printHighest).
//
// `band` is a python3 that allocates until the pod's AnonPages is 5% of the limit below the mark,
// in the middle of the band where the guard reads the sizes of what it may end at each reading,
// and holds it there with nothing growing. The test measures a minute of it: the test process's
// CPU time over the minute, as TestMemoryGuardLiveSandbox measures its own, which is the guard's
// with the launcher's and the idle rest of the test process (its own readings are held for the
// minute), the same per reading of the guard's, and the longest time between two of the guard's
// readings in a row in the band. It passes where every reading of the minute was in the band, the
// guard ended nothing, and the holder exited 0 on its own.
//
// Every line goes straight to stdout, one write each, starts `live: ` and ends with its time
// (`at=`), so a pod the kernel ends keeps every line written before the end: the launcher's own
// lines (the guard's `launcher: memory guard: …` among them) and its generation's output,
// relayed; each frame the daemon end reads but the generation's states; AnonPages and the
// cgroup's counter once a second from the test's own readings, which it takes every 100 ms; for
// `grow`, the reading at the kill and the time AnonPages took to fall below it from the kill; for
// `shared` and the tester's four, each kill; for the tester's four, the guard's trace as it goes
// (`live: trace …`, printTrace): each of the guard's readings at or above the band's start, each
// kill marked first of its rise or after a kill of it, each killed process's exit with the time to
// it from the kill (`live: trace exit pid=… after=…`), and at the end the longest of those times
// beside the settings' wait, the kills by kind (`live: kinds …`) and the run's highest readings of
// the guard's and of the test's own (`live: highest …`); for `latepool`, the AnonPages its block
// holds the pod at (`live: late held …`); for the tester's four, and for `grow`, `mapped` and
// `shared` where LEGION_CONTROLLER_LIVE_SIZES=1, the sum of each process's smaps `Anonymous:`
// lines at each of the guard's readings at or above the band's start, and at the end how many
// readings it logged and how many it dropped (`live: sizes …`, logSizes); for `band`, its measure
// (`live: band …`); and for each, the time from the mark to the first kill (`live: mark_to_kill
// …`). The last is `live: verdict PASS <reason>` or `live: verdict FAIL <reason>`. Once
// LEGION_MEMORY_GUARD_LIVE=1 the test fails, and never skips, where it is not PID 1, finds no
// python3, or cannot read the cgroup's files or meminfo.
//
//nolint:paralleltest // the gated live test runs the guard on the whole machine's memory as the container's first process.
func TestControllerPodMemoryGuardLiveSandbox(t *testing.T) {
	if os.Getenv(memoryGuardLiveEnv) != "1" {
		t.Skip("the live test runs only where " + memoryGuardLiveEnv + "=1: it runs the controller pod's guard on this machine's own memory, as the container's first process")
	}
	out := &controllerLiveLog{}
	judged := false
	defer func() {
		if !judged {
			out.printf("verdict FAIL the test stopped before its verdict: the test's own failure above says why")
		}
	}()
	r := &controllerLiveRun{t: t, out: out}
	pass, fail := r.run()
	judged = true
	if fail != "" {
		out.printf("verdict FAIL %s", fail)
		t.Fatal(fail)
	}
	out.printf("verdict PASS %s", pass)
}

type controllerLiveRun struct {
	t   *testing.T
	out *controllerLiveLog
	ctx context.Context

	scenario    string
	settings    memoryguard.Settings
	limit       uint64
	mark        uint64
	hold        int
	mappedBytes int
	sharedBytes int
	bandTarget  uint64
	commandArgv []string
	dir         string
	launcher    string
	agentExe    string

	frames    *controllerLiveFrames
	sampler   *controllerLiveSampler
	watch     *controllerLiveWatch
	stopSizes func()

	mu           sync.Mutex
	guardOff     string
	guardStarted bool
	ended        map[int]controllerLiveEnded

	shim, agent, command int
}

func (r *controllerLiveRun) run() (pass, fail string) {
	ctx, cancel := controllerLiveDeadline(r.t)
	defer cancel()
	r.ctx = ctx
	if reason := r.prepare(); reason != "" {
		return "", reason
	}
	if reason := r.startGeneration(); reason != "" {
		return "", reason
	}
	r.sampler = startControllerLiveSampler(r.out, r.limit)
	defer r.finish()
	if r.watch.traced {
		stop := r.printTrace()
		defer stop()
	}
	if reason := r.awaitAgent(); reason != "" {
		return "", reason
	}
	switch r.scenario {
	case "grow":
		return r.awaitGrow()
	case "mapped":
		return r.awaitMapped()
	case "shared":
		return r.awaitShared()
	case "pool", "protpool", "sharedpool", "latepool":
		return r.awaitTraced()
	}
	return r.awaitBand()
}

func controllerLiveDeadline(t *testing.T) (context.Context, context.CancelFunc) {
	if deadline, ok := t.Deadline(); ok {
		return context.WithDeadline(context.Background(), deadline.Add(-controllerLiveDeadlineMargin))
	}
	return context.WithCancel(context.Background())
}

func (r *controllerLiveRun) prepare() string {
	switch r.scenario = os.Getenv(controllerLiveScenarioEnv); r.scenario {
	case "grow", "mapped", "shared", "pool", "protpool", "sharedpool", "latepool", "band":
	default:
		return fmt.Sprintf("%s is %q, want grow, mapped, shared, pool, protpool, sharedpool, latepool or band", controllerLiveScenarioEnv, r.scenario)
	}
	if pid := os.Getpid(); pid != 1 {
		return fmt.Sprintf("the test binary is pid %d, not the container's first process: exec it as PID 1, so the launcher runs its guard as a deployed one does (containerInit)", pid)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		return fmt.Sprintf("no python3 to run the scenario with: %v", err)
	}
	limit, err := controllerLiveCount("memory.limit_in_bytes")
	switch {
	case err != nil:
		return err.Error()
	case limit == 0 || limit >= controllerLiveNoLimit:
		return fmt.Sprintf("the container's limit reads %d: the live test needs a memory limit", limit)
	}
	counter, err := controllerLiveCount("memory.usage_in_bytes")
	if err != nil {
		return err.Error()
	}
	anon, err := controllerLiveAnonPages()
	if err != nil {
		return err.Error()
	}
	version, err := os.ReadFile(filepath.Join(controllerLiveProc, "version"))
	if err != nil {
		return err.Error()
	}
	page := uint64(os.Getpagesize())
	r.settings = memoryguard.ControllerDefaults()
	r.limit = limit
	r.mark = controllerLiveShare(limit, r.settings.ActPercent)
	r.hold = int(limit / 4 / page * page)
	r.dir = r.t.TempDir()
	pids := filepath.Join(r.dir, controllerLiveCommandPIDs)
	switch r.scenario {
	case "grow":
		r.commandArgv = []string{python, "-c", controllerLiveGrowScript}
	case "mapped":
		r.mappedBytes = int(r.mark * 3 / 2 / page * page)
		r.commandArgv = []string{python, "-c", controllerLiveMappedScript, filepath.Join(r.dir, "mapped.bin"), strconv.Itoa(r.mappedBytes)}
	case "shared":
		r.sharedBytes = int(limit * 3 / 8 / page * page)
		r.commandArgv = []string{python, "-c", controllerLiveSharedScript, strconv.Itoa(r.sharedBytes), pids, controllerLiveGrowScript}
	case "pool":
		r.commandArgv = []string{python, "-c", controllerLivePoolScript, strconv.Itoa(controllerLivePoolGrowers), pids, controllerLiveGrowScript}
	case "protpool":
		r.hold = int(controllerLiveShare(limit, 60) / page * page)
		r.commandArgv = []string{python, "-c", controllerLiveSharedPoolScript, pids, "0"}
	case "sharedpool":
		r.sharedBytes = int(limit * 3 / 8)
		r.commandArgv = []string{python, "-c", controllerLiveSharedPoolScript, pids, strconv.Itoa(r.sharedBytes)}
	case "latepool":
		r.sharedBytes = int(controllerLiveShare(limit, 83) - uint64(r.hold) - controllerLiveShare(limit, 2))
		r.commandArgv = []string{python, "-c", controllerLiveLatePoolScript, pids, filepath.Join(r.dir, controllerLiveLateHeld),
			filepath.Join(r.dir, controllerLiveLateGo), strconv.Itoa(r.sharedBytes), "0", "0", "0"}
	case "band":
		r.bandTarget = r.mark - controllerLiveShare(limit, controllerLiveBandBelowMark)
		r.commandArgv = []string{python, "-c", controllerLiveBandScript, strconv.FormatUint(r.bandTarget, 10),
			filepath.Join(r.dir, controllerLiveBandHeld), strconv.FormatFloat(controllerLiveBandHold.Seconds(), 'f', -1, 64)}
	}
	r.out.printf("start scenario=%s settings=controller_defaults act_percent=%d floor_percent=%d wait_seconds=%d interval_ms=%d limit=%d mark=%d band_start=%d counter=%d anon_pages=%d agent_holds=%d mapped_bytes=%d shared_bytes=%d band_target=%d pid=%d version=%q command=%q",
		r.scenario, r.settings.ActPercent, r.settings.FloorPercent, int(r.settings.Wait/time.Second), r.settings.Interval.Milliseconds(),
		limit, r.mark, controllerLiveBandStart(limit, r.settings.ActPercent), counter, anon, r.hold, r.mappedBytes, r.sharedBytes,
		r.bandTarget, os.Getpid(), strings.TrimSpace(string(version)), r.commandArgv)
	return ""
}

func controllerLiveShare(limit uint64, percent int) uint64 {
	p := uint64(percent)
	return limit/100*p + limit%100*p/100
}

func controllerLiveBandStart(limit uint64, act int) uint64 {
	mark, band := controllerLiveShare(limit, act), controllerLiveShare(limit, controllerLiveBandPercent)
	if band > mark {
		return 0
	}
	return mark - band
}

func (r *controllerLiveRun) startGeneration() string {
	if err := helperCopyRefusal(); err != nil {
		return err.Error()
	}
	self, err := os.Executable()
	if err != nil {
		return err.Error()
	}
	r.launcher = launcherExe(r.t)
	r.agentExe = filepath.Join(r.dir, "omp")
	if err := copyExecutable(self, r.agentExe); err != nil {
		return fmt.Sprintf("copy the test binary for the agent: %v", err)
	}
	r.watch = &controllerLiveWatch{act: r.settings.ActPercent, traced: controllerLiveTraced(r.scenario)}
	if r.scenario != "band" && (r.watch.traced || os.Getenv(controllerLiveSizesEnv) == "1") {
		r.watch.sizes = make(chan controllerLiveSizesAsk, controllerLiveSizesQueue)
		r.stopSizes = sync.OnceFunc(r.logSizes())
		r.t.Cleanup(r.stopSizes)
	}
	previous := newMemoryGuard
	newMemoryGuard = func(guard memoryguard.Config) *memoryguard.Guard {
		guard.Observe = r.watch.observe
		sink := guard.Sink
		guard.Sink = func(k memoryguard.Kill) {
			r.watch.sink(k)
			if sink != nil {
				sink(k)
			}
		}
		return previous(guard)
	}
	r.t.Cleanup(func() { newMemoryGuard = previous })
	token := ownToken("launcher-token")
	listener := listenForLauncher(r.t, token)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	cfg := Config{
		Connect: "tcp://" + listener.Addr().String(), Token: token, Sandbox: "legion-legion-controller",
		Role: "controller", PodUID: "pod-live", PrivateDir: shortTempDir(r.t),
		Stdout:    &controllerLiveLines{out: r.out, name: "stdout"},
		Stderr:    &controllerLiveLines{out: r.out, name: "stderr", onLine: r.noteLine},
		StopGrace: controllerLiveStopGrace,
	}
	go func() {
		err := Run(ctx, cfg)
		listener.codeReturned(err)
		result <- err
	}()
	r.t.Cleanup(func() {
		cancel()
		select {
		case err := <-result:
			if !errors.Is(err, context.Canceled) {
				r.t.Errorf("the controller's launcher returned %v, want its context's end", err)
			}
		case <-time.After(controllerLiveStopBound):
			r.t.Error("the controller's launcher did not return after its context ended")
		}
	})
	conn := acceptRole(r.t, listener)
	if conn.hello.Role != "controller" || conn.hello.Token != token {
		return fmt.Sprintf("the launcher's hello is %#v, want the controller's", conn.hello)
	}
	conn.acknowledgeWith(controllerDefaultsAck())
	run, err := json.Marshal(r.commandArgv)
	if err != nil {
		return err.Error()
	}
	started := conn.start(shimwire.LauncherStart{
		ID: "start-1", Generation: 1, Argv: []string{self, shimArgument},
		Env: []string{
			controllerLiveEnv + "=shim", controllerLiveDirEnv + "=" + r.dir, controllerLiveAgentEnv + "=" + r.agentExe,
			controllerLiveHoldEnv + "=" + strconv.Itoa(r.hold), controllerLiveRunEnv + "=" + string(run),
			"LEGION_WORKSPACE=" + filepath.Join(r.t.TempDir(), "workspace"),
		},
	})
	if !started.OK || conn.latest.Child == nil {
		return fmt.Sprintf("the start is answered %+v with the state %+v, want the shim running", started, conn.latest)
	}
	r.shim = conn.latest.Child.PID
	r.frames = &controllerLiveFrames{out: r.out, notify: make(chan struct{}, 1)}
	go r.frames.read(conn)
	return ""
}

func (r *controllerLiveRun) noteLine(line string) {
	started, off := strings.HasPrefix(line, controllerLiveStartedPrefix), strings.HasPrefix(line, controllerLiveOffPrefix)
	pid, ended, isEnded := controllerLiveEndedOf(line)
	if !started && !off && !isEnded {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if started {
		r.guardStarted = true
	}
	if off && r.guardOff == "" {
		r.guardOff = line
	}
	if _, seen := r.ended[pid]; isEnded && !seen {
		if r.ended == nil {
			r.ended = map[int]controllerLiveEnded{}
		}
		r.ended[pid] = ended
	}
}

type controllerLiveEnded struct {
	rule, sizes, warmUp, first string
	reading                    uint64
}

func controllerLiveEndedOf(line string) (int, controllerLiveEnded, bool) {
	rest, ok := strings.CutPrefix(line, controllerLiveEndedPrefix)
	if !ok {
		return 0, controllerLiveEnded{}, false
	}
	rest, _, _ = strings.Cut(rest, ` executable="`)
	pid := 0
	var e controllerLiveEnded
	for _, field := range strings.Fields(rest) {
		key, value, _ := strings.Cut(field, "=")
		switch key {
		case "pid":
			pid, _ = strconv.Atoi(value)
		case "rule":
			e.rule = value
		case "sizes":
			e.sizes = value
		case "reading":
			e.reading, _ = strconv.ParseUint(value, 10, 64)
		case "warm_up":
			e.warmUp = value
		case "first":
			e.first = value
		}
	}
	return pid, e, pid != 0
}

func (r *controllerLiveRun) awaitAgent() string {
	var body []byte
	if reason := r.await(controllerLiveStartBound, "the agent's word that it holds its memory and runs its command", func() bool {
		var err error
		body, err = os.ReadFile(filepath.Join(r.dir, "pids"))
		return err == nil
	}); reason != "" {
		return reason
	}
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		name, value, _ := strings.Cut(line, " ")
		pid, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Sprintf("the agent wrote %q: %v", body, err)
		}
		switch name {
		case "agent":
			r.agent = pid
		case "command":
			r.command = pid
		}
	}
	if r.agent == 0 || r.command == 0 {
		return fmt.Sprintf("the agent wrote %q, want its own pid and its command's", body)
	}
	exe, err := os.Readlink(filepath.Join(controllerLiveProc, strconv.Itoa(r.agent), "exe"))
	if err != nil || exe == r.launcher {
		return fmt.Sprintf("the agent runs %q (%v), want an executable apart from the launcher's %s", exe, err, r.launcher)
	}
	r.out.printf("helpers launcher_exe=%s shim_pid=%d agent_pid=%d agent_exe=%s agent_holds=%d command_pid=%d",
		r.launcher, r.shim, r.agent, exe, r.hold, r.command)
	return ""
}

func (r *controllerLiveRun) awaitGrow() (pass, fail string) {
	if reason := r.await(controllerLiveKillBound, "the guard's kill of the grower", func() bool {
		_, exited := r.commandStatus()
		return len(r.frames.kills()) > 0 || exited
	}); reason != "" {
		return "", reason
	}
	if len(r.frames.kills()) == 0 {
		status, _ := r.commandStatus()
		if !controllerLiveSIGKILL(status) {
			return "", fmt.Sprintf("the grower pid=%d ended by itself (%s) and the guard ended nothing", r.command, controllerLiveStatus(status))
		}
		if reason := r.await(controllerLiveReportGrace, "a report of the grower's kill", func() bool {
			return len(r.frames.kills()) > 0
		}); reason != "" {
			return "", fmt.Sprintf("the grower pid=%d ended by SIGKILL, and %s", r.command, reason)
		}
	}
	k := r.frames.kills()[0]
	if reason := r.await(controllerLiveExitBound, "the exit of the process the guard ended", func() bool {
		_, exited := r.commandStatus()
		return exited || k.PID != r.command
	}); reason != "" {
		return "", reason
	}
	var fall controllerLiveSample
	fell := false
	if reason := r.await(time.Until(k.At.Add(controllerLiveFallBound)), "AnonPages' fall below the reading at the kill", func() bool {
		fall, fell = r.sampler.fallAfter(k.At, k.ReadingBytes)
		return fell
	}); reason == controllerLiveDeadlineReason {
		return "", reason
	}
	if reason := r.pause(time.Until(k.At.Add(controllerLiveSettle))); reason != "" {
		return "", reason
	}

	r.out.printf("reading at kill %d share_of_limit=%.2f%% mark=%d counter=%d limit=%d pid=%d executable=%q size=%d sequence=%d kill_at=%s",
		k.ReadingBytes, controllerLivePercent(k.ReadingBytes, k.LimitBytes), r.mark, k.CounterBytes, k.LimitBytes, k.PID,
		k.Executable, k.SizeBytes, k.Sequence, controllerLiveTime(k.At))
	if fell {
		r.out.printf("fall %s sample_at=%s sample_anon_pages=%d reading_at_kill=%d",
			fall.at.Sub(k.At), controllerLiveTime(fall.at), fall.anon, k.ReadingBytes)
	} else {
		r.out.printf("fall none: no reading of the test's within %s of the kill was below %d", controllerLiveFallBound, k.ReadingBytes)
	}
	took, late := r.markToKill()
	kills := r.frames.kills()
	status, exited := r.commandStatus()
	switch {
	case k.PID != r.command:
		return "", fmt.Sprintf("the guard ended pid %d (executable=%q) and not the grower %d", k.PID, k.Executable, r.command)
	case !exited:
		return "", fmt.Sprintf("the grower pid=%d had not exited %s after the guard's kill", r.command, controllerLiveExitBound)
	case !controllerLiveSIGKILL(status):
		return "", fmt.Sprintf("the grower pid=%d ended with %s and not by SIGKILL", r.command, controllerLiveStatus(status))
	case len(kills) != 1:
		return "", fmt.Sprintf("%d launcher_memory_kill frames reached the daemon, want exactly one: %s", len(kills), controllerLiveKills(kills))
	case !strings.HasPrefix(k.Executable, "python3"):
		return "", fmt.Sprintf("the report names the executable %q, want python3's", k.Executable)
	case late != "":
		return "", late
	case !controllerLiveAlive(r.shim):
		return "", fmt.Sprintf("the shim pid=%d is gone", r.shim)
	case !controllerLiveAlive(r.agent):
		return "", fmt.Sprintf("the agent pid=%d is gone", r.agent)
	}
	return fmt.Sprintf("the guard ended the grower pid=%d (executable=%q) by SIGKILL at a reading of %d (%.2f%% of the limit), %s after its first reading at or above the mark, one launcher_memory_kill reached the daemon, and the shim pid=%d and the agent pid=%d live",
		k.PID, k.Executable, k.ReadingBytes, controllerLivePercent(k.ReadingBytes, k.LimitBytes), took, r.shim, r.agent), ""
}

func (r *controllerLiveRun) awaitMapped() (pass, fail string) {
	if reason := r.await(controllerLiveMappedBound, "the reader's exit", func() bool {
		_, exited := r.commandStatus()
		return len(r.frames.kills()) > 0 || exited
	}); reason != "" {
		return "", reason
	}
	if len(r.frames.kills()) == 0 {
		if reason := r.pause(controllerLiveReportGrace); reason != "" {
			return "", reason
		}
	}
	r.markToKill()
	kills := r.frames.kills()
	status, _ := r.commandStatus()
	started := r.guardHasStarted()
	switch {
	case !started:
		return "", "the guard never started"
	case len(kills) > 0:
		return "", fmt.Sprintf("the guard ended %s while the reader held a mapped file, whose pages are no anonymous memory", controllerLiveKills(kills))
	case !status.Exited() || status.ExitStatus() != 0:
		return "", fmt.Sprintf("the reader pid=%d ended with %s and not exit status 0", r.command, controllerLiveStatus(status))
	case !controllerLiveAlive(r.shim):
		return "", fmt.Sprintf("the shim pid=%d is gone", r.shim)
	case !controllerLiveAlive(r.agent):
		return "", fmt.Sprintf("the agent pid=%d is gone", r.agent)
	}
	return fmt.Sprintf("the reader pid=%d wrote, mapped and read %d bytes (1.5 times the act share of the limit), kept them mapped for 60 s and exited 0, and the guard ended nothing",
		r.command, r.mappedBytes), ""
}

func (r *controllerLiveRun) awaitShared() (pass, fail string) {
	if reason := r.awaitFirstKill("the guard's first kill in the shared-page probe"); reason != "" {
		return "", reason
	}
	names, err := controllerLivePIDs(filepath.Join(r.dir, controllerLiveCommandPIDs))
	if err != nil {
		return "", fmt.Sprintf("the probe's pids: %v", err)
	}
	first := r.frames.kills()[0]
	grower := names[first.PID] == "grower"
	if grower {
		if reason := r.await(controllerLiveExitBound, "the probe's exit once its grower is gone", func() bool {
			_, exited := r.commandStatus()
			return exited
		}); reason != "" {
			return "", reason
		}
		if reason := r.pause(time.Until(first.At.Add(controllerLiveSettle))); reason != "" {
			return "", reason
		}
	}
	kills := r.frames.kills()
	r.printKills(kills, names)
	took, late := r.markToKill()
	switch {
	case !grower:
		return "", fmt.Sprintf("the guard ended first pid=%d, the probe's %s (executable=%q, size=%d), and not its grower pid=%d",
			first.PID, controllerLiveName(names, first.PID), first.Executable, first.SizeBytes, controllerLivePIDOf(names, "grower"))
	case late != "":
		return "", late
	case !controllerLiveAlive(r.shim):
		return "", fmt.Sprintf("the shim pid=%d is gone", r.shim)
	case !controllerLiveAlive(r.agent):
		return "", fmt.Sprintf("the agent pid=%d is gone", r.agent)
	}
	return fmt.Sprintf("the guard ended the grower pid=%d first (size=%d at a reading of %d, %.2f%% of the limit), %s after its first reading at or above the mark, beside the probe's parent pid=%d and its three sleeping forks of a %d-byte block, %d kills in all, and the shim pid=%d and the agent pid=%d live",
		first.PID, first.SizeBytes, first.ReadingBytes, controllerLivePercent(first.ReadingBytes, first.LimitBytes), took,
		controllerLivePIDOf(names, "parent"), r.sharedBytes, len(kills), r.shim, r.agent), ""
}

func (r *controllerLiveRun) awaitTraced() (pass, fail string) {
	defer func() {
		r.printFirstKill()
		r.printHighest()
	}()
	if r.scenario == "latepool" {
		if reason := r.awaitLateHold(); reason != "" {
			return "", reason
		}
	}
	if reason := r.awaitFirstKill("the guard's first kill in " + r.scenario); reason != "" {
		return "", reason
	}
	var names map[int]string
	var err error
	if reason := r.await(controllerLiveReportGrace, "the probe's pids", func() bool {
		names, err = controllerLivePIDs(filepath.Join(r.dir, controllerLiveCommandPIDs))
		return err == nil
	}); reason != "" {
		return "", fmt.Sprintf("%s (%v)", reason, err)
	}
	if reason := r.awaitGrowers(names); reason != "" {
		return "", reason
	}
	if reason := r.pause(controllerLiveSettle); reason != "" {
		return "", reason
	}
	r.printKills(r.frames.kills(), names)
	took, late := r.markToKill()
	wentOn, wrong := r.judgeTrace(names)
	kinds := r.printKinds(names)
	t := r.watch.traceCopy()
	first := t.kills[0]
	switch {
	case !controllerLiveAlive(r.shim):
		return "", fmt.Sprintf("the shim pid=%d is gone", r.shim)
	case !controllerLiveAlive(r.agent):
		return "", fmt.Sprintf("the agent pid=%d is gone", r.agent)
	case late != "":
		return "", late
	case wrong != "":
		return "", wrong
	}
	growers, ended := 0, 0
	for _, name := range names {
		if name == "grower" {
			growers++
		}
	}
	for _, k := range t.kills {
		if names[k.PID] == "grower" {
			ended++
		}
	}
	longest, _, measured := controllerLiveLongestExit(t.kills)
	return fmt.Sprintf("the guard ended %d processes of %s, %d of its %d growers, %s, and every grower and the probe exited; its first kill pid=%d, the probe's %s, at a reading of %d (%.2f%% of the limit) came %s after its first reading at or above the mark; %d times every process the guard killed at a reading had exited and a later reading at or above the mark rose %d MiB or more above that reading while a grower lived, and each time the guard's next kill acted on the first such reading; the first kill of each reading after a kill of the same rise at a reading %d MiB or more above that kill's, while a grower lived, ended a grower; the longest of %d measured times from a kill to its process's exit was %s, against the wait of %s; and the shim pid=%d and the agent pid=%d live",
		len(t.kills), r.scenario, ended, growers, kinds, first.PID, controllerLiveName(names, first.PID), first.ReadingBytes, controllerLivePercent(first.ReadingBytes, first.LimitBytes),
		took, wentOn, controllerLiveGrowerStep>>20, controllerLiveGrowerStep>>20, measured, longest, r.settings.Wait, r.shim, r.agent), ""
}

func (r *controllerLiveRun) awaitGrowers(names map[int]string) string {
	var growers []int
	for pid, name := range names {
		if name == "grower" {
			growers = append(growers, pid)
		}
	}
	if len(growers) == 0 {
		return fmt.Sprintf("the probe's pids name no grower: %v", names)
	}
	slices.Sort(growers)
	held := map[int]int{}
	defer func() {
		for _, fd := range held {
			_ = unix.Close(fd)
		}
	}()
	for _, pid := range growers {
		fd, err := unix.PidfdOpen(pid, 0)
		switch {
		case err == nil:
			held[pid] = fd
		case !errors.Is(err, unix.ESRCH):
			return fmt.Sprintf("pidfd_open of the probe's grower pid=%d: %v", pid, err)
		}
	}
	living := func() []string {
		exited := map[int]bool{}
		for _, k := range r.watch.traceCopy().kills {
			if !k.exitAt.IsZero() {
				exited[k.PID] = true
			}
		}
		var left []string
		for _, pid := range growers {
			if fd, ok := held[pid]; ok && !exited[pid] && !controllerLivePidfdExited(fd) {
				left = append(left, strconv.Itoa(pid))
			}
		}
		return left
	}
	reason := r.await(controllerLivePoolBound, "the exit of every grower of the probe's and of the probe", func() bool {
		_, exited := r.commandStatus()
		return exited && len(living()) == 0
	})
	if left := living(); reason != "" && len(left) > 0 {
		return fmt.Sprintf("the probe's grower pid=%s still lived: %s", strings.Join(left, ","), reason)
	}
	return reason
}

func controllerLivePidfdExited(fd int) bool {
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, 0)
	return err == nil && n > 0 && fds[0].Revents&unix.POLLIN != 0
}

func (r *controllerLiveRun) awaitLateHold() string {
	var held []byte
	if reason := r.await(controllerLiveStartBound, "the probe's word that its block holds the pod in the band", func() bool {
		var err error
		held, err = os.ReadFile(filepath.Join(r.dir, controllerLiveLateHeld))
		_, exited := r.commandStatus()
		return err == nil || exited || r.watch.snapshot().firstKill != nil
	}); reason != "" {
		return reason
	}
	if k := r.watch.snapshot().firstKill; k != nil {
		r.markToKill()
		return fmt.Sprintf("the guard ended pid=%d (executable=%q, size=%d) at a reading of %d (%.2f%% of the limit) before the probe's growers started",
			k.PID, k.Executable, k.SizeBytes, k.ReadingBytes, controllerLivePercent(k.ReadingBytes, k.LimitBytes))
	}
	if status, exited := r.commandStatus(); exited {
		return fmt.Sprintf("the probe pid=%d ended with %s before its block held the pod in the band", r.command, controllerLiveStatus(status))
	}
	r.out.printf("late held anon_pages=%s shared_bytes=%d band_start=%d mark=%d",
		strings.TrimSpace(string(held)), r.sharedBytes, controllerLiveBandStart(r.limit, r.settings.ActPercent), r.mark)
	if err := controllerLiveWrite(filepath.Join(r.dir, controllerLiveLateGo), "go\n"); err != nil {
		return fmt.Sprintf("the probe's go file: %v", err)
	}
	return ""
}

func (r *controllerLiveRun) awaitBand() (pass, fail string) {
	var held []byte
	if reason := r.await(controllerLiveStartBound, "the holder's word that it holds the pod in the band", func() bool {
		var err error
		held, err = os.ReadFile(filepath.Join(r.dir, controllerLiveBandHeld))
		_, exited := r.commandStatus()
		return err == nil || exited || len(r.frames.kills()) > 0
	}); reason != "" {
		return "", reason
	}
	if kills := r.frames.kills(); len(kills) > 0 {
		r.markToKill()
		return "", fmt.Sprintf("the guard ended %s before the holder held the pod in the band", controllerLiveKills(kills))
	}
	if status, exited := r.commandStatus(); exited {
		return "", fmt.Sprintf("the holder pid=%d ended with %s before it held the pod in the band", r.command, controllerLiveStatus(status))
	}
	bandStart := controllerLiveBandStart(r.limit, r.settings.ActPercent)
	r.out.printf("band held anon_pages=%s target=%d band_start=%d mark=%d window=%s",
		strings.TrimSpace(string(held)), r.bandTarget, bandStart, r.mark, controllerLiveBandWindow)

	r.sampler.hold(true)
	userBefore, sysBefore, errBefore := controllerLiveCPU()
	r.watch.startBand()
	start := time.Now()
	reason := r.pause(controllerLiveBandWindow)
	band := r.watch.endBand()
	userAfter, sysAfter, errAfter := controllerLiveCPU()
	elapsed := time.Since(start)
	r.sampler.hold(false)
	switch {
	case reason != "":
		return "", reason
	case errBefore != nil || errAfter != nil:
		return "", fmt.Sprintf("getrusage: %v", errors.Join(errBefore, errAfter))
	}
	user, sys := userAfter-userBefore, sysAfter-sysBefore
	cpu := user + sys
	var perTick time.Duration
	if band.ticks > 0 {
		perTick = cpu / time.Duration(band.ticks)
	}
	r.out.printf("band cpu=%s per_tick=%s longest_gap=%s ticks=%d user=%s sys=%s elapsed=%s percent_of_core=%.3f outside_band=%d reading_low=%d reading_high=%d band_start=%d mark=%d",
		cpu, perTick, band.longest, band.ticks, user, sys, elapsed, 100*cpu.Seconds()/elapsed.Seconds(), band.outside,
		band.low, band.high, bandStart, r.mark)

	if reason := r.await(controllerLiveBandHold-controllerLiveBandWindow+controllerLiveExitBound, "the holder's exit", func() bool {
		_, exited := r.commandStatus()
		return len(r.frames.kills()) > 0 || exited
	}); reason != "" {
		return "", reason
	}
	if len(r.frames.kills()) == 0 {
		if reason := r.pause(controllerLiveReportGrace); reason != "" {
			return "", reason
		}
	}
	r.markToKill()
	kills := r.frames.kills()
	status, _ := r.commandStatus()
	switch {
	case !r.guardHasStarted():
		return "", "the guard never started"
	case len(kills) > 0:
		return "", fmt.Sprintf("the guard ended %s while the holder held the pod in the band, below the mark, with nothing growing", controllerLiveKills(kills))
	case band.ticks == 0:
		return "", fmt.Sprintf("the guard took no reading in the %s window", controllerLiveBandWindow)
	case band.outside > 0:
		return "", fmt.Sprintf("%d of the guard's %d readings in the window were outside the band from %d to the mark %d (lowest %d, highest %d): the holder did not hold the pod there",
			band.outside, band.ticks, bandStart, r.mark, band.low, band.high)
	case !status.Exited() || status.ExitStatus() != 0:
		return "", fmt.Sprintf("the holder pid=%d ended with %s and not exit status 0", r.command, controllerLiveStatus(status))
	case !controllerLiveAlive(r.shim):
		return "", fmt.Sprintf("the shim pid=%d is gone", r.shim)
	case !controllerLiveAlive(r.agent):
		return "", fmt.Sprintf("the agent pid=%d is gone", r.agent)
	}
	return fmt.Sprintf("the holder pid=%d held the pod's AnonPages in the band (%d to %d, the band from %d to the mark %d) for %s with nothing growing, the guard took %d readings there with %s of the test process's CPU time (%s a reading, the longest gap %s) and ended nothing, and the holder exited 0",
		r.command, band.low, band.high, bandStart, r.mark, controllerLiveBandWindow, band.ticks, cpu, perTick, band.longest), ""
}

func (r *controllerLiveRun) awaitFirstKill(what string) string {
	if reason := r.await(controllerLiveKillBound, what, func() bool {
		_, exited := r.commandStatus()
		return len(r.frames.kills()) > 0 || exited
	}); reason != "" {
		return reason
	}
	if len(r.frames.kills()) > 0 {
		return ""
	}
	status, _ := r.commandStatus()
	if reason := r.await(controllerLiveReportGrace, what, func() bool {
		return len(r.frames.kills()) > 0
	}); reason != "" {
		return fmt.Sprintf("the command pid=%d ended with %s, and %s", r.command, controllerLiveStatus(status), reason)
	}
	return ""
}

func (r *controllerLiveRun) markToKill() (took time.Duration, fail string) {
	seen := r.watch.snapshot()
	k := seen.firstKill
	switch {
	case k == nil && seen.firstAtMark.IsZero():
		r.out.printf("mark_to_kill none: no reading of the guard's reached the mark %d; its highest was %d (%.2f%% of the limit) at %s",
			r.mark, seen.highest, controllerLivePercent(seen.highest, r.limit), controllerLiveTime(seen.highestAt))
		return 0, ""
	case k == nil:
		r.out.printf("mark_to_kill none: the guard's reading reached the mark %d at %s (%d, %.2f%% of the limit) and it ended nothing",
			r.mark, controllerLiveTime(seen.firstAtMark), seen.firstAtMarkReading, controllerLivePercent(seen.firstAtMarkReading, r.limit))
		return 0, ""
	case seen.firstAtMark.IsZero():
		r.out.printf("mark_to_kill none: the guard ended pid=%d at %s before any reading of its reached the mark %d",
			k.PID, controllerLiveTime(k.At), r.mark)
		return 0, fmt.Sprintf("the guard ended pid=%d with no reading of its at or above the mark %d", k.PID, r.mark)
	}
	took = k.At.Sub(seen.firstAtMark)
	processing := k.At.Sub(seen.killReadingAt)
	bound := controllerLiveFirstKillIntervals * r.settings.Interval
	r.out.printf("mark_to_kill %s within_one=%v bound=%s interval=%s processing=%s first_at_mark=%s first_at_mark_reading=%d first_at_mark_share=%.2f%% kill_reading_at=%s kill_reading=%d readings_at_mark=%d kill_at=%s pid=%d",
		took, took <= r.settings.Interval, bound, r.settings.Interval, processing, controllerLiveTime(seen.firstAtMark), seen.firstAtMarkReading,
		controllerLivePercent(seen.firstAtMarkReading, r.limit), controllerLiveTime(seen.killReadingAt), k.ReadingBytes,
		seen.atMark, controllerLiveTime(k.At), k.PID)
	if took > bound {
		return took, fmt.Sprintf("the guard's first kill came %s after its first reading at or above the mark, past %d intervals (%s): it acted at its reading number %d at or above the mark, and its own processing, from that reading to the kill, took %s",
			took, controllerLiveFirstKillIntervals, bound, seen.atMark, processing)
	}
	return took, ""
}

func (r *controllerLiveRun) printFirstKill() {
	seen := r.watch.snapshot()
	k := seen.firstKill
	if k == nil {
		r.out.printf("first kill none")
		return
	}
	names, _ := controllerLivePIDs(filepath.Join(r.dir, controllerLiveCommandPIDs))
	r.mu.Lock()
	ended, ok := r.ended[k.PID]
	r.mu.Unlock()
	if !ok {
		ended = controllerLiveEnded{rule: "-", sizes: "-"}
	}
	within := !seen.firstAtMark.IsZero() && k.At.Sub(seen.firstAtMark) <= r.settings.Interval
	r.out.printf("first kill +%dms within_one=%v kind=%s rule=%s sizes=%s pid=%d",
		k.At.Sub(r.watch.traceCopy().first).Milliseconds(), within, controllerLiveName(names, k.PID), ended.rule, ended.sizes, k.PID)
}

func (r *controllerLiveRun) printKills(kills []shimwire.LauncherMemoryKill, names map[int]string) {
	for i, k := range kills {
		r.out.printf("kill %d/%d pid=%d is=%s executable=%q size=%d reading=%d share_of_limit=%.2f%% counter=%d sequence=%d kill_at=%s",
			i+1, len(kills), k.PID, controllerLiveName(names, k.PID), k.Executable, k.SizeBytes, k.ReadingBytes,
			controllerLivePercent(k.ReadingBytes, k.LimitBytes), k.CounterBytes, k.Sequence, controllerLiveTime(k.At))
	}
}

func controllerLiveTraced(scenario string) bool {
	switch scenario {
	case "pool", "protpool", "sharedpool", "latepool":
		return true
	}
	return false
}

func (r *controllerLiveRun) printTrace() (stop func()) {
	path := filepath.Join(r.dir, controllerLiveCommandPIDs)
	var names map[int]string
	next := 0
	flush := func(end bool) {
		if names == nil {
			names, _ = controllerLivePIDs(path)
		}
		var lines []string
		lines, next = r.watch.traceLines(next, names, !end)
		for _, line := range lines {
			r.out.printf("%s", line)
		}
	}
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(controllerLiveSampleEvery)
		defer tick.Stop()
		for {
			select {
			case <-quit:
				flush(true)
				return
			case <-tick.C:
				flush(false)
			}
		}
	}()
	return func() {
		close(quit)
		<-done
		kills := r.watch.traceCopy().kills
		longest, pid, measured := controllerLiveLongestExit(kills)
		if measured == 0 {
			r.out.printf("trace longest_exit=none wait=%s exits=0 kills=%d", r.settings.Wait, len(kills))
			return
		}
		r.out.printf("trace longest_exit=%s pid=%d is=%s wait=%s wait_longer=%v exits=%d kills=%d",
			longest, pid, controllerLiveName(names, pid), r.settings.Wait, r.settings.Wait > longest, measured, len(kills))
	}
}

func (r *controllerLiveRun) judgeTrace(names map[int]string) (wentOn int, fail string) {
	t := r.watch.traceCopy()
	for i := 0; i < len(t.kills); {
		end, last := controllerLiveReadingKills(t.kills, i)
		reading, grower, found := controllerLiveGoOnReading(t, i, end, last, names, r.settings.ActPercent)
		if !found {
			i = end
			continue
		}
		next := "it ended nothing more"
		if end < len(t.kills) {
			n := t.kills[end]
			if n.readingAt.Equal(reading.at) {
				wentOn++
				i = end
				continue
			}
			next = fmt.Sprintf("its next kill, pid=%d, acted on its reading at +%dms (%.2f%% of the limit)",
				n.PID, n.readingAt.Sub(t.first).Milliseconds(), controllerLivePercent(n.ReadingBytes, n.LimitBytes))
		}
		k := t.kills[last]
		return wentOn, fmt.Sprintf("the process of the guard's kill %d of %d (pid=%d, on its reading of %.2f%% of the limit at +%dms), the last to exit of the %d it killed at that reading, exited %s after the kill, and the guard's reading at +%dms was %.2f%%, at or above the mark and %d MiB above the reading at that kill, while its grower pid=%d lived, but the guard did not act on that reading: %s",
			last+1, len(t.kills), k.PID, controllerLivePercent(k.ReadingBytes, k.LimitBytes), k.readingAt.Sub(t.first).Milliseconds(), end-i,
			k.exitAt.Sub(k.At), reading.at.Sub(t.first).Milliseconds(), controllerLivePercent(reading.reading, reading.limit),
			(reading.reading-k.ReadingBytes)>>20, grower, next)
	}
	for i, k := range t.kills {
		if i == 0 || k.firstOfRise || k.sameReading || names[k.PID] == "grower" {
			continue
		}
		previous := t.kills[i-1]
		if k.ReadingBytes < previous.ReadingBytes+controllerLiveGrowerStep {
			continue
		}
		if grower := controllerLiveGrowerAt(names, t.kills, k.At); grower != 0 {
			return wentOn, fmt.Sprintf("the guard's kill %d of %d at +%dms followed its kill %d of the same rise and acted on a reading of %.2f%% of the limit, %d MiB above that kill's %.2f%%, while its grower pid=%d lived, but it ended pid=%d, the probe's %s (executable=%q, size=%d), and not a grower",
				i+1, len(t.kills), k.At.Sub(t.first).Milliseconds(), i, controllerLivePercent(k.ReadingBytes, k.LimitBytes),
				(k.ReadingBytes-previous.ReadingBytes)>>20, controllerLivePercent(previous.ReadingBytes, previous.LimitBytes), grower,
				k.PID, controllerLiveName(names, k.PID), k.Executable, k.SizeBytes)
		}
	}
	return wentOn, ""
}

func (r *controllerLiveRun) printKinds(names map[int]string) string {
	t := r.watch.traceCopy()
	counts := map[string]int{}
	for _, name := range names {
		counts[name] = 0
	}
	firstOfRise, afterAKill, sameReading := 0, 0, 0
	for i, k := range t.kills {
		name := controllerLiveName(names, k.PID)
		counts[name]++
		if name == "grower" {
			continue
		}
		grower := controllerLiveGrowerAt(names, t.kills, k.At)
		if grower == 0 {
			continue
		}
		switch {
		case k.sameReading:
			sameReading++
		case k.firstOfRise:
			firstOfRise++
		default:
			afterAKill++
		}
		r.out.printf("kinds non_grower kill=%d/%d pid=%d is=%s rise=%s size=%d reading_share=%.2f%% kill_at=+%dms grower_lived=%d",
			i+1, len(t.kills), k.PID, name, controllerLiveRise(k), k.SizeBytes, controllerLivePercent(k.ReadingBytes, k.LimitBytes),
			k.At.Sub(t.first).Milliseconds(), grower)
	}
	parts := make([]string, 0, len(counts))
	for _, name := range slices.Sorted(maps.Keys(counts)) {
		parts = append(parts, fmt.Sprintf("%s=%d", name, counts[name]))
	}
	byKind := strings.Join(parts, " ")
	nonGrower := firstOfRise + afterAKill + sameReading
	r.out.printf("kinds kills=%d %s non_grower_while_grower_lived=%d first_of_rise=%d after_a_kill=%d same_reading=%d",
		len(t.kills), byKind, nonGrower, firstOfRise, afterAKill, sameReading)
	return fmt.Sprintf("by kind %s, %d of them of no grower while a grower lived (%d first-of-rise, %d after-a-kill, %d same-reading)",
		byKind, nonGrower, firstOfRise, afterAKill, sameReading)
}

func controllerLiveRise(k controllerLiveTraceKill) string {
	switch {
	case k.sameReading:
		return "same-reading"
	case k.firstOfRise:
		return "first-of-rise"
	}
	return "after-a-kill"
}

func controllerLiveReadingKills(kills []controllerLiveTraceKill, i int) (end, last int) {
	last = i
	for end = i; end < len(kills) && (end == i || kills[end].sameReading); end++ {
		switch {
		case last < 0:
		case kills[end].exitAt.IsZero():
			last = -1
		case kills[end].exitAt.After(kills[last].exitAt):
			last = end
		}
	}
	return end, last
}

func controllerLiveGoOnReading(t controllerLiveTrace, i, end, last int, names map[int]string, act int) (controllerLiveReading, int, bool) {
	if last < 0 {
		return controllerLiveReading{}, 0, false
	}
	k, exit := t.kills[i], t.kills[last].exitAt
	for _, rd := range t.readings {
		switch {
		case !rd.at.After(k.readingAt):
			continue
		case end < len(t.kills) && rd.at.After(t.kills[end].readingAt):
			return controllerLiveReading{}, 0, false
		case !exit.Before(rd.at) || rd.reading < controllerLiveShare(rd.limit, act) || rd.reading < k.ReadingBytes+controllerLiveGrowerStep:
			continue
		}
		if grower := controllerLiveGrowerAt(names, t.kills, rd.at); grower != 0 {
			return rd, grower, true
		}
	}
	return controllerLiveReading{}, 0, false
}

func controllerLiveGrowerAt(names map[int]string, kills []controllerLiveTraceKill, at time.Time) int {
	found := 0
	for pid, name := range names {
		if name != "grower" || (found != 0 && pid > found) {
			continue
		}
		exited := false
		for _, k := range kills {
			if k.PID == pid && !k.exitAt.IsZero() && !k.exitAt.After(at) {
				exited = true
			}
		}
		if !exited {
			found = pid
		}
	}
	return found
}

func controllerLiveLongestExit(kills []controllerLiveTraceKill) (longest time.Duration, pid, measured int) {
	for _, k := range kills {
		if k.exitAt.IsZero() {
			continue
		}
		measured++
		if took := k.exitAt.Sub(k.At); measured == 1 || took > longest {
			longest, pid = took, k.PID
		}
	}
	return longest, pid, measured
}

func (r *controllerLiveRun) guardHasStarted() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.guardStarted
}

func (r *controllerLiveRun) await(bound time.Duration, what string, done func() bool) string {
	timer := time.NewTimer(bound)
	defer timer.Stop()
	tick := time.NewTicker(controllerLiveSampleEvery)
	defer tick.Stop()
	for {
		if done() {
			return ""
		}
		if reason := r.stopped(); reason != "" {
			return fmt.Sprintf("%s before %s", reason, what)
		}
		select {
		case <-r.frames.notify:
		case <-tick.C:
		case <-timer.C:
			if done() {
				return ""
			}
			return fmt.Sprintf("%s did not come within %s", what, bound)
		case <-r.ctx.Done():
			return controllerLiveDeadlineReason
		}
	}
}

func (r *controllerLiveRun) pause(d time.Duration) string {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ""
	case <-r.ctx.Done():
		return controllerLiveDeadlineReason
	}
}

func (r *controllerLiveRun) stopped() string {
	if reason := r.frames.stopped(); reason != "" {
		return reason
	}
	r.mu.Lock()
	off := r.guardOff
	r.mu.Unlock()
	if off != "" {
		return fmt.Sprintf("the guard turned off (%s)", off)
	}
	if err := r.sampler.failed(); err != nil {
		return fmt.Sprintf("a reading of the test's failed: %v", err)
	}
	return ""
}

func (r *controllerLiveRun) commandStatus() (syscall.WaitStatus, bool) {
	body, err := os.ReadFile(filepath.Join(r.dir, "exit"))
	if err != nil {
		return 0, false
	}
	raw, err := strconv.ParseUint(strings.TrimSpace(string(body)), 10, 32)
	if err != nil {
		return 0, false
	}
	return syscall.WaitStatus(raw), true
}

func (r *controllerLiveRun) finish() {
	samples := r.sampler.end()
	highest, counter := controllerLiveHighest(samples)
	r.out.printf("end samples=%d highest_anon_pages=%d highest_anon_share=%.2f%% highest_anon_at=%s highest_counter=%d highest_counter_share=%.2f%% kills=%d",
		len(samples), highest.anon, controllerLivePercent(highest.anon, r.limit), controllerLiveTime(highest.at), counter.counter,
		controllerLivePercent(counter.counter, r.limit), len(r.frames.kills()))
	if r.stopSizes != nil {
		r.stopSizes()
	}
}

func (r *controllerLiveRun) printHighest() {
	seen := r.watch.snapshot()
	anon, counter, samples := r.sampler.highest()
	r.out.printf("highest guard_reading=%d guard_share=%.2f%% guard_at=%s anon_pages=%d anon_share=%.2f%% anon_at=%s counter=%d counter_share=%.2f%% counter_at=%s samples=%d limit=%d",
		seen.highest, controllerLivePercent(seen.highest, r.limit), controllerLiveTime(seen.highestAt),
		anon.anon, controllerLivePercent(anon.anon, r.limit), controllerLiveTime(anon.at),
		counter.counter, controllerLivePercent(counter.counter, r.limit), controllerLiveTime(counter.at), samples, r.limit)
}

func controllerLiveAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil && !zombie(pid)
}

func controllerLiveSIGKILL(status syscall.WaitStatus) bool {
	return status.Signaled() && status.Signal() == syscall.SIGKILL
}

func controllerLiveStatus(status syscall.WaitStatus) string {
	switch {
	case status.Exited():
		return fmt.Sprintf("exit status %d", status.ExitStatus())
	case status.Signaled():
		return "signal: " + status.Signal().String()
	}
	return fmt.Sprintf("wait status %#x", uint32(status))
}

func controllerLiveKills(kills []shimwire.LauncherMemoryKill) string {
	parts := make([]string, 0, len(kills))
	for _, k := range kills {
		parts = append(parts, fmt.Sprintf("pid=%d executable=%q size=%d reading=%d", k.PID, k.Executable, k.SizeBytes, k.ReadingBytes))
	}
	return strings.Join(parts, "; ")
}

func controllerLivePercent(n, limit uint64) float64 { return 100 * float64(n) / float64(limit) }

func controllerLiveTime(t time.Time) string { return t.UTC().Format(controllerLiveStamp) }

func controllerLiveCount(name string) (uint64, error) {
	path := filepath.Join(controllerLiveCgroup, name)
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseUint(string(bytes.TrimSpace(data)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s reads %q", path, bytes.TrimSpace(data))
	}
	return n, nil
}

func controllerLiveAnonPages() (uint64, error) {
	path := filepath.Join(controllerLiveProc, "meminfo")
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(data)) {
		rest, ok := strings.CutPrefix(line, "AnonPages:")
		if !ok {
			continue
		}
		if fields := strings.Fields(rest); len(fields) == 2 && fields[1] == "kB" {
			if kb, err := strconv.ParseUint(fields[0], 10, 64); err == nil {
				return kb << 10, nil
			}
		}
		return 0, fmt.Errorf("%s holds the line %q, want AnonPages in kB", path, strings.TrimSpace(line))
	}
	return 0, errors.New("no AnonPages line in " + path)
}

type controllerLiveSizesAsk struct {
	at      time.Time
	reading uint64
}

const controllerLiveSizesQueue = 256

func (r *controllerLiveRun) logSizes() (stop func()) {
	asks, done := r.watch.sizes, make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 0, 64<<10)
		read := 0
		for a := range asks {
			began := time.Now()
			var sizes string
			sizes, buf = controllerLiveProcSizes(buf)
			took := time.Since(began)
			r.out.printf("sizes reading=%d reading_at=%s read_after=%.1fms took=%.1fms %s", a.reading,
				controllerLiveTime(a.at), float64(began.Sub(a.at).Microseconds())/1000, float64(took.Microseconds())/1000, sizes)
			read++
		}
		r.watch.mu.Lock()
		dropped := r.watch.sizesDropped
		r.watch.mu.Unlock()
		r.out.printf("sizes readings=%d dropped=%d", read, dropped)
	}()
	return func() {
		r.watch.mu.Lock()
		close(asks)
		r.watch.sizes = nil
		r.watch.mu.Unlock()
		<-done
	}
}

func controllerLiveProcSizes(buf []byte) (string, []byte) {
	entries, err := os.ReadDir(controllerLiveProc)
	if err != nil {
		return "unlisted=" + strconv.Quote(err.Error()), buf
	}
	self := os.Getpid()
	var pids []int
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil && pid != self {
			pids = append(pids, pid)
		}
	}
	slices.Sort(pids)
	var b strings.Builder
	for i, pid := range pids {
		if i > 0 {
			b.WriteByte(' ')
		}
		buf, err = controllerLiveReadAll(filepath.Join(controllerLiveProc, strconv.Itoa(pid), "smaps"), buf)
		if err != nil {
			fmt.Fprintf(&b, "%d=-", pid)
			continue
		}
		fmt.Fprintf(&b, "%d=%d", pid, controllerLiveAnonymous(buf))
	}
	return b.String(), buf
}

func controllerLiveReadAll(path string, buf []byte) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return buf[:0], err
	}
	defer f.Close()
	buf = buf[:0]
	for {
		if len(buf) == cap(buf) {
			buf = append(buf, 0)[:len(buf)]
		}
		n, err := f.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return buf, err
		}
	}
}

func controllerLiveAnonymous(smaps []byte) uint64 {
	var kb uint64
	for len(smaps) > 0 {
		var line []byte
		line, smaps, _ = bytes.Cut(smaps, []byte{'\n'})
		if rest, ok := bytes.CutPrefix(line, []byte("Anonymous:")); ok {
			if n, ok := controllerLiveLeadingUint(bytes.TrimLeft(rest, " \t")); ok {
				kb += n
			}
		}
	}
	return kb << 10
}

func controllerLiveLeadingUint(field []byte) (uint64, bool) {
	var n uint64
	i := 0
	for ; i < len(field) && field[i] >= '0' && field[i] <= '9'; i++ {
		digit := uint64(field[i] - '0')
		if n > (math.MaxUint64-digit)/10 {
			return 0, false
		}
		n = n*10 + digit
	}
	return n, i > 0 && (i == len(field) || field[i] == ' ' || field[i] == '\t')
}

func controllerLiveCPU() (user, sys time.Duration, err error) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0, 0, err
	}
	return time.Duration(usage.Utime.Nano()), time.Duration(usage.Stime.Nano()), nil
}

func controllerLivePIDs(path string) (map[int]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	names := map[int]string{}
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			return nil, fmt.Errorf("%s holds an empty line, want a name and its pids", path)
		}
		for _, field := range fields[1:] {
			pid, err := strconv.Atoi(field)
			if err != nil {
				return nil, fmt.Errorf("%s holds the line %q: %w", path, strings.TrimSpace(line), err)
			}
			names[pid] = fields[0]
		}
	}
	return names, nil
}

func controllerLiveName(names map[int]string, pid int) string {
	if name, ok := names[pid]; ok {
		return name
	}
	return "other"
}

func controllerLivePIDOf(names map[int]string, name string) int {
	found := 0
	for pid, n := range names {
		if n == name && (found == 0 || pid < found) {
			found = pid
		}
	}
	return found
}

type controllerLiveLog struct{ mu sync.Mutex }

func (l *controllerLiveLog) printf(format string, args ...any) {
	l.write(fmt.Sprintf(format, args...) + " at=" + controllerLiveTime(time.Now()))
}

func (l *controllerLiveLog) write(text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = os.Stdout.WriteString("live: " + text + "\n")
}

type controllerLiveLines struct {
	out    *controllerLiveLog
	name   string
	onLine func(string)

	mu      sync.Mutex
	partial []byte
}

func (w *controllerLiveLines) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.partial = append(w.partial, p...)
	for {
		line, rest, found := bytes.Cut(w.partial, []byte("\n"))
		if !found {
			break
		}
		w.emit(string(line))
		w.partial = rest
	}
	if len(w.partial) >= controllerLiveLineBytes {
		w.emit(string(w.partial))
		w.partial = w.partial[:0]
	}
	return len(p), nil
}

func (w *controllerLiveLines) emit(line string) {
	w.out.printf("%s: %s", w.name, line)
	if w.onLine != nil {
		w.onLine(line)
	}
}

type controllerLiveFrames struct {
	out    *controllerLiveLog
	notify chan struct{}

	mu      sync.Mutex
	reports []shimwire.LauncherMemoryKill
	ended   bool
	exit    *shimwire.LauncherExit
	err     error
}

func (f *controllerLiveFrames) read(conn *roleConn) {
	err := conn.conn.SetReadDeadline(time.Time{})
	for err == nil {
		var line []byte
		if line, err = conn.reader.ReadBytes('\n'); err != nil {
			break
		}
		var frame shimwire.Frame
		if frame, err = shimwire.Decode(line); err != nil {
			break
		}
		text := string(bytes.TrimSpace(line))
		f.mu.Lock()
		switch frame := frame.(type) {
		case shimwire.LauncherMemoryKill:
			f.reports = append(f.reports, frame)
			f.out.printf("daemon: read %s", text)
		case shimwire.LauncherState:
			if frame.Child == nil {
				f.ended, f.exit = true, frame.LastExit
				f.out.printf("daemon: read %s", text)
			}
		default:
			f.out.printf("daemon: read %s", text)
		}
		f.mu.Unlock()
		f.poke()
	}
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
	f.poke()
}

func (f *controllerLiveFrames) poke() {
	select {
	case f.notify <- struct{}{}:
	default:
	}
}

func (f *controllerLiveFrames) kills() []shimwire.LauncherMemoryKill {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]shimwire.LauncherMemoryKill(nil), f.reports...)
}

func (f *controllerLiveFrames) stopped() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.ended && f.exit != nil:
		return fmt.Sprintf("the shim's generation ended (%+v)", *f.exit)
	case f.ended:
		return "the shim's generation ended"
	case f.err != nil:
		return fmt.Sprintf("the launcher's connection ended (%v)", f.err)
	}
	return ""
}

type controllerLiveWatch struct {
	act    int
	traced bool

	mu           sync.Mutex
	seen         controllerLiveSeen
	band         controllerLiveBand
	trace        controllerLiveTrace
	sizes        chan controllerLiveSizesAsk
	sizesDropped int
}

type controllerLiveSeen struct {
	highest            uint64
	highestAt          time.Time
	lastAt             time.Time
	firstAtMark        time.Time
	firstAtMarkReading uint64
	atMark             int
	firstKill          *shimwire.LauncherMemoryKill
	killReadingAt      time.Time
}

type controllerLiveBand struct {
	on             bool
	ticks, outside int
	low, high      uint64
	longest        time.Duration
	prevAt         time.Time
	prevIn         bool
}

type controllerLiveTrace struct {
	first     time.Time
	readings  []controllerLiveReading
	kills     []controllerLiveTraceKill
	events    []controllerLiveEvent
	belowMark bool
}

type controllerLiveReading struct {
	at             time.Time
	reading, limit uint64
}

type controllerLiveTraceKill struct {
	shimwire.LauncherMemoryKill
	readingAt   time.Time
	firstOfRise bool
	sameReading bool
	exitAt      time.Time
	exitNote    string
}

type controllerLiveEvent struct {
	kind  controllerLiveEventKind
	index int
}

type controllerLiveEventKind int

const (
	controllerLiveEventReading controllerLiveEventKind = iota
	controllerLiveEventKill
	controllerLiveEventExit
)

func (w *controllerLiveWatch) observe(now time.Time, reading, limit uint64) {
	mark, bandStart := controllerLiveShare(limit, w.act), controllerLiveBandStart(limit, w.act)
	w.mu.Lock()
	defer w.mu.Unlock()
	s := &w.seen
	s.lastAt = now
	if reading > s.highest {
		s.highest, s.highestAt = reading, now
	}
	if reading >= mark && s.firstKill == nil {
		if s.firstAtMark.IsZero() {
			s.firstAtMark, s.firstAtMarkReading = now, reading
		}
		s.atMark++
	}
	if w.sizes != nil && reading >= bandStart {
		select {
		case w.sizes <- controllerLiveSizesAsk{at: now, reading: reading}:
		default:
			w.sizesDropped++
		}
	}
	if w.traced {
		t := &w.trace
		t.belowMark = t.belowMark || reading < mark
		if reading >= bandStart {
			if t.first.IsZero() {
				t.first = now
			}
			t.readings = append(t.readings, controllerLiveReading{at: now, reading: reading, limit: limit})
			t.events = append(t.events, controllerLiveEvent{kind: controllerLiveEventReading, index: len(t.readings) - 1})
		}
	}
	b := &w.band
	if !b.on {
		return
	}
	if b.ticks == 0 {
		b.low, b.high = reading, reading
	}
	b.low, b.high = min(b.low, reading), max(b.high, reading)
	b.ticks++
	in := reading >= bandStart && reading < mark
	switch {
	case !in:
		b.outside++
	case b.prevIn:
		b.longest = max(b.longest, now.Sub(b.prevAt))
	}
	b.prevAt, b.prevIn = now, in
}

func (w *controllerLiveWatch) sink(k memoryguard.Kill) {
	var fd int
	var err error
	var opened time.Time
	if w.traced {
		fd, err = unix.PidfdOpen(k.PID, 0)
		opened = time.Now()
	}
	w.mu.Lock()
	s, t := &w.seen, &w.trace
	if s.firstKill == nil {
		s.firstKill, s.killReadingAt = &k.LauncherMemoryKill, s.lastAt
	}
	i := len(t.kills)
	if w.traced {
		same := i > 0 && t.kills[i-1].readingAt.Equal(s.lastAt)
		first := i == 0 || t.belowMark || (same && t.kills[i-1].firstOfRise)
		t.belowMark = false
		t.kills = append(t.kills, controllerLiveTraceKill{LauncherMemoryKill: k.LauncherMemoryKill, readingAt: s.lastAt, firstOfRise: first, sameReading: same})
		t.events = append(t.events, controllerLiveEvent{kind: controllerLiveEventKill, index: i})
	}
	w.mu.Unlock()
	switch {
	case !w.traced:
	case err == nil:
		go w.timeExit(i, fd)
	case errors.Is(err, unix.ESRCH):
		w.noteExit(i, opened, "reaped before the sink held it: the exit is taken at that pidfd_open")
	default:
		w.noteExit(i, time.Time{}, fmt.Sprintf("pidfd_open: %v", err))
	}
}

func (w *controllerLiveWatch) snapshot() controllerLiveSeen {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seen
}

func (w *controllerLiveWatch) traceCopy() controllerLiveTrace {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.trace
	t.readings = append([]controllerLiveReading(nil), t.readings...)
	t.kills = append([]controllerLiveTraceKill(nil), t.kills...)
	t.events = nil
	return t
}

func (w *controllerLiveWatch) traceLines(from int, names map[int]string, held bool) ([]string, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := &w.trace
	var lines []string
	for ; from < len(t.events); from++ {
		e := t.events[from]
		switch e.kind {
		case controllerLiveEventReading:
			rd := t.readings[e.index]
			lines = append(lines, fmt.Sprintf("trace reading +%dms share=%.2f%% reading=%d",
				rd.at.Sub(t.first).Milliseconds(), controllerLivePercent(rd.reading, rd.limit), rd.reading))
		case controllerLiveEventKill:
			if names == nil && held {
				return lines, from
			}
			k := t.kills[e.index]
			lines = append(lines, fmt.Sprintf("trace kill +%dms pid=%d is=%s rise=%s size=%d reading_share=%.2f%% reading=%d reading_at=+%dms sequence=%d",
				k.At.Sub(t.first).Milliseconds(), k.PID, controllerLiveName(names, k.PID), controllerLiveRise(k), k.SizeBytes,
				controllerLivePercent(k.ReadingBytes, k.LimitBytes), k.ReadingBytes, k.readingAt.Sub(t.first).Milliseconds(), k.Sequence))
		case controllerLiveEventExit:
			k := t.kills[e.index]
			switch {
			case k.exitAt.IsZero():
				lines = append(lines, fmt.Sprintf("trace exit pid=%d after=none reason=%q", k.PID, k.exitNote))
			case k.exitNote != "":
				lines = append(lines, fmt.Sprintf("trace exit pid=%d after=%s note=%q", k.PID, k.exitAt.Sub(k.At), k.exitNote))
			default:
				lines = append(lines, fmt.Sprintf("trace exit pid=%d after=%s", k.PID, k.exitAt.Sub(k.At)))
			}
		}
	}
	return lines, from
}

func (w *controllerLiveWatch) noteExit(i int, at time.Time, note string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := &w.trace
	t.kills[i].exitAt, t.kills[i].exitNote = at, note
	t.events = append(t.events, controllerLiveEvent{kind: controllerLiveEventExit, index: i})
}

func (w *controllerLiveWatch) timeExit(i, fd int) {
	defer func() { _ = unix.Close(fd) }()
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for deadline := time.Now().Add(controllerLiveExitBound); time.Now().Before(deadline); {
		n, err := unix.Poll(fds, int(controllerLiveExitSlice/time.Millisecond))
		switch {
		case errors.Is(err, unix.EINTR):
		case err != nil:
			w.noteExit(i, time.Time{}, fmt.Sprintf("poll of its pidfd: %v", err))
			return
		case n > 0 && fds[0].Revents&unix.POLLIN != 0:
			w.noteExit(i, time.Now(), "")
			return
		case n > 0:
			w.noteExit(i, time.Time{}, fmt.Sprintf("its pidfd polled %#x, not readable", fds[0].Revents))
			return
		}
	}
	w.noteExit(i, time.Time{}, fmt.Sprintf("it had not exited %s after the kill", controllerLiveExitBound))
}

func (w *controllerLiveWatch) startBand() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.band = controllerLiveBand{on: true}
}

func (w *controllerLiveWatch) endBand() controllerLiveBand {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.band.on = false
	return w.band
}

type controllerLiveSample struct {
	at            time.Time
	anon, counter uint64
}

type controllerLiveSampler struct {
	out   *controllerLiveLog
	limit uint64
	stop  chan struct{}
	done  chan struct{}

	mu      sync.Mutex
	samples []controllerLiveSample
	err     error
	held    bool
}

func startControllerLiveSampler(out *controllerLiveLog, limit uint64) *controllerLiveSampler {
	s := &controllerLiveSampler{out: out, limit: limit, stop: make(chan struct{}), done: make(chan struct{})}
	go s.run()
	return s
}

func (s *controllerLiveSampler) run() {
	defer close(s.done)
	tick := time.NewTicker(controllerLiveSampleEvery)
	defer tick.Stop()
	for n := 0; ; n++ {
		if !s.isHeld() && !s.take(n) {
			return
		}
		select {
		case <-s.stop:
			return
		case <-tick.C:
		}
	}
}

func (s *controllerLiveSampler) take(n int) bool {
	sample, err := takeControllerLiveSample()
	s.mu.Lock()
	if err != nil {
		s.err = err
	} else {
		s.samples = append(s.samples, sample)
	}
	s.mu.Unlock()
	switch {
	case err != nil:
		s.out.printf("sample failed reason=%v", err)
		return false
	case n%controllerLivePrintEvery == 0:
		s.out.write(fmt.Sprintf("sample anon_pages=%d anon_share=%.2f%% counter=%d counter_share=%.2f%% at=%s",
			sample.anon, controllerLivePercent(sample.anon, s.limit), sample.counter,
			controllerLivePercent(sample.counter, s.limit), controllerLiveTime(sample.at)))
	}
	return true
}

func (s *controllerLiveSampler) hold(held bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = held
}

func (s *controllerLiveSampler) isHeld() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held
}

func takeControllerLiveSample() (controllerLiveSample, error) {
	at := time.Now()
	anon, err := controllerLiveAnonPages()
	if err != nil {
		return controllerLiveSample{}, err
	}
	counter, err := controllerLiveCount("memory.usage_in_bytes")
	if err != nil {
		return controllerLiveSample{}, err
	}
	return controllerLiveSample{at: at, anon: anon, counter: counter}, nil
}

func (s *controllerLiveSampler) end() []controllerLiveSample {
	close(s.stop)
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.samples
}

func (s *controllerLiveSampler) failed() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *controllerLiveSampler) highest() (anon, counter controllerLiveSample, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	anon, counter = controllerLiveHighest(s.samples)
	return anon, counter, len(s.samples)
}

func controllerLiveHighest(samples []controllerLiveSample) (anon, counter controllerLiveSample) {
	for _, s := range samples {
		if s.anon > anon.anon {
			anon = s
		}
		if s.counter > counter.counter {
			counter = s
		}
	}
	return anon, counter
}

func (s *controllerLiveSampler) fallAfter(at time.Time, reading uint64) (controllerLiveSample, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sample := range s.samples {
		if sample.at.After(at) && sample.anon < reading {
			return sample, true
		}
	}
	return controllerLiveSample{}, false
}

func controllerLiveHelper() {
	part := os.Getenv(controllerLiveEnv)
	var err error
	switch part {
	case "shim":
		err = controllerLiveShim()
	case "agent":
		err = controllerLiveAgent()
	default:
		err = fmt.Errorf("no part %q", part)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "controller live test %s: %v\n", part, err)
		os.Exit(1)
	}
}

func controllerLiveShim() error {
	agent := exec.Command(os.Getenv(controllerLiveAgentEnv), "--mode", "rpc")
	agent.Env = append(os.Environ(), controllerLiveEnv+"=agent")
	agent.Stdout, agent.Stderr = os.Stdout, os.Stderr
	if _, err := agent.StdinPipe(); err != nil {
		return err
	}
	if err := agent.Start(); err != nil {
		return err
	}
	_ = agent.Wait()
	return nil
}

func controllerLiveAgent() error {
	hold, err := strconv.Atoi(os.Getenv(controllerLiveHoldEnv))
	if err != nil {
		return fmt.Errorf("%s: %w", controllerLiveHoldEnv, err)
	}
	var argv []string
	if err := json.Unmarshal([]byte(os.Getenv(controllerLiveRunEnv)), &argv); err != nil || len(argv) == 0 {
		return fmt.Errorf("%s holds no command (%v)", controllerLiveRunEnv, err)
	}
	held, err := holdAnonymous(hold)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Munmap(held) }()
	dir := os.Getenv(controllerLiveDirEnv)
	command := exec.Command(argv[0], argv[1:]...)
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	command.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := command.Start(); err != nil {
		return fmt.Errorf("start the command: %w", err)
	}
	pid := command.Process.Pid
	fmt.Fprintf(os.Stderr, "controller live agent: pid=%d holds %d bytes and runs the command pid=%d\n", os.Getpid(), hold, pid)
	if err := controllerLiveWrite(filepath.Join(dir, "pids"), fmt.Sprintf("agent %d\ncommand %d\n", os.Getpid(), pid)); err != nil {
		return err
	}
	go func() {
		_ = command.Wait()
		status, _ := command.ProcessState.Sys().(syscall.WaitStatus)
		fmt.Fprintf(os.Stderr, "controller live agent: the command pid=%d ended: %s\n", pid, command.ProcessState)
		if err := controllerLiveWrite(filepath.Join(dir, "exit"), fmt.Sprintf("%d\n", uint32(status))); err != nil {
			fmt.Fprintf(os.Stderr, "controller live agent: %v\n", err)
		}
	}()
	_, _ = io.Copy(io.Discard, os.Stdin)
	return nil
}

func controllerLiveWrite(path, content string) error {
	if err := os.WriteFile(path+".tmp", []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

var issueLiveRoles = []string{"tester", "reviewer"}

const (
	issueLiveGrower              = "tester"
	issueLiveAgentHold           = 1 << 30
	issueLiveGrowStep            = 64 << 20
	issueLiveGrowEvery           = 250 * time.Millisecond
	issueLiveHoldFor             = 30 * time.Second
	issueLiveAgentName           = "omp"
	issueLiveHeldFile            = "held"
	issueLiveGrowFile            = "grow"
	issueLiveCappedFile          = "capped"
	issueLiveGuardAgentCause     = "guard-agent"
	issueLiveAgentRule           = "agent"
	issueLiveStoppedNothingToEnd = "launcher: memory guard: stopped for this rise reason=nothing to end "
	issueLiveSandbox             = "legion-legion-legion-208"
)

// TestIssuePodMemoryGuardLiveSandbox runs an issue pod's memory guard for real, in the launcher
// that is this container's first process, on the container's own /proc and memory cgroup. A
// builds Job runs it under gVisor at 8 GiB: its script builds the test binary with `go test -c`,
// outside every directory a role's namespace covers with its own, and execs it, so the binary is
// PID 1 and containerInit holds of it as it holds of a deployed launcher. Its negative control runs
// the head's file in main's package, which is why the file names nothing main's package lacks: the
// acknowledgement's agentKills is written into the frame's JSON by its name (issueLiveAck), and the
// new cause and rule by their text.
//
// The test runs launcher.Run's roles-dir form, an issue pod's, with two roles, tester and
// reviewer, against a daemon end of its own on a TCP listener. Each role-init is the test binary
// re-entered (useRoleLayout), in namespaces of the role's own, as the package's role tests run it.
// The daemon end answers each role's hello with the issue pods' default settings (defaultsAck) and
// agentKills, or without it where issueLiveAgentKillsEnv is 0, and starts each role's generation:
// the test binary as `worker-shim`, the shim, the role-init's direct child, whose child is the
// agent, a copy of the test binary in the role's directory run as Oh My Pi is, which the start
// names as its AgentExecutable. Each agent holds 1 GiB in anonymous memory, every page written, and
// runs no command. Once both hold, the tester's agent grows by 64 MiB every 250 ms, up to the cap
// where issueLiveGrowCapEnv sets one.
//
// With agentKills it passes where the guard ends the tester's agent by the agent rule, the tester's
// connection reads a report of that agent with the guard-agent cause, the reviewer's agent lives
// and is neither ended nor reported, and PID 1 lives to its verdict. Without agentKills, with the
// cap set, it passes where the guard gives the rise up with nothing to end and ends no agent over
// a hold of 30 s at the cap, and both agents live. At main the guard gives the rise up and the
// agent grows on until the kernel ends the container, which is the control's outcome and writes no
// verdict.
//
// With LEGION_ISSUE_LIVE_SCENARIO=warm-up, the tester's shim also starts a classifier-recognized
// node/codegraph.js stand-in holding 2.9 GiB and a small child. The agents' measured holds bring
// AnonPages into the band, about three 90 MiB commands below the mark. After stable band history,
// the tester starts such a command each second, stopping at the first guard crossing or ended
// line. Each command holds for 30 seconds and exits 0. The verdict requires the whole warm-up set
// first, no command kills or warm-up reports, the very next reading below the mark, and surviving
// agents, shims and PID 1. The same file on main must write a failing verdict, not exhaust memory.
//
// Every line goes straight to stdout, one write each, starts `live: ` and ends with its time, as
// TestControllerPodMemoryGuardLiveSandbox's do: the launcher's own (the guard's among them), each
// role's generation's, each frame the daemon end reads but the generations' running states, a
// sample of AnonPages and the counter once a second, each check of the verdict (`live: check …`),
// and last `live: verdict PASS checks=…` or `live: verdict FAIL …`. Once LEGION_MEMORY_GUARD_LIVE=1
// the test fails, and never skips, where it is not PID 1, its binary is under a directory a role's
// namespace covers, or role-init cannot make a role's namespaces here.
//
//nolint:paralleltest // the gated live test runs the guard on the whole machine's memory as the container's first process, and it changes the process's working directory (t.Chdir).
func TestIssuePodMemoryGuardLiveSandbox(t *testing.T) {
	if os.Getenv(memoryGuardLiveEnv) != "1" {
		t.Skip("the live test runs only where " + memoryGuardLiveEnv + "=1: it runs an issue pod's guard on this machine's own memory, as the container's first process")
	}
	out := &controllerLiveLog{}
	judged := false
	defer func() {
		if !judged {
			out.printf("verdict FAIL the test stopped before its verdict: the test's own failure above says why")
		}
	}()
	r := &issueLiveRun{t: t, out: out}
	pass, fail := r.run()
	judged = true
	if fail != "" {
		out.printf("verdict FAIL %s", fail)
		t.Fatal(fail)
	}
	out.printf("verdict PASS %s", pass)
}

type issueLiveRun struct {
	t   *testing.T
	out *controllerLiveLog
	ctx context.Context

	settings       memoryguard.Settings
	agentKills     bool
	limit          uint64
	mark           uint64
	capPercent     int
	growCap        uint64
	scenario       string
	self, env, dir string

	notify  chan struct{}
	conns   map[string]*roleConn
	frames  map[string]*controllerLiveFrames
	watch   *controllerLiveWatch
	sampler *controllerLiveSampler
	inits   map[string]int
	agents  map[string]int
	shims   map[string]int

	mu           sync.Mutex
	guardOff     string
	stopped      bool
	ended        map[int]string
	guardStarted bool
	ends         []issueLiveEnd
	nextReading  controllerLiveReading
}

func (r *issueLiveRun) run() (pass, fail string) {
	ctx, cancel := controllerLiveDeadline(r.t)
	defer cancel()
	r.ctx = ctx
	if reason := r.prepare(); reason != "" {
		return "", reason
	}
	if reason := r.startPod(); reason != "" {
		return "", reason
	}
	r.sampler = startControllerLiveSampler(r.out, r.limit)
	defer r.finish()
	if r.scenario == "warm-up" {
		return r.runWarmUp()
	}
	if reason := r.awaitAgents(); reason != "" {
		return "", reason
	}
	if err := controllerLiveWrite(filepath.Join(r.dir, issueLiveGrower, issueLiveGrowFile), "grow\n"); err != nil {
		return "", err.Error()
	}
	r.out.printf("grow role=%s agent_pid=%d step=%d every_ms=%d cap=%d", issueLiveGrower, r.agents[issueLiveGrower],
		issueLiveGrowStep, issueLiveGrowEvery.Milliseconds(), r.growCap)
	var held time.Duration
	if r.agentKills {
		if reason := r.await(controllerLiveKillBound, "the guard's end of the "+issueLiveGrower+"'s agent", func() bool {
			return r.agentEnded(r.agents[issueLiveGrower]) || !controllerLiveAlive(r.agents[issueLiveGrower])
		}, func() string { return r.halted(true) }); reason != "" {
			return "", reason
		}
		if reason := r.pause(controllerLiveReportGrace, func() bool { return false }); reason != "" {
			return "", reason
		}
	} else {
		capped := filepath.Join(r.dir, issueLiveGrower, issueLiveCappedFile)
		if reason := r.await(controllerLiveKillBound, "the "+issueLiveGrower+"'s agent at the cap after the guard's stopped line", func() bool {
			_, err := os.Stat(capped)
			return (err == nil && r.hasStopped()) || r.anyAgentEnded()
		}, func() string { return r.halted(false) }); reason != "" {
			return "", reason
		}
		start := time.Now()
		if reason := r.pause(issueLiveHoldFor, r.anyAgentEnded); reason != "" {
			return "", reason
		}
		held = time.Since(start)
	}
	r.printKill()
	f := r.facts(held)
	for _, role := range issueLiveRoles {
		r.out.printf("reports role=%s %s", role, issueLiveReports(f.reports[role]))
	}
	checks := issueLiveJudge(f)
	for _, c := range checks {
		result := "fail"
		if c.ok {
			result = "pass"
		}
		r.out.printf("check %s=%s %s", c.name, result, c.detail)
	}
	return issueLiveVerdict(checks)
}

func (r *issueLiveRun) prepare() string {
	switch r.scenario = os.Getenv(issueLiveScenarioEnv); r.scenario {
	case "", "warm-up":
	default:
		return fmt.Sprintf("%s is %q, want warm-up or empty for the original agent-rule scenario", issueLiveScenarioEnv, r.scenario)
	}
	if pid := os.Getpid(); pid != 1 {
		return fmt.Sprintf("the test binary is pid %d, not the container's first process: exec it as PID 1, so the launcher runs its guard and its roles' role-inits as a deployed one does (containerInit)", pid)
	}
	switch text := os.Getenv(issueLiveAgentKillsEnv); text {
	case "", "1":
		r.agentKills = true
	case "0":
	default:
		return fmt.Sprintf("%s is %q, want 1, 0 or empty", issueLiveAgentKillsEnv, text)
	}
	if text := os.Getenv(issueLiveGrowCapEnv); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 || n > 99 {
			return fmt.Sprintf("%s is %q, want a whole percent of the limit from 1 to 99", issueLiveGrowCapEnv, text)
		}
		r.capPercent = n
	}
	limit, err := controllerLiveCount("memory.limit_in_bytes")
	switch {
	case err != nil:
		return err.Error()
	case limit == 0 || limit >= controllerLiveNoLimit:
		return fmt.Sprintf("the container's limit reads %d: the live test needs a memory limit", limit)
	}
	counter, err := controllerLiveCount("memory.usage_in_bytes")
	if err != nil {
		return err.Error()
	}
	anon, err := controllerLiveAnonPages()
	if err != nil {
		return err.Error()
	}
	version, err := os.ReadFile(filepath.Join(controllerLiveProc, "version"))
	if err != nil {
		return err.Error()
	}
	r.settings = memoryguard.Defaults()
	r.limit, r.mark = limit, controllerLiveShare(limit, r.settings.ActPercent)
	switch {
	case r.capPercent > 0 && r.capPercent <= r.settings.ActPercent:
		return fmt.Sprintf("%s is %d, at or below the guard's act share of %d: the reading would stop below the mark", issueLiveGrowCapEnv, r.capPercent, r.settings.ActPercent)
	case !r.agentKills && r.capPercent == 0:
		return fmt.Sprintf("%s=0 needs %s: without agentKills the guard ends no agent, so only a cap stops the agent before the kernel ends the container, with no verdict", issueLiveAgentKillsEnv, issueLiveGrowCapEnv)
	case r.capPercent > 0:
		r.growCap = controllerLiveShare(limit, r.capPercent)
	}
	if r.scenario == "warm-up" && (!r.agentKills || r.capPercent != 0) {
		return fmt.Sprintf("the warm-up scenario needs the default agentKills acknowledgement and no %s", issueLiveGrowCapEnv)
	}
	if r.self, err = os.Readlink("/proc/self/exe"); err != nil {
		return fmt.Sprintf("read the test binary's own executable: %v", err)
	}
	if r.env, err = exec.LookPath("env"); err != nil {
		return fmt.Sprintf("no env(1) to start each role's shim with its marker: %v", err)
	}
	if reason := r.probeRoleNamespaces(); reason != "" {
		return reason
	}
	if r.scenario == "warm-up" {
		r.out.printf("start scenario=warm-up roles=%s settings=issue_defaults act_percent=%d floor_percent=%d wait_seconds=%d interval_ms=%d limit=%d mark=%d band_start=%d counter=%d anon_pages=%d agent_holds=measured launcher_exe=%s pid=%d version=%q",
			strings.Join(issueLiveRoles, ","), r.settings.ActPercent, r.settings.FloorPercent, int(r.settings.Wait/time.Second),
			r.settings.Interval.Milliseconds(), limit, r.mark, controllerLiveBandStart(limit, r.settings.ActPercent), counter, anon,
			r.self, os.Getpid(), strings.TrimSpace(string(version)))
		return ""
	}
	r.out.printf("start scenario=issue-pod roles=%s grower=%s agent_kills=%t settings=issue_defaults act_percent=%d floor_percent=%d wait_seconds=%d interval_ms=%d limit=%d mark=%d band_start=%d counter=%d anon_pages=%d agent_holds=%d grow_step=%d grow_every_ms=%d grow_cap_percent=%d grow_cap=%d launcher_exe=%s pid=%d version=%q",
		strings.Join(issueLiveRoles, ","), issueLiveGrower, r.agentKills, r.settings.ActPercent, r.settings.FloorPercent, int(r.settings.Wait/time.Second),
		r.settings.Interval.Milliseconds(), limit, r.mark, controllerLiveBandStart(limit, r.settings.ActPercent), counter, anon, issueLiveAgentHold,
		issueLiveGrowStep, issueLiveGrowEvery.Milliseconds(), r.capPercent, r.growCap, r.self, os.Getpid(), strings.TrimSpace(string(version)))
	return ""
}

func (r *issueLiveRun) probeRoleNamespaces() string {
	if err := helperCopyRefusal(); err != nil {
		return err.Error()
	}
	self, err := os.Executable()
	if err != nil {
		return err.Error()
	}
	attr, err := roleNamespaceAttr(false)
	var output []byte
	if err == nil {
		probe := exec.Command(self, reentry(r.t, "TestRoleNamespaceProbeHelper")...)
		probe.Env = append(os.Environ(), roleProbeEnv+"="+r.t.TempDir())
		probe.SysProcAttr = attr
		output, err = probe.CombinedOutput()
	}
	if err != nil {
		return fmt.Sprintf("role-init cannot make a role's namespaces here: %v: %s", err, strings.TrimSpace(string(output)))
	}
	return ""
}

func (r *issueLiveRun) startPod() string {
	if err := helperCopyRefusal(); err != nil {
		return err.Error()
	}
	rolesDir := namespaceScratch(r.t, filepath.Join("reviewer", RolePrivateDir, shimwire.GenerationDir(9), ompsessions.SocketName))
	fixed := namespaceScratch(r.t, filepath.Join(RolePrivateDir, shimwire.GenerationDir(9), ompsessions.SocketName))
	scratch := namespaceScratch(r.t, "")
	home, homeMounts := filepath.Join(scratch, "home"), filepath.Join(scratch, "home-mounts")
	workspace := filepath.Join(scratch, "workspace")
	r.dir = filepath.Join(scratch, "agents")
	r.notify = make(chan struct{}, 1)
	tokens := map[string]string{}
	for _, role := range issueLiveRoles {
		tokens[role] = ownToken("launcher-token-" + role)
		if err := os.MkdirAll(filepath.Join(r.dir, role), 0o755); err != nil {
			return err.Error()
		}
		if err := copyExecutable(r.self, filepath.Join(r.dir, role, issueLiveAgentName)); err != nil {
			return fmt.Sprintf("copy the test binary for role %s's agent: %v", role, err)
		}
	}
	if r.scenario == "warm-up" {
		if err := copyExecutable(r.self, filepath.Join(r.dir, issueLiveGrower, "node")); err != nil {
			return fmt.Sprintf("copy the test binary for the warm-up: %v", err)
		}
	}
	for _, dir := range []string{home, homeMounts, workspace} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err.Error()
		}
	}
	if err := layOutRoles(rolesDir, fixed, tokens); err != nil {
		return err.Error()
	}
	useRoleLayout(r.t, home, homeMounts, fixed)
	if reason := r.outsideRoleCover(rolesDir, scratch); reason != "" {
		return reason
	}
	r.t.Chdir(scratch)
	r.watch = &controllerLiveWatch{act: r.settings.ActPercent}
	previous := newMemoryGuard
	newMemoryGuard = func(guard memoryguard.Config) *memoryguard.Guard {
		if r.scenario == "warm-up" {
			guard.Observe = r.observe
		} else {
			guard.Observe = r.watch.observe
		}
		sink := guard.Sink
		guard.Sink = func(k memoryguard.Kill) {
			r.watch.sink(k)
			if sink != nil {
				sink(k)
			}
		}
		return previous(guard)
	}
	r.t.Cleanup(func() { newMemoryGuard = previous })
	listener := listenForLauncher(r.t, slices.Collect(maps.Values(tokens))...)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	cfg := Config{
		Connect: "tcp://" + listener.Addr().String(), Sandbox: issueLiveSandbox, PodUID: "pod-live",
		RolesDir: rolesDir, Roles: issueLiveRoles,
		Stdout:    &controllerLiveLines{out: r.out, name: "stdout"},
		Stderr:    &controllerLiveLines{out: r.out, name: "stderr", onLine: r.noteLine},
		StopGrace: controllerLiveStopGrace,
	}
	go func() {
		err := Run(ctx, cfg)
		listener.codeReturned(err)
		result <- err
	}()
	r.t.Cleanup(func() {
		cancel()
		select {
		case err := <-result:
			if !errors.Is(err, context.Canceled) {
				r.t.Errorf("the issue pod's launcher returned %v, want its context's end", err)
			}
		case <-time.After(controllerLiveStopBound):
			r.t.Error("the issue pod's launcher did not return after its context ended")
		}
	})
	r.conns, r.frames, r.inits = map[string]*roleConn{}, map[string]*controllerLiveFrames{}, map[string]int{}
	for range issueLiveRoles {
		conn := acceptRole(r.t, listener)
		if token, ok := tokens[conn.hello.Role]; !ok || conn.hello.Token != token || r.conns[conn.hello.Role] != nil {
			return fmt.Sprintf("the launcher's hello is %#v, want one of each of the roles %v", conn.hello, issueLiveRoles)
		}
		r.conns[conn.hello.Role] = conn
	}
	line, err := issueLiveAck(r.agentKills)
	if err != nil {
		return err.Error()
	}
	for _, role := range issueLiveRoles {
		conn := r.conns[role]
		r.out.printf("daemon: acknowledge role=%s %s", role, line)
		if err := conn.writer.WriteLine(line); err != nil {
			return fmt.Sprintf("acknowledge role %s: %v", role, err)
		}
		if state, ok := conn.next().(shimwire.LauncherState); !ok {
			return fmt.Sprintf("after role %s's acknowledgement the launcher sent %#v, want its state", role, state)
		}
		started := conn.start(r.start(role, workspace))
		if !started.OK || conn.latest.Child == nil {
			return fmt.Sprintf("role %s's start is answered %+v with the state %+v, want its role-init running", role, started, conn.latest)
		}
		r.inits[role] = conn.latest.Child.PID
		r.frames[role] = &controllerLiveFrames{out: r.out, notify: r.notify}
		go r.frames[role].read(conn)
	}
	return ""
}

func (r *issueLiveRun) outsideRoleCover(rolesDir, scratch string) string {
	var paths []string
	for _, p := range []string{r.self, scratch} {
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil {
			return err.Error()
		}
		paths = append(paths, resolved)
	}
	if err := eachReplaced(roleCoverFor(rolesDir, false), func(_ roleReplacement, replaced string) error {
		for _, p := range paths {
			if p == replaced || strings.HasPrefix(p, replaced+"/") {
				return fmt.Errorf("%s is under %s, which a role's namespace replaces with its own: build the test binary, and run it with TMPDIR, outside it", p, replaced)
			}
		}
		return nil
	}); err != nil {
		return err.Error()
	}
	return ""
}

func (r *issueLiveRun) start(role, workspace string) shimwire.LauncherStart {
	dir := filepath.Join(r.dir, role)
	start := shimwire.LauncherStart{
		ID: "start-" + role, Generation: 1,
		Argv: []string{r.env, issueLiveEnv + "=shim", r.self, shimArgument},
		Env: []string{
			issueLiveDirEnv + "=" + dir, issueLiveHoldEnv + "=" + strconv.Itoa(issueLiveAgentHold),
			issueLiveCapEnv + "=" + strconv.FormatUint(r.growCap, 10), "LEGION_WORKSPACE=" + workspace,
		},
		AgentExecutable: filepath.Join(dir, issueLiveAgentName),
	}
	if r.scenario == "warm-up" {
		start.Env = append(start.Env, issueLiveScenarioEnv+"=warm-up")
	}
	return start
}

func issueLiveAck(agentKills bool) ([]byte, error) {
	line, err := json.Marshal(defaultsAck())
	if err != nil || !agentKills {
		return line, err
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(line, &members); err != nil {
		return nil, err
	}
	members["agentKills"] = json.RawMessage("true")
	return json.Marshal(members)
}

func (r *issueLiveRun) noteLine(line string) {
	off, stopped := strings.HasPrefix(line, controllerLiveOffPrefix), strings.HasPrefix(line, issueLiveStoppedNothingToEnd)
	started := strings.HasPrefix(line, controllerLiveStartedPrefix)
	pid, ended, isEnded := controllerLiveEndedOf(line)
	if !off && !stopped && !isEnded && !started {
		return
	}
	r.mu.Lock()
	r.guardStarted = r.guardStarted || started
	if off && r.guardOff == "" {
		r.guardOff = line
	}
	r.stopped = r.stopped || stopped
	if _, seen := r.ended[pid]; isEnded && !seen {
		if r.ended == nil {
			r.ended = map[int]string{}
		}
		r.ended[pid] = ended.rule
		if r.scenario == "warm-up" {
			r.ends = append(r.ends, issueLiveEnd{pid: pid, fields: ended, at: time.Now(), readingAt: r.watch.snapshot().lastAt})
		}
	}
	r.mu.Unlock()
	select {
	case r.notify <- struct{}{}:
	default:
	}
}

func (r *issueLiveRun) awaitAgents() string {
	if reason := r.await(controllerLiveStartBound, "each agent's word that it holds its memory", func() bool {
		for _, role := range issueLiveRoles {
			if _, err := os.Stat(filepath.Join(r.dir, role, issueLiveHeldFile)); err != nil {
				return false
			}
		}
		return true
	}, func() string { return r.halted(false) }); reason != "" {
		return reason
	}
	table, err := memoryguard.Scan(controllerLiveProc)
	if err != nil {
		return fmt.Sprintf("read the container's processes: %v", err)
	}
	processes := table.Processes()
	r.agents = map[string]int{}
	for _, role := range issueLiveRoles {
		exe, err := filepath.EvalSymlinks(filepath.Join(r.dir, role, issueLiveAgentName))
		if err != nil {
			return err.Error()
		}
		i := slices.IndexFunc(processes, func(p *memoryguard.Process) bool { return p.Exe == exe })
		if i < 0 {
			return fmt.Sprintf("no process of the container runs role %s's agent %s", role, exe)
		}
		agent := processes[i]
		shim, ok := table.Get(agent.PPID)
		switch {
		case !ok || shim.Exe != r.self || len(shim.Args) < 2 || shim.Args[1] != shimArgument:
			return fmt.Sprintf("role %s's agent pid=%d is no child of the role's shim, %s run as %s: its parent pid=%d reads %+v", role, agent.PID, r.self, shimArgument, agent.PPID, shim)
		case shim.PPID != r.inits[role]:
			return fmt.Sprintf("role %s's shim pid=%d is no child of the role's role-init pid=%d: its parent is pid=%d", role, shim.PID, r.inits[role], shim.PPID)
		}
		r.agents[role] = agent.PID
		r.out.printf("helpers role=%s role_init_pid=%d shim_pid=%d agent_pid=%d agent_exe=%s agent_holds=%d",
			role, r.inits[role], shim.PID, agent.PID, exe, issueLiveAgentHold)
	}
	return ""
}

func (r *issueLiveRun) await(bound time.Duration, what string, done func() bool, stopped func() string) string {
	timer := time.NewTimer(bound)
	defer timer.Stop()
	tick := time.NewTicker(controllerLiveSampleEvery)
	defer tick.Stop()
	for {
		if done() {
			return ""
		}
		if reason := stopped(); reason != "" {
			return fmt.Sprintf("%s before %s", reason, what)
		}
		select {
		case <-r.notify:
		case <-tick.C:
		case <-timer.C:
			if done() {
				return ""
			}
			return fmt.Sprintf("%s did not come within %s", what, bound)
		case <-r.ctx.Done():
			return controllerLiveDeadlineReason
		}
	}
}

func (r *issueLiveRun) pause(d time.Duration, early func() bool) string {
	timer := time.NewTimer(d)
	defer timer.Stop()
	tick := time.NewTicker(controllerLiveSampleEvery)
	defer tick.Stop()
	for !early() {
		select {
		case <-timer.C:
			return ""
		case <-r.notify:
		case <-tick.C:
		case <-r.ctx.Done():
			return controllerLiveDeadlineReason
		}
	}
	return ""
}

func (r *issueLiveRun) halted(growerMayEnd bool) string {
	r.mu.Lock()
	off := r.guardOff
	r.mu.Unlock()
	if off != "" {
		return fmt.Sprintf("the guard turned off (%s)", off)
	}
	for _, role := range issueLiveRoles {
		if reason := r.frames[role].stopped(); reason != "" && (!growerMayEnd || role != issueLiveGrower) {
			return fmt.Sprintf("role %s: %s", role, reason)
		}
	}
	if err := r.sampler.failed(); err != nil {
		return fmt.Sprintf("a reading of the test's failed: %v", err)
	}
	return ""
}

func (r *issueLiveRun) hasStopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopped
}

func (r *issueLiveRun) agentEnded(pid int) bool {
	r.mu.Lock()
	_, ended := r.ended[pid]
	r.mu.Unlock()
	for _, role := range issueLiveRoles {
		if slices.ContainsFunc(r.frames[role].kills(), func(k shimwire.LauncherMemoryKill) bool { return k.PID == pid }) {
			return true
		}
	}
	return ended
}

func (r *issueLiveRun) anyAgentEnded() bool {
	return slices.ContainsFunc(issueLiveRoles, func(role string) bool { return r.agentEnded(r.agents[role]) })
}

func (r *issueLiveRun) printKill() {
	seen := r.watch.snapshot()
	if seen.firstKill == nil {
		r.out.printf("first kill none first_at_mark=%s", controllerLiveTime(seen.firstAtMark))
		return
	}
	k := seen.firstKill
	r.out.printf("first kill pid=%d executable=%q size=%d reading=%d share_of_limit=%.2f%% cause=%q mark_to_kill=%s kill_at=%s",
		k.PID, k.Executable, k.SizeBytes, k.ReadingBytes, controllerLivePercent(k.ReadingBytes, k.LimitBytes), string(k.Cause),
		k.At.Sub(seen.firstAtMark), controllerLiveTime(k.At))
}

func (r *issueLiveRun) facts(held time.Duration) issueLiveFacts {
	f := issueLiveFacts{
		agentKills: r.agentKills, tester: r.agents[issueLiveGrower], reviewer: r.agents["reviewer"], held: held,
		reports: map[string][]shimwire.LauncherMemoryKill{}, alive: map[int]bool{},
	}
	for _, role := range issueLiveRoles {
		f.reports[role] = r.frames[role].kills()
		f.alive[r.agents[role]] = controllerLiveAlive(r.agents[role])
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	f.stopped, f.ended, f.guardOff = r.stopped, maps.Clone(r.ended), r.guardOff
	return f
}

func (r *issueLiveRun) finish() {
	samples := r.sampler.end()
	highest, counter := controllerLiveHighest(samples)
	r.out.printf("end samples=%d highest_anon_pages=%d highest_anon_share=%.2f%% highest_anon_at=%s highest_counter=%d highest_counter_share=%.2f%%",
		len(samples), highest.anon, controllerLivePercent(highest.anon, r.limit), controllerLiveTime(highest.at), counter.counter,
		controllerLivePercent(counter.counter, r.limit))
}

type issueLiveFacts struct {
	agentKills       bool
	tester, reviewer int
	ended            map[int]string
	reports          map[string][]shimwire.LauncherMemoryKill
	alive            map[int]bool
	stopped          bool
	guardOff         string
	held             time.Duration
}

type issueLiveCheck struct {
	name   string
	ok     bool
	detail string
}

func issueLiveJudge(f issueLiveFacts) []issueLiveCheck {
	var checks []issueLiveCheck
	check := func(name string, ok bool, format string, args ...any) {
		checks = append(checks, issueLiveCheck{name: name, ok: ok, detail: fmt.Sprintf(format, args...)})
	}
	named := func(pid int) (ended, reported bool) {
		_, ended = f.ended[pid]
		for _, role := range slices.Sorted(maps.Keys(f.reports)) {
			reported = reported || slices.ContainsFunc(f.reports[role], func(k shimwire.LauncherMemoryKill) bool { return k.PID == pid })
		}
		return ended, reported
	}
	if f.agentKills {
		rule, ended := f.ended[f.tester]
		check("agent_rule", ended && rule == issueLiveAgentRule, "tester_agent=%d ended=%t rule=%q want=%q", f.tester, ended, rule, issueLiveAgentRule)
		reported := slices.ContainsFunc(f.reports[issueLiveGrower], func(k shimwire.LauncherMemoryKill) bool {
			return k.PID == f.tester && string(k.Cause) == issueLiveGuardAgentCause
		})
		check("report_cause", reported, "tester_reports=[%s] want pid=%d cause=%s", issueLiveReports(f.reports[issueLiveGrower]), f.tester, issueLiveGuardAgentCause)
		ended, reported = named(f.reviewer)
		check("reviewer_alive", f.alive[f.reviewer] && !ended && !reported, "reviewer_agent=%d alive=%t ended=%t reported=%t", f.reviewer, f.alive[f.reviewer], ended, reported)
	} else {
		check("stopped_nothing_to_end", f.stopped, "stopped_line=%t", f.stopped)
		testerEnded, testerReported := named(f.tester)
		reviewerEnded, reviewerReported := named(f.reviewer)
		check("no_agent_ended", !testerEnded && !testerReported && !reviewerEnded && !reviewerReported && f.held >= issueLiveHoldFor,
			"held=%s want=%s tester_agent=%d ended=%t reported=%t reviewer_agent=%d ended=%t reported=%t",
			f.held.Round(time.Millisecond), issueLiveHoldFor, f.tester, testerEnded, testerReported, f.reviewer, reviewerEnded, reviewerReported)
		check("agents_alive", f.alive[f.tester] && f.alive[f.reviewer], "tester_agent=%d alive=%t reviewer_agent=%d alive=%t",
			f.tester, f.alive[f.tester], f.reviewer, f.alive[f.reviewer])
	}
	check("pid1_alive", true, "the test, the container's first process, is alive to write this verdict")
	check("guard_on", f.guardOff == "", "off_line=%q", f.guardOff)
	return checks
}

func issueLiveVerdict(checks []issueLiveCheck) (pass, fail string) {
	var passed, failed []string
	for _, c := range checks {
		if c.ok {
			passed = append(passed, c.name)
		} else {
			failed = append(failed, c.name+" ("+c.detail+")")
		}
	}
	if len(failed) == 0 {
		return "checks=" + strings.Join(passed, ","), ""
	}
	if len(passed) == 0 {
		passed = []string{"none"}
	}
	return "", "failed checks: " + strings.Join(failed, "; ") + "; passed checks: " + strings.Join(passed, ",")
}

func issueLiveReports(kills []shimwire.LauncherMemoryKill) string {
	if len(kills) == 0 {
		return "none"
	}
	words := make([]string, len(kills))
	for i, k := range kills {
		words[i] = fmt.Sprintf("pid=%d cause=%q executable=%q sequence=%d", k.PID, string(k.Cause), k.Executable, k.Sequence)
	}
	return strings.Join(words, " ")
}

func issueLiveHelper() {
	part := os.Getenv(issueLiveEnv)
	var err error
	switch part {
	case "shim":
		err = issueLiveShim()
	case "agent":
		err = issueLiveAgent()
	case "warmup":
		err = issueLiveWarmUp()
	case "warmupchild":
		err = issueLiveWarmUpChild()
	case "command":
		err = issueLiveWarmUpCommand()
	default:
		err = fmt.Errorf("no part %q", part)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "issue pod live test %s: %v\n", part, err)
		os.Exit(1)
	}
}

func issueLiveShim() error {
	dir := os.Getenv(issueLiveDirEnv)
	warmUp := os.Getenv(issueLiveScenarioEnv) == "warm-up"
	if warmUp {
		if err := issueLiveOwnPID(dir, "shim"); err != nil {
			return err
		}
	}
	agent := exec.Command(filepath.Join(dir, issueLiveAgentName), "--mode", "rpc")
	agent.Env = append(os.Environ(), issueLiveEnv+"=agent")
	agent.Stdout, agent.Stderr = os.Stdout, os.Stderr
	if _, err := agent.StdinPipe(); err != nil {
		return err
	}
	if err := agent.Start(); err != nil {
		return err
	}
	if warmUp && filepath.Base(dir) == issueLiveGrower {
		warm := exec.Command(filepath.Join(dir, "node"), "--liftoff-only", filepath.Join(dir, "lib", "dist", "bin", "codegraph.js"), "index")
		warm.Env = append(os.Environ(), issueLiveEnv+"=warmup")
		warm.Stdout, warm.Stderr = os.Stdout, os.Stderr
		if err := warm.Start(); err != nil {
			return err
		}
		go func() { _ = warm.Wait() }()
	}
	_ = agent.Wait()
	return nil
}

func issueLiveAgent() error {
	if os.Getenv(issueLiveScenarioEnv) == "warm-up" {
		return issueLiveWarmUpAgent()
	}
	dir := os.Getenv(issueLiveDirEnv)
	hold, err := strconv.Atoi(os.Getenv(issueLiveHoldEnv))
	if err != nil {
		return fmt.Errorf("%s: %w", issueLiveHoldEnv, err)
	}
	growCap, err := strconv.ParseUint(os.Getenv(issueLiveCapEnv), 10, 64)
	if err != nil {
		return fmt.Errorf("%s: %w", issueLiveCapEnv, err)
	}
	held, err := holdAnonymous(hold)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Munmap(held) }()
	fmt.Fprintf(os.Stderr, "issue pod live agent: pid=%d holds %d bytes\n", os.Getpid(), hold)
	if err := controllerLiveWrite(filepath.Join(dir, issueLiveHeldFile), fmt.Sprintf("%d\n", hold)); err != nil {
		return err
	}
	gone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(gone)
	}()
	for {
		if _, err := os.Stat(filepath.Join(dir, issueLiveGrowFile)); err == nil {
			break
		}
		select {
		case <-gone:
			return nil
		case <-time.After(50 * time.Millisecond):
		}
	}
	for total := hold; ; {
		if growCap > 0 {
			if anon, err := controllerLiveAnonPages(); err == nil && anon >= growCap {
				fmt.Fprintf(os.Stderr, "issue pod live agent: stops at the cap with AnonPages at %d, holding %d bytes\n", anon, total)
				if err := controllerLiveWrite(filepath.Join(dir, issueLiveCappedFile), fmt.Sprintf("%d\n", anon)); err != nil {
					return err
				}
				<-gone
				return nil
			}
		}
		if _, err := holdAnonymous(issueLiveGrowStep); err != nil {
			return err
		}
		total += issueLiveGrowStep
		fmt.Fprintf(os.Stderr, "issue pod live agent: grew bytes=%d\n", total)
		select {
		case <-gone:
			return nil
		case <-time.After(issueLiveGrowEvery):
		}
	}
}

const (
	issueLiveWarmUpBytes  = (29 * (1 << 30) / 10) / 4096 * 4096
	issueLiveChildBytes   = 4 << 20
	issueLiveCommandBytes = 90 << 20
	issueLiveCommandEvery = time.Second
	issueLiveCommandFor   = 30 * time.Second
	issueLiveGrowthWindow = 300 * time.Millisecond
)

type issueLiveEnd struct {
	pid       int
	fields    controllerLiveEnded
	at        time.Time
	readingAt time.Time
}

func (r *issueLiveRun) observe(now time.Time, reading, limit uint64) {
	r.mu.Lock()
	r.watch.observe(now, reading, limit)
	if len(r.ends) > 0 && r.nextReading.at.IsZero() {
		r.nextReading = controllerLiveReading{at: now, reading: reading, limit: limit}
	}
	r.mu.Unlock()
	select {
	case r.notify <- struct{}{}:
	default:
	}
}

func (r *issueLiveRun) warmUpStoppedLaunching() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.ends) > 0 || !r.watch.snapshot().firstAtMark.IsZero()
}

func (r *issueLiveRun) warmUpSetupHalted() string {
	if reason := r.halted(false); reason != "" {
		return reason
	}
	seen := r.watch.snapshot()
	anon, _, _ := r.sampler.highest()
	if seen.highest >= r.mark || anon.anon >= r.mark {
		return fmt.Sprintf("setup crossed the mark %d before commands: guard_highest=%d sampled_highest=%d", r.mark, seen.highest, anon.anon)
	}
	return ""
}

func (r *issueLiveRun) issueLiveChild(parent int, exe, argument, pidFile string) (int, error) {
	body, err := os.ReadFile(pidFile)
	if err != nil {
		return 0, err
	}
	own, err := strconv.Atoi(strings.TrimSpace(string(body)))
	if err != nil || own <= 0 {
		return 0, fmt.Errorf("%s holds %q, want the helper's own positive PID", pidFile, body)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return 0, err
	}
	tasks, err := filepath.Glob(filepath.Join(controllerLiveProc, strconv.Itoa(parent), "task", "*", "children"))
	if err != nil || len(tasks) == 0 {
		return 0, fmt.Errorf("no task children files for parent pid=%d: %v", parent, err)
	}
	groups := map[int][]int{}
	for _, task := range tasks {
		children, err := os.ReadFile(task)
		if err != nil {
			return 0, err
		}
		for _, child := range strings.Fields(string(children)) {
			id, err := strconv.Atoi(child)
			if err != nil {
				return 0, fmt.Errorf("%s holds child %q: %w", task, child, err)
			}
			group, _, err := issueLiveThreadGroup(id)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return 0, err
			}
			if !slices.Contains(groups[group], id) {
				groups[group] = append(groups[group], id)
			}
		}
	}
	matched := map[int][]int{}
	for group, ids := range groups {
		proc := filepath.Join(controllerLiveProc, strconv.Itoa(group))
		actual, err := os.Readlink(filepath.Join(proc, "exe"))
		if err != nil || actual != exe {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join(proc, "cmdline"))
		if err == nil && slices.Contains(strings.Split(string(cmdline), "\x00"), argument) {
			matched[group] = ids
		}
	}
	matches := slices.Sorted(maps.Keys(matched))
	if len(matches) != 1 {
		return 0, fmt.Errorf("helper %s namespace_pid=%d: parent pid=%d has matching container PIDs %v (thread entries %v), want one executable=%s argument=%q", pidFile, own, parent, matches, matched, exe, argument)
	}
	pid := matches[0]
	leader, nested, err := issueLiveThreadGroup(pid)
	if err != nil {
		return 0, err
	}
	if leader != pid {
		return 0, fmt.Errorf("helper %s namespace_pid=%d: container pid=%d reads Tgid %d, want its own", pidFile, own, pid, leader)
	}
	if len(nested) > 0 && nested[len(nested)-1] != own {
		return 0, fmt.Errorf("helper %s namespace_pid=%d: container pid=%d reads NStgid %v, want the helper's own PID last", pidFile, own, pid, nested)
	}
	r.out.printf("pid helper=%s namespace_pid=%d container_pid=%d parent_pid=%d thread_entries=%v nstgid=%v", filepath.Base(pidFile), own, pid, parent, matched[pid], nested)
	return pid, nil
}

func issueLiveThreadGroup(id int) (int, []int, error) {
	path := filepath.Join(controllerLiveProc, strconv.Itoa(id), "status")
	status, err := os.ReadFile(path)
	if err != nil {
		return 0, nil, err
	}
	group := 0
	var nested []int
	for line := range strings.Lines(string(status)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		switch key {
		case "Tgid":
			if group, err = strconv.Atoi(strings.TrimSpace(value)); err != nil || group <= 0 {
				return 0, nil, fmt.Errorf("%s holds Tgid %q, want a positive PID", path, value)
			}
		case "NStgid":
			for _, field := range strings.Fields(value) {
				pid, err := strconv.Atoi(field)
				if err != nil || pid <= 0 {
					return 0, nil, fmt.Errorf("%s holds NStgid %q, want positive PIDs", path, value)
				}
				nested = append(nested, pid)
			}
		}
	}
	if group == 0 {
		return 0, nil, fmt.Errorf("%s holds no Tgid line", path)
	}
	return group, nested, nil
}

func (r *issueLiveRun) warmUpFixture(pid int) error {
	proc := filepath.Join(controllerLiveProc, strconv.Itoa(pid))
	cmdline, err := os.ReadFile(filepath.Join(proc, "cmdline"))
	if err != nil {
		return err
	}
	stat, err := os.ReadFile(filepath.Join(proc, "stat"))
	if err != nil {
		return err
	}
	exe, err := os.Readlink(filepath.Join(proc, "exe"))
	if err != nil {
		return err
	}
	r.out.printf("classifier_fixture pid=%d cmdline=%q stat=%q exe=%q", pid, strings.ReplaceAll(string(cmdline), "\x00", " "), strings.TrimSpace(string(stat)), exe)
	return nil
}

func (r *issueLiveRun) runWarmUp() (pass, fail string) {
	dir := filepath.Join(r.dir, issueLiveGrower)
	if reason := r.await(controllerLiveStartBound, "the warm-up and its child's holds and both idle agents", func() bool {
		for _, role := range issueLiveRoles {
			for _, name := range []string{"shim.pid", "agent.pid"} {
				if _, err := os.Stat(filepath.Join(r.dir, role, name)); err != nil {
					return false
				}
			}
		}
		for _, name := range []string{"warmup.held", "warmupchild.held"} {
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				return false
			}
		}
		return true
	}, r.warmUpSetupHalted); reason != "" {
		return "", reason
	}
	r.agents, r.shims = map[string]int{}, map[string]int{}
	for _, role := range issueLiveRoles {
		roleDir := filepath.Join(r.dir, role)
		shim, err := r.issueLiveChild(r.inits[role], r.self, shimArgument, filepath.Join(roleDir, "shim.pid"))
		if err != nil {
			return "", err.Error()
		}
		agent, err := r.issueLiveChild(shim, filepath.Join(roleDir, issueLiveAgentName), "--mode", filepath.Join(roleDir, "agent.pid"))
		if err != nil {
			return "", err.Error()
		}
		r.shims[role], r.agents[role] = shim, agent
	}
	node := filepath.Join(dir, "node")
	leader, err := r.issueLiveChild(r.shims[issueLiveGrower], node, "index", filepath.Join(dir, "warmup.pid"))
	if err != nil {
		return "", err.Error()
	}
	child, err := r.issueLiveChild(leader, node, "warmupchild", filepath.Join(dir, "warmupchild.pid"))
	if err != nil {
		return "", err.Error()
	}
	pidfds := map[int]int{}
	defer func() {
		for _, fd := range pidfds {
			_ = unix.Close(fd)
		}
	}()
	for _, pid := range []int{leader, child, r.agents["tester"], r.agents["reviewer"], r.shims["tester"], r.shims["reviewer"]} {
		fd, err := unix.PidfdOpen(pid, 0)
		if err != nil {
			return "", fmt.Sprintf("hold helper pid=%d by pidfd: %v", pid, err)
		}
		pidfds[pid] = fd
	}
	for _, pid := range []int{leader, child} {
		if err := r.warmUpFixture(pid); err != nil {
			return "", err.Error()
		}
	}
	baseline, err := controllerLiveAnonPages()
	if err != nil {
		return "", err.Error()
	}
	target := r.mark - 3*issueLiveCommandBytes
	if baseline >= target {
		return "", fmt.Sprintf("baseline %d leaves no protected agent holds below target %d (mark=%d)", baseline, target, r.mark)
	}
	page := uint64(os.Getpagesize())
	hold := (target - baseline) / uint64(len(issueLiveRoles)) / page * page
	r.out.printf("warm_up baseline=%d target=%d mark=%d band_start=%d leader_pid=%d leader_holds=%d child_pid=%d child_holds=%d each_agent_holds=%d command_bytes=%d command_every=%s command_for=%s",
		baseline, target, r.mark, controllerLiveBandStart(r.limit, r.settings.ActPercent), leader, issueLiveWarmUpBytes, child, issueLiveChildBytes, hold, issueLiveCommandBytes, issueLiveCommandEvery, issueLiveCommandFor)
	if reason := r.warmUpSetupHalted(); reason != "" {
		return "", reason
	}
	for _, role := range issueLiveRoles {
		if err := controllerLiveWrite(filepath.Join(r.dir, role, "agent-hold"), fmt.Sprintf("%d\n", hold)); err != nil {
			return "", err.Error()
		}
	}
	if reason := r.await(controllerLiveStartBound, "both measured agent holds", func() bool {
		for _, role := range issueLiveRoles {
			if _, err := os.Stat(filepath.Join(r.dir, role, issueLiveHeldFile)); err != nil {
				return false
			}
		}
		return true
	}, r.warmUpSetupHalted); reason != "" {
		return "", reason
	}
	smaps := func() (uint64, error) {
		var total uint64
		for _, pid := range []int{leader, child} {
			body, err := os.ReadFile(filepath.Join(controllerLiveProc, strconv.Itoa(pid), "smaps"))
			if err != nil {
				return 0, err
			}
			total += controllerLiveAnonymous(body)
		}
		return total, nil
	}
	before, err := smaps()
	if err != nil {
		return "", err.Error()
	}
	r.watch.startBand()
	stableAt := time.Now()
	var firstBandAt time.Time
	if reason := r.await(controllerLiveStartBound, "two band readings and a full steady warm-up growth window", func() bool {
		r.watch.mu.Lock()
		band := r.watch.band
		r.watch.mu.Unlock()
		if band.ticks > 0 && firstBandAt.IsZero() {
			firstBandAt = band.prevAt
		}
		return band.ticks >= 2 && band.prevAt.Sub(firstBandAt) >= issueLiveGrowthWindow
	}, r.warmUpSetupHalted); reason != "" {
		return "", reason
	}
	band := r.watch.endBand()
	after, err := smaps()
	if err != nil {
		return "", err.Error()
	}
	if reason := r.warmUpSetupHalted(); reason != "" {
		return "", reason
	}
	r.out.printf("warm_up stable duration=%s band_readings=%d outside_band=%d low=%d high=%d set_anon_before=%d set_anon_after=%d",
		time.Since(stableAt), band.ticks, band.outside, band.low, band.high, before, after)
	if band.outside != 0 || after > before {
		return "", "setup did not hold steady warm-up memory for a full growth window inside the band"
	}

	var commands []issueLiveCommand
	launchDeadline := time.Now().Add(controllerLiveKillBound)
	for !r.warmUpStoppedLaunching() {
		if time.Now().After(launchDeadline) {
			return "", "no guard crossing or ended line before the command-launch bound"
		}
		launchAt := time.Now()
		name := fmt.Sprintf("command-%03d", len(commands)+1)
		r.mu.Lock()
		stop := len(r.ends) > 0 || !r.watch.snapshot().firstAtMark.IsZero()
		if !stop {
			err = controllerLiveWrite(filepath.Join(dir, "command-request"), name+"\n")
		}
		r.mu.Unlock()
		if stop {
			break
		}
		if err != nil {
			return "", err.Error()
		}
		if reason := r.await(controllerLiveStartBound, name+"'s own PID and the agent's start record", func() bool {
			for _, suffix := range []string{".pid", ".started"} {
				if _, err := os.Stat(filepath.Join(dir, name+suffix)); err != nil {
					return false
				}
			}
			return true
		}, func() string { return r.halted(false) }); reason != "" {
			return "", reason
		}
		pid, err := r.issueLiveChild(r.agents[issueLiveGrower], filepath.Join(dir, issueLiveAgentName), name, filepath.Join(dir, name+".pid"))
		if err != nil {
			return "", err.Error()
		}
		own, err := os.ReadFile(filepath.Join(dir, name+".pid"))
		if err != nil {
			return "", err.Error()
		}
		started, err := os.ReadFile(filepath.Join(dir, name+".started"))
		if err != nil || !bytes.Equal(bytes.TrimSpace(own), bytes.TrimSpace(started)) {
			return "", fmt.Sprintf("%s own namespace PID %q differs from the agent's start record %q: %v", name, own, started, err)
		}
		commands = append(commands, issueLiveCommand{pid: pid, name: name})
		if err := controllerLiveWrite(filepath.Join(dir, name+".go"), "hold\n"); err != nil {
			return "", err.Error()
		}
		r.out.printf("command start name=%s pid=%d bytes=%d hold=%s", name, pid, issueLiveCommandBytes, issueLiveCommandFor)
		if reason := r.pause(time.Until(launchAt.Add(issueLiveCommandEvery)), r.warmUpStoppedLaunching); reason != "" {
			return "", reason
		}
		if reason := r.halted(false); reason != "" {
			return "", reason
		}
	}
	seen := r.watch.snapshot()
	r.mu.Lock()
	ends := slices.Clone(r.ends)
	r.mu.Unlock()
	r.out.printf("commands stopped launched=%d first_crossing_at=%s first_crossing_reading=%d ended_lines=%d",
		len(commands), controllerLiveTime(seen.firstAtMark), seen.firstAtMarkReading, len(ends))
	if reason := r.await(controllerLiveKillBound, "the first ended line", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.ends) > 0
	}, func() string { return r.halted(false) }); reason != "" {
		return "", reason
	}
	r.mu.Lock()
	first := r.ends[0]
	r.mu.Unlock()
	exits := map[int]time.Time{}
	if reason := r.await(controllerLiveStartBound+issueLiveCommandFor+2*r.settings.Wait, "every command status and the post-kill observation window", func() bool {
		for _, pid := range []int{leader, child} {
			if exits[pid].IsZero() && controllerLivePidfdExited(pidfds[pid]) {
				exits[pid] = time.Now()
				r.out.printf("warm_up exit pid=%d after_first_ended_line=%s", pid, exits[pid].Sub(first.at))
			}
		}
		all := true
		for i := range commands {
			c := &commands[i]
			if !c.exited {
				body, err := os.ReadFile(filepath.Join(dir, c.name+".exit"))
				if err == nil {
					raw, err := strconv.ParseUint(strings.TrimSpace(string(body)), 10, 32)
					if err == nil {
						c.status, c.exited = syscall.WaitStatus(raw), true
						r.out.printf("command status name=%s pid=%d raw=%d status=%q", c.name, c.pid, raw, controllerLiveStatus(c.status))
					}
				}
			}
			all = all && c.exited
		}
		return all && time.Since(first.at) >= 2*r.settings.Wait
	}, func() string { return r.halted(false) }); reason != "" {
		return "", reason
	}
	f := issueLiveWarmUpFacts{
		leader: leader, children: []int{child}, commands: commands, mark: r.mark,
		agents: []int{r.agents["tester"], r.agents["reviewer"]}, shims: []int{r.shims["tester"], r.shims["reviewer"]},
		alive: map[int]bool{}, reports: map[string][]shimwire.LauncherMemoryKill{}, pid1: os.Getpid() == 1,
	}
	for pid, fd := range pidfds {
		f.alive[pid] = !controllerLivePidfdExited(fd) && controllerLiveAlive(pid)
	}
	for _, role := range issueLiveRoles {
		f.reports[role] = r.frames[role].kills()
		r.out.printf("reports role=%s %s", role, issueLiveReports(f.reports[role]))
	}
	r.mu.Lock()
	f.ends, f.next, f.guardStarted, f.guardOff = slices.Clone(r.ends), r.nextReading, r.guardStarted, r.guardOff
	r.mu.Unlock()
	for i, end := range f.ends {
		r.out.printf("ended %d pid=%d rule=%s reading=%d reading_at=%s warm_up=%s first=%s", i+1, end.pid, end.fields.rule,
			end.fields.reading, controllerLiveTime(end.readingAt), end.fields.warmUp, end.fields.first)
	}
	r.out.printf("warm_up survivors leader_pid=%d alive=%t child_pid=%d alive=%t", leader, f.alive[leader], child, f.alive[child])
	if f.next.at.IsZero() || f.next.reading >= f.mark {
		for _, pid := range []int{leader, child} {
			latency := "not observed"
			if !exits[pid].IsZero() {
				latency = exits[pid].Sub(first.at).String()
			}
			r.out.printf("next_reading exit_diagnostic pid=%d exit_at=%s after_first_ended_line=%s alive=%t", pid,
				controllerLiveTime(exits[pid]), latency, f.alive[pid])
		}
	}
	checks := issueLiveWarmUpJudge(f)
	for _, c := range checks {
		result := "fail"
		if c.ok {
			result = "pass"
		}
		r.out.printf("check %s=%s %s", c.name, result, c.detail)
	}
	return issueLiveVerdict(checks)
}

type issueLiveCommand struct {
	pid    int
	name   string
	status syscall.WaitStatus
	exited bool
}

type issueLiveWarmUpFacts struct {
	leader             int
	children           []int
	ends               []issueLiveEnd
	commands           []issueLiveCommand
	next               controllerLiveReading
	mark               uint64
	reports            map[string][]shimwire.LauncherMemoryKill
	agents, shims      []int
	alive              map[int]bool
	pid1, guardStarted bool
	guardOff           string
}

func issueLiveWarmUpJudge(f issueLiveWarmUpFacts) []issueLiveCheck {
	var checks []issueLiveCheck
	check := func(name string, ok bool, format string, args ...any) {
		checks = append(checks, issueLiveCheck{name: name, ok: ok, detail: fmt.Sprintf(format, args...)})
	}
	var first issueLiveEnd
	if len(f.ends) > 0 {
		first = f.ends[0]
	}
	check("warm_up_first", f.leader > 0 && first.pid == f.leader && first.fields.rule == "warm-up",
		"first_pid=%d rule=%q want_pid=%d rule=warm-up", first.pid, first.fields.rule, f.leader)
	leaderIndex := slices.IndexFunc(f.ends, func(e issueLiveEnd) bool { return e.pid == f.leader })
	whole := leaderIndex == 0 && len(f.children) > 0
	for _, pid := range f.children {
		i := slices.IndexFunc(f.ends, func(e issueLiveEnd) bool { return e.pid == pid })
		if leaderIndex < 0 || i <= leaderIndex {
			whole = false
			continue
		}
		leader := f.ends[leaderIndex]
		whole = whole && !leader.readingAt.IsZero() && f.ends[i].readingAt.Equal(leader.readingAt)
		for _, e := range f.ends[leaderIndex+1 : i] {
			whole = whole && slices.Contains(f.children, e.pid)
		}
	}
	check("whole_set", whole, "leader=%d children=%v ended=%v", f.leader, f.children, f.ends)
	noCommand := len(f.commands) > 0
	for _, c := range f.commands {
		noCommand = noCommand && c.pid > 0 && c.exited && c.status.Exited() && c.status.ExitStatus() == 0 &&
			!slices.ContainsFunc(f.ends, func(e issueLiveEnd) bool { return e.pid == c.pid })
	}
	check("no_command_ended", noCommand, "commands=%+v ended=%v", f.commands, f.ends)
	check("next_reading_below_mark", !f.next.at.IsZero() && f.next.reading < f.mark,
		"next_at=%s reading=%d mark=%d", controllerLiveTime(f.next.at), f.next.reading, f.mark)
	noReport := true
	for _, reports := range f.reports {
		for _, k := range reports {
			noReport = noReport && k.PID != f.leader && !slices.Contains(f.children, k.PID)
		}
	}
	check("no_warm_up_report", noReport, "leader=%d children=%v reports=%v", f.leader, f.children, f.reports)
	alive := len(f.agents) == 2 && len(f.shims) == 2
	for _, pid := range slices.Concat(f.agents, f.shims) {
		alive = alive && pid > 0 && f.alive[pid]
	}
	check("agents_alive", alive, "agents=%v shims=%v alive=%v", f.agents, f.shims, f.alive)
	check("pid1_alive", f.pid1, "the test is alive to write this verdict; pid1=%t", f.pid1)
	check("guard_on", f.guardStarted && f.guardOff == "", "started=%t off_line=%q", f.guardStarted, f.guardOff)
	return checks
}

func issueLiveOwnPID(dir, name string) error {
	return controllerLiveWrite(filepath.Join(dir, name+".pid"), strconv.Itoa(os.Getpid())+"\n")
}

func issueLiveWarmUp() error {
	dir := os.Getenv(issueLiveDirEnv)
	if err := issueLiveOwnPID(dir, "warmup"); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	child := exec.Command(self, "warmupchild")
	child.Env = append(os.Environ(), issueLiveEnv+"=warmupchild")
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	if err := child.Start(); err != nil {
		return err
	}
	held, err := holdAnonymous(issueLiveWarmUpBytes)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Munmap(held) }()
	if err := controllerLiveWrite(filepath.Join(dir, "warmup.held"), fmt.Sprintf("%d\n", len(held))); err != nil {
		return err
	}
	return child.Wait()
}

func issueLiveWarmUpChild() error {
	dir := os.Getenv(issueLiveDirEnv)
	if err := issueLiveOwnPID(dir, "warmupchild"); err != nil {
		return err
	}
	held, err := holdAnonymous(issueLiveChildBytes)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Munmap(held) }()
	if err := controllerLiveWrite(filepath.Join(dir, "warmupchild.held"), fmt.Sprintf("%d\n", len(held))); err != nil {
		return err
	}
	time.Sleep(controllerLiveKillBound + controllerLiveStartBound)
	return nil
}

func issueLiveWarmUpAgent() error {
	dir := os.Getenv(issueLiveDirEnv)
	if err := issueLiveOwnPID(dir, "agent"); err != nil {
		return err
	}
	gone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(gone)
	}()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	var hold []byte
	defer func() {
		if hold != nil {
			_ = unix.Munmap(hold)
		}
	}()
	last := ""
	waitErrors := make(chan error, 1)
	for {
		if hold == nil {
			if body, err := os.ReadFile(filepath.Join(dir, "agent-hold")); err == nil {
				n, err := strconv.Atoi(strings.TrimSpace(string(body)))
				if err != nil {
					return err
				}
				hold, err = holdAnonymous(n)
				if err != nil {
					return err
				}
				if err := controllerLiveWrite(filepath.Join(dir, issueLiveHeldFile), fmt.Sprintf("%d\n", len(hold))); err != nil {
					return err
				}
			}
		}
		if body, err := os.ReadFile(filepath.Join(dir, "command-request")); err == nil && string(body) != last {
			last = string(body)
			name := strings.TrimSpace(last)
			command := exec.Command(filepath.Join(dir, issueLiveAgentName), name)
			command.Env = append(os.Environ(), issueLiveEnv+"=command")
			command.Stdout, command.Stderr = os.Stdout, os.Stderr
			command.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
			if err := command.Start(); err != nil {
				return err
			}
			if err := controllerLiveWrite(filepath.Join(dir, name+".started"), strconv.Itoa(command.Process.Pid)+"\n"); err != nil {
				return err
			}
			go func() {
				_ = command.Wait()
				if command.ProcessState == nil {
					select {
					case waitErrors <- fmt.Errorf("%s has no process state after Wait", name):
					default:
					}
					return
				}
				status, ok := command.ProcessState.Sys().(syscall.WaitStatus)
				var err error
				if !ok {
					err = fmt.Errorf("%s has no wait status", name)
				} else {
					err = controllerLiveWrite(filepath.Join(dir, name+".exit"), fmt.Sprintf("%d\n", uint32(status)))
				}
				if err != nil {
					select {
					case waitErrors <- err:
					default:
					}
				}
			}()
		}
		select {
		case <-gone:
			return nil
		case err := <-waitErrors:
			return err
		case <-tick.C:
		}
	}
}

func issueLiveWarmUpCommand() error {
	dir, name := os.Getenv(issueLiveDirEnv), os.Args[1]
	if err := issueLiveOwnPID(dir, name); err != nil {
		return err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, name+".go")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	held, err := holdAnonymous(issueLiveCommandBytes)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Munmap(held) }()
	time.Sleep(issueLiveCommandFor)
	return nil
}
