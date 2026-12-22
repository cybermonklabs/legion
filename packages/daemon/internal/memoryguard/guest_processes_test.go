package memoryguard

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The tests of the guest watch's processes line: the guard's processes line with the watch's
// prefix, right after each of its hour lines and after each process the guest kernel killed, named
// or not, each process sized by the RssAnon plus the RssShmem of its status. Each reads the line
// back with encoding/json (parseProcessesLine).

// rssStatus is a /proc/<pid>/status of Linux's shape for a live process of one thread, with the
// keys of the captured ones (testdata/status): anon of RssAnon and shmem of RssShmem, in kB as Linux
// writes them, beside 4 MiB of RssFile, which its VmRSS adds and the watch does not count; SIGTERM
// pending for its thread group and SIGKILL in no pending mask, as addGuest's status has.
func rssStatus(pid int, name string, anon, shmem uint64) string {
	const file = 4 * mib
	return fmt.Sprintf("Name:\t%s\nUmask:\t0022\nState:\tS (sleeping)\nTgid:\t%d\nNgid:\t0\nPid:\t%d\nPPid:\t1\n"+
		"VmRSS:\t%8d kB\nRssAnon:\t%8d kB\nRssFile:\t%8d kB\nRssShmem:\t%8d kB\nThreads:\t1\nSigQ:\t1/63451\n"+
		"SigPnd:\t0000000000000000\nShdPnd:\t0000000000004000\nSigBlk:\t0000000000000100\n",
		name, pid, pid, (anon+shmem+file)/kib, anon/kib, file/kib, shmem/kib)
}

// sizeByStatus writes pid's status as rssStatus gives it.
func sizeByStatus(pod *fakePod, pid int, name string, anon, shmem uint64) {
	pod.t.Helper()
	pod.writeWhole(filepath.Join(pod.proc, strconv.Itoa(pid), "status"), rssStatus(pid, name, anon, shmem))
}

// guestProcessesLines are the guest watch's processes lines in h's log, in order, read back.
func guestProcessesLines(t *testing.T, h *guestHarness) []processesRead {
	t.Helper()
	var out []processesRead
	for _, line := range h.lines("processes ") {
		out = append(out, parseProcessesLine(t, guestPrefix, line))
	}
	return out
}

// guestLineIndexes are the indexes in h's log of its lines that start with prefix, in order.
func guestLineIndexes(h *guestHarness, prefix string) []int {
	var out []int
	for i, line := range h.log.all() {
		if strings.HasPrefix(line, prefix) {
			out = append(out, i)
		}
	}
	return out
}

// recordProcessesReads records the pid of each status the watch's reads for its processes lines
// read (processesStatusRead), and answers those it has recorded so far, in their order. It is set
// before the watch runs.
func recordProcessesReads(h *guestHarness) func() []int {
	var mu sync.Mutex
	var pids []int
	h.g.processesStatusRead = func(pid int) {
		mu.Lock()
		defer mu.Unlock()
		pids = append(pids, pid)
	}
	return func() []int {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(pids)
	}
}

// The guest watch's hour line has its processes line right after it: trigger hour, for the hour
// that line closes, from a read made as it is written, of the cgroup's usage and limit then and of
// each process by the RssAnon plus the RssShmem of its status, not by its stat's resident size. It
// names the largest first, each of 16 MiB or more with its role, JSON null for the test database's
// server, which has none, and its executable; it counts the role-init, the shell command and the
// exec's shell, each below 16 MiB, in the rest; it sums the tester's eight processes, named or not,
// and the two of no role apart; and it counts none unread and none left out. Each named process
// carries its CPU time from its stat as the guard's line does: gopls's 700 and 300 ticks, 10,000
// ms, the test database's null for a utime that does not parse, and every other the fixture's 80
// ms. The next hour's line reads the pod again: the agent grew, and the cgroup now sets no limit,
// which the line writes `-`.
func TestGuestWritesAProcessesLineBesideItsHourLine(t *testing.T) {
	pod := newFakePod(t)
	pod.setSelfScore(0)
	classes := guestTree(pod, 0)
	for _, p := range []struct {
		pid         int
		name        string
		anon, shmem uint64
	}{
		{guestInit, "legion", 6 * mib, 0},
		{guestShim, "legion", 20 * mib, 0},
		{guestAgent, "omp", 1800 * mib, 64 * mib},
		{guestBroker, "omp", 150 * mib, 40 * mib},
		{guestMux, "omp", 50 * mib, 0},
		{guestGopls, "gopls", 500 * mib, 0},
		{guestEval, "omp", 90 * mib, 0},
		{guestBash, "bash", 3 * mib, 0},
		{guestOutsider, "bash", 4 * mib, 0},
		{guestTestDB, "postgres", 280 * mib, 16 * mib},
	} {
		sizeByStatus(pod, p.pid, p.name, p.anon, p.shmem)
	}
	pod.setCPU(guestGopls, "700", "300")
	pod.setCPU(guestTestDB, "-", "3")
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	cgroup.setUsage(3 * gib)
	h.tickAfter(time.Hour)
	all := h.log.all()
	hours := guestLineIndexes(h, guestPrefix+"hour ")
	if len(hours) != 1 || hours[0]+1 >= len(all) {
		t.Fatalf("the watch wrote hour lines at %v, want one with a line after it; the log:\n%s", hours, h.logged())
	}
	l := parseProcessesLine(t, guestPrefix, all[hours[0]+1])
	if l.trigger != triggerHour || l.window != "2026-11-14T03:00:00Z" || l.at != stamp(h.clock.Now()) || l.reading != 3*gib || l.limit != podLimit ||
		l.named != 7 || l.restCount != 3 || l.restBytes != 13*mib || l.unread != 0 || l.leftOut != 0 {
		t.Fatalf("the line after the hour line is %q, want the processes line of trigger hour for the hour from 03:00, read at %s, with the usage %d and the limit %d, "+
			"7 processes named, the 3 below 16 MiB in the rest with their %d bytes, none unread and none left out", l.line, stamp(h.clock.Now()), 3*gib, podLimit, 13*mib)
	}
	want := []string{
		listed(guestAgent, "tester", 1864*mib, "omp"),
		listed(guestGopls, "tester", 500*mib, "gopls"),
		listed(guestTestDB, "", 296*mib, "postgres"),
		listed(guestBroker, "tester", 190*mib, "omp"),
		listed(guestEval, "tester", 90*mib, "omp"),
		listed(guestMux, "tester", 50*mib, "omp"),
		listed(guestShim, "tester", 20*mib, "legion"),
	}
	if got := l.entries(); !slices.Equal(got, want) {
		t.Fatalf("the hour's processes line names\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	var cpu []string
	for _, p := range l.processes {
		cpu = append(cpu, cpuOf(p))
	}
	wantCPU := []string{
		fmt.Sprintf("%d:80", guestAgent), fmt.Sprintf("%d:10000", guestGopls), fmt.Sprintf("%d:null", guestTestDB),
		fmt.Sprintf("%d:80", guestBroker), fmt.Sprintf("%d:80", guestEval), fmt.Sprintf("%d:80", guestMux), fmt.Sprintf("%d:80", guestShim),
	}
	if !slices.Equal(cpu, wantCPU) {
		t.Fatalf("the hour's processes line gives the CPU times %q, want %q", cpu, wantCPU)
	}
	if want := (roleSum{Count: 2, Bytes: 300 * mib}); l.noRole != want {
		t.Fatalf("the hour's processes line gives no_role %+v, want %+v: the exec's shell and the test database's server", l.noRole, want)
	}
	if want := map[string]roleSum{"tester": {Count: 8, Bytes: 2723 * mib}}; !maps.Equal(l.roles, want) {
		t.Fatalf("the hour's processes line gives roles %+v, want %+v: each of the tester's processes, named or not", l.roles, want)
	}

	// The next hour: the agent's anonymous memory grew, and the cgroup sets no limit.
	sizeByStatus(pod, guestAgent, "omp", 2500*mib, 64*mib)
	cgroup.setLimit("max")
	cgroup.setUsage(3500 * mib)
	h.tickAfter(time.Hour)
	all = h.log.all()
	hours = guestLineIndexes(h, guestPrefix+"hour ")
	if len(hours) != 2 || hours[1]+1 >= len(all) {
		t.Fatalf("the watch wrote hour lines at %v, want two, each with a line after it; the log:\n%s", hours, h.logged())
	}
	if processes := guestLineIndexes(h, guestPrefix+"processes "); !slices.Equal(processes, []int{hours[0] + 1, hours[1] + 1}) {
		t.Fatalf("the watch wrote processes lines at %v, want one right after each hour line, at %d and %d, and no other; the log:\n%s",
			processes, hours[0]+1, hours[1]+1, h.logged())
	}
	next := all[hours[1]+1]
	if !strings.Contains(next, fmt.Sprintf(" reading=%d limit=- named=", 3500*mib)) {
		t.Fatalf("the second hour's processes line is %q, want the usage %d and the limit the cgroup does not set written -", next, 3500*mib)
	}
	// parseProcessesLine reads each figure as a number: the limit written `-`, checked above, is
	// read as 0.
	l = parseProcessesLine(t, guestPrefix, strings.Replace(next, " limit=- ", " limit=0 ", 1))
	if l.trigger != triggerHour || l.window != "2026-11-14T04:00:00Z" || l.at != stamp(h.clock.Now()) {
		t.Fatalf("the second hour's processes line is %q, want trigger hour for the hour from 04:00, read at %s", l.line, stamp(h.clock.Now()))
	}
	if got := l.entries(); len(got) == 0 || got[0] != listed(guestAgent, "tester", 2564*mib, "omp") {
		t.Fatalf("the second hour's processes line names %q, want the agent first at its %d bytes now", got, 2564*mib)
	}
}

// A burst of two kills that the guest kernel made, the counter's one rise of two, each kill named
// at its own scan, has two processes lines, trigger kill, each after its own kill's ended line and
// the first before the second kill's, each from a read at the scan that named its kill: the cgroup's
// usage then, and the processes then. A killed process, which stays in /proc while the kernel
// reaps it, its status with no Rss line, counts unread and is not named.
func TestGuestWritesAProcessesLineAfterEachNamedKill(t *testing.T) {
	const omp = "/opt/omp/bin/omp"
	const agent, cc1, ld = 970, 971, 972
	pod := newFakePod(t)
	pod.setSelfScore(0)
	pod.addGuest(
		guestProcess{fakeProcess: fakeProcess{pid: agent, ppid: 1, start: 9700, exe: omp, args: []string{omp, "--mode", "rpc"}, resident: 2 * gib}},
		command(cc1, 9710, "cc1", 1200, 300*mib),
		command(ld, 9720, "ld", 1200, 900*mib),
	)
	sizeByStatus(pod, agent, "omp", 1900*mib, 64*mib)
	sizeByStatus(pod, cc1, "cc1", 300*mib, 0)
	sizeByStatus(pod, ld, "ld", 900*mib, 0)
	classes := map[int]Class{agent: {Role: "tester", Protected: true, Session: true}, cc1: {Role: "tester"}, ld: {Role: "tester"}}
	cgroup := newFakeCgroup(t, cgroupV2)
	h := newGuestHarness(t, pod.proc, cgroup.dir, classes).run()

	// One rise of two: cc1 shows the kernel's kill at the next scan, and ld at the one after.
	cgroup.setUsage(3900 * mib)
	reaped(pod, cc1, 9710, "cc1")
	cgroup.setKills(2)
	h.tick()
	cgroup.setUsage(3000 * mib)
	reaped(pod, ld, 9720, "ld")
	h.tick()

	if kills := h.reported(); len(kills) != 2 || kills[0].PID != cc1 || kills[1].PID != ld {
		t.Fatalf("the sink took %+v, want cc1 (%d) then ld (%d); the log:\n%s", kills, cc1, ld, h.logged())
	}
	ended, processes := guestLineIndexes(h, linePrefix+"ended "), guestLineIndexes(h, guestPrefix+"processes ")
	if len(ended) != 2 || len(processes) != 2 || ended[0] >= processes[0] || processes[0] >= ended[1] || ended[1] >= processes[1] {
		t.Fatalf("the ended lines are at %v and the processes lines at %v, want cc1's ended line, its processes line, ld's ended line and its processes line, in that order; the log:\n%s",
			ended, processes, h.logged())
	}
	lines := guestProcessesLines(t, h)
	for i, want := range []struct {
		reading uint64
		unread  int
		entries []string
	}{
		{3900 * mib, 1, []string{listed(agent, "tester", 1964*mib, "omp"), listed(ld, "tester", 900*mib, "ld")}},
		{3000 * mib, 2, []string{listed(agent, "tester", 1964*mib, "omp")}},
	} {
		l := lines[i]
		if l.trigger != triggerKill || l.window != stamp(testStart) || l.at != stamp(h.clock.Now()) || l.reading != want.reading || l.limit != podLimit ||
			l.unread != want.unread || l.leftOut != 0 {
			t.Fatalf("processes line %d is %q, want trigger kill for the hour from %s, read at %s, with the usage %d then and the limit %d, %d unread and none left out",
				i, l.line, stamp(testStart), stamp(h.clock.Now()), want.reading, podLimit, want.unread)
		}
		if got := l.entries(); !slices.Equal(got, want.entries) {
			t.Fatalf("processes line %d names\n%s\nwant\n%s", i, strings.Join(got, "\n"), strings.Join(want.entries, "\n"))
		}
	}
}

// Each kill that the guest watch writes unnamed has a processes line after the unnamed line: a
// rise of two that no process shows the kill of has two, right after its one unnamed line of the
// count two, each from a read of its own. A rise of two of which one process shows its kill has one
// after the kill's ended line and one after the unnamed line of the other, the one read of each.
func TestGuestWritesAProcessesLineForEachUnnamedKill(t *testing.T) {
	const omp = "/opt/omp/bin/omp"
	const agent, cc1 = 975, 976
	for _, tc := range []struct {
		name  string
		named bool
	}{
		{"a rise of two that no process shows", false},
		{"a rise of two of which one process shows its kill", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.setSelfScore(0)
			pod.addGuest(
				guestProcess{fakeProcess: fakeProcess{pid: agent, ppid: 1, start: 9750, exe: omp, args: []string{omp, "--mode", "rpc"}, resident: 2 * gib}},
				command(cc1, 9760, "cc1", 1200, 300*mib),
			)
			sizeByStatus(pod, agent, "omp", 1900*mib, 64*mib)
			sizeByStatus(pod, cc1, "cc1", 300*mib, 0)
			classes := map[int]Class{agent: {Role: "tester", Protected: true, Session: true}, cc1: {Role: "tester"}}
			cgroup := newFakeCgroup(t, cgroupV2)
			h := newGuestHarness(t, pod.proc, cgroup.dir, classes)
			reads := recordProcessesReads(h)
			h.run()

			if tc.named {
				reaped(pod, cc1, 9760, "cc1")
			}
			cgroup.setKills(2)
			h.tick()
			h.tickAfter(guestKillWait)

			count := uint64(2)
			if tc.named {
				count = 1
			}
			if got, want := h.lines("killed unnamed"), unnamedLine(count, 2, 700*mib, gib, 16*mib); !slices.Equal(got, []string{want}) {
				t.Fatalf("the unnamed lines are %q, want %q alone; the log:\n%s", got, want, h.logged())
			}
			unnamed := guestLineIndexes(h, guestPrefix+"killed unnamed ")[0]
			ended, processes := guestLineIndexes(h, linePrefix+"ended "), guestLineIndexes(h, guestPrefix+"processes ")
			if tc.named {
				if len(ended) != 1 || !slices.Equal(processes, []int{ended[0] + 1, unnamed + 1}) {
					t.Fatalf("the ended lines are at %v, the unnamed line at %d and the processes lines at %v, want one processes line right after cc1's ended line and one right after the unnamed line; the log:\n%s",
						ended, unnamed, processes, h.logged())
				}
			} else if len(ended) != 0 || !slices.Equal(processes, []int{unnamed + 1, unnamed + 2}) {
				t.Fatalf("the ended lines are at %v, the unnamed line at %d and the processes lines at %v, want no ended line and two processes lines right after the unnamed line; the log:\n%s",
					ended, unnamed, processes, h.logged())
			}
			for i, l := range guestProcessesLines(t, h) {
				if l.trigger != triggerKill || l.reading != gib || l.limit != podLimit || l.leftOut != 0 || len(l.processes) == 0 || l.processes[0].PID != agent {
					t.Fatalf("processes line %d is %q, want trigger kill, the usage %d and the limit %d, none left out, and the agent (%d) first", i, l.line, gib, podLimit, agent)
				}
			}
			// One read of every process the pod shows for each line: cc1 stays in /proc as the
			// kernel reaps it.
			if got, want := slices.Sorted(slices.Values(reads())), []int{agent, agent, cc1, cc1}; !slices.Equal(got, want) {
				t.Fatalf("the reads for the processes lines read the statuses of %v, want %v: one read of each process for each line", got, want)
			}
		})
	}
}

// A process's size in the guest watch's processes line is the RssAnon plus the RssShmem of its
// /proc/<pid>/status, in kB times 1,024, read from the captures of a real Linux kernel's status
// (testdata/status), each checked against the sha256 its capture had. A process of 64 MiB of
// anonymous memory, a 32 MiB memfd and a 16 MiB shared anonymous map is 117,700 KiB, its RssAnon of
// 68,548 kB and its RssShmem of 49,152 kB, and not its VmRSS of 120,860 kB; a process of two
// threads counts once, at 3,328 KiB.
// A status that gives no Rss line is no proof of no memory: a process the scan listed that is a
// zombie by its status read, and a live process whose main thread exited while its other thread
// holds 64 MiB (that thread's own status gives it, which the watch does not read), each count
// unread, are not named, and add nothing to their role's sum; so does a process whose status does
// not read, reaped since the scan listed it (ENOENT).
func TestGuestProcessesLineSizesEachProcessByRssAnonPlusRssShmem(t *testing.T) {
	const pid, tid = 700, 701
	for _, tc := range []struct {
		name string
		// status is the fixture that is the process's status, "" for none; sum its sha256.
		status, sum string
		// zombie and noExe are the process's stat in state Z and its exe unread, as a live
		// process whose main thread exited reads on Linux.
		zombie, noExe bool
		// thread, where set, is the fixture of the status of its live thread tid, and threadSum
		// its sha256.
		thread, threadSum string
		// size is its size in the line, 0 where it counts unread.
		size uint64
	}{
		{name: "anonymous, memfd and shared anonymous memory", status: "anon64-memfd32-sharedanon16.txt",
			sum: "05e6b82980b9b1f27918a1e084b05725a54dd7c497f2286d6c0f9b0fd230a951", size: 117700 * kib},
		{name: "a zombie by its status read", status: "zombie.txt",
			sum: "5563b5dba7c3a6478fbbe11e6523d72b4651d8e9e88def9d68381d58e270e6d1"},
		{name: "a live process whose main thread exited", status: "leader-exited.txt",
			sum: "0f95d64aa47c4cbc17533723b64c918854ff7b6fc9b06d837b6524f2d2004a64", zombie: true, noExe: true,
			thread: "leader-exited-live-thread.txt", threadSum: "08ce08aa18543d62f2d43e60ff104213bffc11f5446c9f7363b44a78f4a9cb04"},
		{name: "a status that does not read"},
		{name: "a process of two threads", status: "python-two-threads.txt",
			sum: "64c382e9b1065621722c169323dba79c3e6aa66929622b2d93b760f03a760322", size: 3328 * kib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := func(name, sum string) string {
				t.Helper()
				data, err := os.ReadFile(filepath.Join("testdata", "status", name))
				if err != nil {
					t.Fatal(err)
				}
				if got := sha256.Sum256(data); hex.EncodeToString(got[:]) != sum {
					t.Fatalf("testdata/status/%s has the sha256 %x, want %s, the capture's: the fixture is no longer the kernel's output", name, got, sum)
				}
				return string(data)
			}
			pod := newFakePod(t)
			pod.setSelfScore(0)
			pod.add(fakeProcess{pid: pid, ppid: 1, start: 7000, args: []string{"python3"}, zombie: tc.zombie, noExe: tc.noExe})
			dir := filepath.Join(pod.proc, strconv.Itoa(pid))
			if tc.status != "" {
				pod.writeWhole(filepath.Join(dir, "status"), fixture(tc.status, tc.sum))
			}
			if tc.thread != "" {
				task := filepath.Join(dir, "task", strconv.Itoa(tid))
				if err := os.MkdirAll(task, 0o755); err != nil {
					t.Fatal(err)
				}
				pod.writeWhole(filepath.Join(task, "status"), fixture(tc.thread, tc.threadSum))
			}
			h := newGuestHarness(t, pod.proc, newFakeCgroup(t, cgroupV2).dir, map[int]Class{pid: {Role: "tester"}}).run()
			h.tickAfter(time.Hour)

			lines := guestProcessesLines(t, h)
			if len(lines) != 1 {
				t.Fatalf("the watch wrote %d processes lines, want the hour's alone; the log:\n%s", len(lines), h.logged())
			}
			l := lines[0]
			var want []string
			wantRoles, unread := map[string]roleSum{}, 1
			if tc.size != 0 {
				want = []string{listed(pid, "tester", tc.size, "python3")}
				wantRoles, unread = map[string]roleSum{"tester": {Count: 1, Bytes: tc.size}}, 0
			}
			if got := l.entries(); !slices.Equal(got, want) {
				t.Fatalf("the processes line names %q, want %q", got, want)
			}
			if l.named != len(want) || l.unread != unread || l.restCount != 0 || l.restBytes != 0 || !maps.Equal(l.roles, wantRoles) || l.noRole != (roleSum{}) {
				t.Fatalf("the processes line is %q, want %d named, %d unread, no rest, the roles %+v and no process of no role", l.line, len(want), unread, wantRoles)
			}
		})
	}
}
