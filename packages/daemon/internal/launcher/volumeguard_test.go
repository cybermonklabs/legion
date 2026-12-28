//go:build linux

package launcher

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

const (
	volumeGuardNamespaceEnv = "LEGION_LAUNCHER_VOLUME_GUARD_NAMESPACE"
	volumeGuardProcessEnv   = "LEGION_LAUNCHER_VOLUME_GUARD_PROCESS"
)

func init() {
	helperChildVariables = append(helperChildVariables, volumeGuardNamespaceEnv, volumeGuardProcessEnv)
}

type fixtureProcess struct {
	pid       int
	cwd       string
	exe       string
	root      string
	fds       []string
	maps      []string
	threads   map[int]string
	fdRefused bool
	fdIsFile  bool
	reader    bool
}

func writeProcFixture(t *testing.T, processes ...fixtureProcess) (string, []int) {
	t.Helper()
	root := t.TempDir()
	pids := make([]int, 0, len(processes))
	for _, process := range processes {
		pids = append(pids, writeFakeProcess(t, root, process))
	}
	return root, pids
}

func writeFakeProcess(t *testing.T, root string, process fixtureProcess) int {
	t.Helper()
	pid := process.pid
	switch {
	case process.reader:
		pid = os.Getpid()
	case pid == os.Getpid():
		pid += 100000
	}
	dir := filepath.Join(root, strconv.Itoa(pid))
	mkdirFixture(t, dir)
	for name, target := range map[string]string{"cwd": process.cwd, "exe": process.exe, "root": process.root} {
		if target == "" {
			continue
		}
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	switch {
	case process.fdIsFile:
		if err := os.WriteFile(filepath.Join(dir, "fd"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	case process.fdRefused:
		fd := filepath.Join(dir, "fd")
		mkdirFixture(t, fd)
		if err := os.Chmod(fd, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(fd, 0o700) })
	case len(process.fds) > 0:
		fd := filepath.Join(dir, "fd")
		mkdirFixture(t, fd)
		for at, target := range process.fds {
			if err := os.Symlink(target, filepath.Join(fd, strconv.Itoa(3+at))); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(process.maps) > 0 {
		var body strings.Builder
		for _, mapped := range process.maps {
			fmt.Fprintf(&body, "7f0b2c000000-7f0b2c021000 r-xp 00000000 fd:01 131074 %s\n", mapped)
		}
		body.WriteString("7f0b2c021000-7f0b2c022000 rw-p 00000000 00:00 0 \n")
		body.WriteString("7ffd4c3f0000-7ffd4c411000 rw-p 00000000 00:00 0                          [stack]\n")
		if err := os.WriteFile(filepath.Join(dir, "maps"), []byte(body.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for tid, cwd := range process.threads {
		task := filepath.Join(dir, "task", strconv.Itoa(tid))
		mkdirFixture(t, task)
		if err := os.Symlink(cwd, filepath.Join(task, "cwd")); err != nil {
			t.Fatal(err)
		}
	}
	return pid
}

func mkdirFixture(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func reclaimableRootPaths() []string {
	paths := make([]string, 0, len(ReclaimableRoots))
	for _, root := range ReclaimableRoots {
		paths = append(paths, root.Path)
	}
	return paths
}

func TestTheUsedPathSetReadsEveryProcEntry(t *testing.T) {
	t.Parallel()
	const (
		entry = "/legion/scratch/cache/ms-playwright"
		held  = entry + "/chromium-1200/chrome-linux/chrome"
		never = "/legion/scratch/cache/some-tool"
	)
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
		t.Run(source.name, func(t *testing.T) {
			process := fixtureProcess{pid: 101}
			source.place(&process, held)
			proc, _ := writeProcFixture(t, process)
			used := readUsedPaths(proc, reclaimableRootPaths(), os.Getpid())
			if len(used.Refused) > 0 {
				t.Fatalf("the fixture was refused: %v", used.Refused)
			}
			if len(used.paths) == 0 {
				t.Fatalf("the reader found no path at all through %s", source.name)
			}
			if !used.Covers(entry) {
				t.Errorf("Covers(%s) = false through %s, want an entry a process holds something under to count as used; the reader found %v",
					entry, source.name, used.paths)
			}
			if !used.Covers(held) {
				t.Errorf("Covers(%s) = false through %s, want a path on the entry itself to count as much as one under it", held, source.name)
			}
			if used.Covers(never) {
				t.Errorf("Covers(%s) = true through %s, want nothing: no process of the fixture names it", never, source.name)
			}
		})
	}
}

func TestTheUsedPathSetLeavesTheReadersOwnProcessOut(t *testing.T) {
	t.Parallel()
	const (
		own   = "/legion/go/build/ab/abcdefabcdefabcdefabcdefabcdefab-a"
		other = "/legion/go/build/cd/cdefabcdefabcdefabcdefabcdefabcd-d"
	)
	proc, _ := writeProcFixture(t,
		fixtureProcess{reader: true, fds: []string{own}, cwd: "/legion/go/build"},
		fixtureProcess{pid: os.Getpid() + 1, fds: []string{other}},
	)
	used := readUsedPaths(proc, reclaimableRootPaths(), os.Getpid())
	if len(used.Refused) > 0 {
		t.Fatalf("the fixture was refused: %v", used.Refused)
	}
	if used.Covers(own) {
		t.Errorf("Covers(%s) = true, want the reader's own process left out: the trimmer holds a handle on every root it lists", own)
	}
	if !used.Covers(other) {
		t.Errorf("Covers(%s) = false, want another process's handle to count; the reader found %v", other, used.paths)
	}
}

func TestTheUsedPathSetNamesEveryProcessWhoseProcWasRefused(t *testing.T) {
	t.Parallel()
	const (
		stillRead = "/legion/scratch/tmp/go-build2026/one"
		gone      = "/legion/scratch/tmp/go-build1999/two"
	)
	stagings := []struct {
		name    string
		process fixtureProcess
	}{
		{"a file where the fd directory belongs", fixtureProcess{pid: 301, cwd: stillRead, fdIsFile: true}},
	}
	if os.Geteuid() == 0 {
		t.Log("the test process is root, which reads a mode-000 directory, so only the file-where-a-directory-belongs staging runs")
	} else {
		stagings = append(stagings, struct {
			name    string
			process fixtureProcess
		}{"a directory the kernel refuses", fixtureProcess{pid: 302, cwd: stillRead, fdRefused: true}})
	}
	for _, staging := range stagings {
		t.Run(staging.name, func(t *testing.T) {
			proc, pids := writeProcFixture(t, staging.process, fixtureProcess{pid: 400, fds: []string{gone}}, fixtureProcess{pid: 500})
			used := readUsedPaths(proc, reclaimableRootPaths(), os.Getpid())
			if len(used.Refused) != 1 {
				t.Fatalf("Refused = %v, want exactly the one process this case made unreadable", used.Refused)
			}
			if pid := strconv.Itoa(pids[0]); !strings.Contains(used.Refused[0], pid) {
				t.Errorf("Refused[0] = %q, want the refused process %s named in it", used.Refused[0], pid)
			}
			if !used.Covers(stillRead) {
				t.Errorf("Covers(%s) = false, want what was read of the refused process before the refusal to count", stillRead)
			}
			if !used.Covers(gone) {
				t.Errorf("Covers(%s) = false, want the readable process's own handle", gone)
			}
		})
	}
}

func TestADeadProcessIsNoRefusal(t *testing.T) {
	t.Parallel()
	const held = "/legion/scratch/tmp/go-build2026/open"
	for _, tc := range []struct {
		name           string
		state          byte
		flags, threads int
		next           byte
		forged, holds  bool
		laterEntry     bool
		wantRefused    int
	}{
		{name: "Z with one thread", state: 'Z', threads: 1},
		{name: "Z with one thread skips a later descriptor", state: 'Z', threads: 1, laterEntry: true},
		{name: "Z with two threads", state: 'Z', threads: 2, holds: true, wantRefused: 1},
		{name: "S", state: 'S', threads: 1, wantRefused: 1},
		{name: "missing stat", wantRefused: 1},
		{name: "exiting then Z", state: 'R', flags: 4, threads: 1, next: 'Z'},
		{name: "still exiting", state: 'R', flags: 4, threads: 1, wantRefused: 1},
		{name: "forged State line", state: 'S', threads: 1, forged: true, wantRefused: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			process := fixtureProcess{pid: 325}
			if tc.holds || tc.laterEntry {
				process.fds = []string{held}
			}
			root, pids := writeProcFixture(t, process)
			dir := filepath.Join(root, strconv.Itoa(pids[0]))
			write := func(entry, text string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, entry), []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("cwd", "")
			write("exe", "")
			name := "volume-guard ) child"
			if tc.forged {
				name = "child\nState:\tZ"
				write("status", "Name:\t"+name+"\nState:\tS\nThreads:\t1\n")
			}
			writeStat := func(state byte, flags int) {
				t.Helper()
				write("stat", fmt.Sprintf("%d (%s) %c 0 0 0 0 0 %d 0 0 0 0 0 0 0 0 0 0 %d\n",
					pids[0], name, state, flags, tc.threads))
			}
			if tc.state != 0 {
				writeStat(tc.state, tc.flags)
			}
			now := time.Unix(0, 0)
			clock := fault.ProcReadClock{
				Now: func() time.Time { return now },
				Sleep: func(d time.Duration) {
					now = now.Add(d)
					if tc.next != 0 {
						writeStat(tc.next, 0)
					}
				},
			}
			used := readUsedPathsWithClock(root, reclaimableRootPaths(), clock, os.Getpid())
			if n := len(used.Refused); n != tc.wantRefused {
				t.Fatalf("Refused = %q (%d), want %d", used.Refused, n, tc.wantRefused)
			}
			if tc.holds && !used.Covers(held) {
				t.Errorf("Covers(%q) = false for the fd of a leader with a live thread", held)
			}
			if tc.laterEntry && used.Covers(held) {
				t.Errorf("Covers(%q) = true; the descriptor was read after cwd proved the process exited", held)
			}
			if tc.wantRefused != 0 && tc.state != 0 {
				for _, fragment := range []string{strconv.Quote(name), fmt.Sprintf("state=%c", tc.state), fmt.Sprintf("threads=%d", tc.threads)} {
					if !strings.Contains(used.Refused[0], fragment) {
						t.Errorf("refusal %q does not contain %q", used.Refused[0], fragment)
					}
				}
			}
		})
	}
}

func TestAZombieOfThePodIsNoRefusal(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cmd := exec.Command("/bin/true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	zombie := false
	t.Cleanup(func() {
		if !zombie {
			_ = cmd.Process.Kill()
		}
		if err := cmd.Wait(); zombie && err != nil {
			t.Errorf("reap the child: %v", err)
		}
	})
	pid := strconv.Itoa(cmd.Process.Pid)
	proc := filepath.Join("/proc", pid)
	testwait.Until(t, "the child's /proc stat to show Z", func() (string, bool) {
		raw, err := os.ReadFile(filepath.Join(proc, "stat"))
		if err != nil {
			return err.Error(), false
		}
		stat, err := fault.ParseProcStat(raw)
		return string(raw), err == nil && stat.State == 'Z'
	})
	zombie = true
	if err := os.Symlink(proc, filepath.Join(root, pid)); err != nil {
		t.Fatal(err)
	}
	_, linkErr := os.Readlink(filepath.Join(proc, "cwd"))
	t.Logf("unreaped child %s: %v", pid, linkErr)
	if used := readUsedPaths(root, reclaimableRootPaths(), os.Getpid()); len(used.Refused) != 0 {
		t.Errorf("unreaped child %s was refused: %q", pid, used.Refused)
	}
}

func TestAProcessHoldsEachRootOnceHoweverManyDescriptorsItHasOnIt(t *testing.T) {
	t.Parallel()
	roots := reclaimableRootPaths()
	tmp, build, bun := roots[0], roots[1], roots[3]
	process := fixtureProcess{pid: 101}
	for range 300 {
		process.fds = append(process.fds, bun)
	}
	process.fds = append(process.fds, build, build, build+"/ab/abcdef-a")
	proc, pids := writeProcFixture(t, process)

	read := procProcess{dir: filepath.Join(proc, strconv.Itoa(pids[0])), under: roots,
		lines: bufio.NewReaderSize(nil, procMapsReadBytes)}
	read.read()
	if read.refusal != "" {
		t.Fatalf("the fixture's process was refused: %s", read.refusal)
	}
	held := slices.Compact(slices.Sorted(slices.Values(read.held)))
	if want := []string{build, bun}; len(read.held) != len(want) || !slices.Equal(held, want) {
		t.Errorf("the process holds %d roots, %q among them, want each root it has a descriptor on once: %q", len(read.held), held, want)
	}
	used := readUsedPaths(proc, roots, os.Getpid())
	if !used.Holds(bun) || !used.Holds(build) || used.Holds(tmp) {
		t.Errorf("Holds answers %t for %s, %t for %s and %t for %s, want the two roots the process holds and not the third",
			used.Holds(bun), bun, used.Holds(build), build, used.Holds(tmp), tmp)
	}
}

func TestTheAgeGuardReadsTheNewestTimeAnywhereInAnEntry(t *testing.T) {
	t.Parallel()
	old := time.Now().Add(-48 * time.Hour)
	fresh := time.Now().Add(-time.Minute)
	dir := t.TempDir()
	held, err := openVolumeDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })

	tree := filepath.Join(dir, "go-build2026")
	deep := filepath.Join(tree, "ab", "cd")
	mkdirFixture(t, deep)
	inside := filepath.Join(deep, "out")
	writeAged(t, inside, fresh)
	for _, aged := range []string{deep, filepath.Join(tree, "ab"), tree} {
		if err := os.Chtimes(aged, old, old); err != nil {
			t.Fatal(err)
		}
	}
	own, err := os.Lstat(tree)
	if err != nil {
		t.Fatal(err)
	}
	if own.ModTime().After(fresh.Add(-time.Second)) {
		t.Fatalf("the tree's own time is %s, want the old one this case set: the case would prove nothing", own.ModTime())
	}
	newest, err := newestModTime(held, "go-build2026", nil)
	if err != nil {
		t.Fatalf("newestModTime(%s): %v", tree, err)
	}
	if newest.Sub(fresh).Abs() > time.Second {
		t.Errorf("newestModTime(%s) = %s, want the time %s of the one fresh file deep inside it, not the tree's own %s",
			tree, newest, fresh, own.ModTime())
	}

	file := filepath.Join(dir, "lone")
	writeAged(t, file, fresh)
	if newest, err := newestModTime(held, "lone", nil); err != nil || newest.Sub(fresh).Abs() > time.Second {
		t.Errorf("newestModTime(%s) = %s, %v, want the file's own time %s", file, newest, err, fresh)
	}

	stop := filepath.Join(dir, "go-build1999")
	late := filepath.Join(stop, "9-late")
	mkdirFixture(t, late)
	writeAged(t, filepath.Join(stop, "0-early"), fresh)
	if err := os.Chtimes(stop, old, old); err != nil {
		t.Fatal(err)
	}
	cutoff := time.Now().Add(-time.Hour)
	if os.Geteuid() == 0 {
		t.Log("the test process is root, which reads a mode-000 directory, so the early stop runs over a readable tree alone")
	} else {
		if err := os.Chmod(late, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(late, 0o700) })
		if _, err := newestModTime(held, "go-build1999", nil); err == nil {
			t.Error("a full walk of the tree read the directory this case made unreadable, so the early stop below proves nothing")
		}
	}
	switch newer, err := newerThan(held, "go-build1999", cutoff, nil); {
	case err != nil:
		t.Errorf("newerThan(%s) walked past the first fresh file: %v", stop, err)
	case !newer:
		t.Errorf("newerThan(%s, %s) = false, want the fresh file under its first name to stop the walk", stop, cutoff)
	}

	if newer, err := newerThan(held, "go-build2026", time.Now(), nil); err != nil || newer {
		t.Errorf("newerThan(%s, now) = %v, %v, want false: nothing in it was written in this second", tree, newer, err)
	}
}

func writeAged(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestTheGuardWalkReadsNothingThroughAChildSwappedForARelativeLinkCrossingAnAbsoluteOne(t *testing.T) {
	t.Parallel()
	old := time.Now().Add(-48 * time.Hour)
	fresh := time.Now().Add(-time.Minute)
	dir := t.TempDir()
	held, err := openVolumeDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })

	bait := t.TempDir()
	baitFile := filepath.Join(bait, "sh", "TOKEN")
	mkdirFixture(t, filepath.Dir(baitFile))
	writeAged(t, baitFile, fresh)

	tree := filepath.Join(dir, "go-build2026")
	swapped := filepath.Join(tree, "scratch")
	mkdirFixture(t, filepath.Join(tree, "aa"))
	mkdirFixture(t, swapped)
	writeAged(t, filepath.Join(tree, "aa", "out"), old)
	writeAged(t, filepath.Join(swapped, "out"), old)
	if err := os.Symlink(bait, filepath.Join(tree, "zz")); err != nil {
		t.Fatal(err)
	}
	for _, aged := range []string{filepath.Join(tree, "aa"), swapped, tree} {
		if err := os.Chtimes(aged, old, old); err != nil {
			t.Fatal(err)
		}
	}

	switch info, err := os.Lstat(baitFile); {
	case err != nil:
		t.Fatalf("the bait %s: %v — the case would read a behaviour nothing staged", baitFile, err)
	case !info.ModTime().After(old):
		t.Fatalf("the bait %s reads %s old, want it newer than the %s of the entry: the case could not tell a walk that read it from one that did not", baitFile, info.ModTime(), old)
	}

	swaps := 0
	newest := time.Time{}
	var visited []string
	walked := walkEntries(held, "go-build2026", nil, func(info os.FileInfo) error {
		visited = append(visited, info.Name())
		if at := info.ModTime(); at.After(newest) {
			newest = at
		}
		if info.Name() != "aa" || swaps > 0 {
			return nil
		}
		swaps++
		if err := os.Rename(swapped, swapped+".real"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("zz", "sh"), swapped); err != nil {
			t.Fatal(err)
		}
		return nil
	})

	if swaps != 1 {
		t.Fatalf("the swap was made %d times, want the one the visit of the entry's first child makes: the case staged nothing; the walk read %v", swaps, visited)
	}
	if walked == nil {
		t.Errorf("the walk read the whole of %s with a child of it swapped for a link: a level it may not open is the error the guard answers with", tree)
	} else if want := strconv.Quote(filepath.Base(tree) + "/" + filepath.Base(swapped)); !strings.Contains(walked.Error(), want) {
		t.Errorf("the walk answered %v, want an error naming %s, the child it could not open, from the entry: the pod's log is read by a person", walked, want)
	}
	for _, name := range visited {
		if name == "TOKEN" || name == "sh" {
			t.Errorf("the walk read %s of the tree the links lead to; it read %v", name, visited)
		}
	}
	if !newest.Before(fresh) {
		t.Errorf("the walk answered %s as the newest time in %s, want a time of its own files at %s: the file written at %s is in %s and not on the volume",
			newest, tree, old, fresh, bait)
	}
}

//nolint:paralleltest // it measures the whole process's heap, which parallel tests allocate on.
func TestTheGuardWalkHoldsABatchOfALevelsNamesAndNotAllOfThem(t *testing.T) {
	const names, sample, bound = 20000, 2000, 1 << 20
	dir := t.TempDir()
	wide := filepath.Join(dir, "entry", "wide")
	mkdirFixture(t, wide)
	for at := range names {
		if err := os.WriteFile(filepath.Join(wide, fmt.Sprintf("%05d", at)+strings.Repeat("n", 195)), nil, 0o644); err != nil {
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
	visited, peak := 0, before
	err = walkEntries(held, "entry", nil, func(os.FileInfo) error {
		visited++
		if visited%sample == 0 {
			peak = max(peak, live())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if visited != names+1 {
		t.Fatalf("the walk visited %d entries, want the directory and its %d names", visited, names)
	}
	if rise := peak - before; rise > bound {
		t.Errorf("the live heap rose %d bytes over the walk of a directory of %d names, want no more than %d: the walk held the level whole", rise, names, bound)
	}
}

func TestTheGuardWalkAsksItsStopBetweenTheBatchesOfOneDirectory(t *testing.T) {
	t.Parallel()
	const names = 2000
	dir := t.TempDir()
	wide := filepath.Join(dir, "wide")
	mkdirFixture(t, wide)
	for at := range names {
		if err := os.WriteFile(filepath.Join(wide, fmt.Sprintf("%05d", at)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	held, err := openVolumeDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })

	stop := errors.New("the sweep's budget ran out")
	visited := 0
	err = walkEntries(held, "wide", func() error {
		if visited > 0 {
			return stop
		}
		return nil
	}, func(os.FileInfo) error {
		visited++
		return nil
	})
	if !errors.Is(err, stop) {
		t.Errorf("the walk of a directory of %d names answered %v, want the stop asked for after its first name", names, err)
	}
	if visited > walkEntriesBatch {
		t.Errorf("the walk visited %d of the directory's %d names after its stop was asked for at the first, want no more than the batch of %d it was reading",
			visited, names, walkEntriesBatch)
	}
}

func TestTheKindGuardReadsEveryEntryWithLstat(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	workspace := filepath.Join(dir, "workspaces", "cybermonklabs", "legion", "infra-2009")
	mkdirFixture(t, workspace)
	entries := map[string]string{}
	for _, name := range []string{"a-directory", "ms-playwright"} {
		entries[name] = filepath.Join(dir, name)
		mkdirFixture(t, entries[name])
	}
	entries["a-file"] = filepath.Join(dir, "a-file")
	writeAged(t, entries["a-file"], time.Now())
	entries["a-link"] = filepath.Join(dir, "a-link")
	if err := os.Symlink(workspace, entries["a-link"]); err != nil {
		t.Fatal(err)
	}
	entries["a-pipe"] = filepath.Join(dir, "a-pipe")
	if err := unix.Mkfifo(entries["a-pipe"], 0o644); err != nil {
		t.Fatal(err)
	}
	held, err := openVolumeDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })

	for _, tc := range []struct {
		entry string
		rule  EntryRule
		ok    bool
		why   []string
	}{
		{"a-directory", GoBuildTrees, true, nil},
		{"a-file", GoBuildTrees, false, []string{"go-build tree", "a directory", "a regular file"}},
		{"a-link", GoBuildTrees, false, []string{"a symbolic link", "never follows"}},
		{"a-file", GoCacheEntries, true, nil},
		{"a-directory", GoCacheEntries, true, nil},
		{"a-link", GoCacheEntries, false, []string{"a symbolic link", "never follows"}},
		{"a-pipe", GoCacheEntries, false, []string{"go build cache entry", "a named pipe"}},
		{"a-directory", ImmediateChildren, true, nil},
		{"a-file", ImmediateChildren, false, []string{"immediate child", "a directory", "a regular file"}},
		{"a-link", ImmediateChildren, false, []string{"a symbolic link", "never follows"}},
	} {
		ok, why, err := entryKindOK(held, tc.entry, tc.rule)
		switch {
		case err != nil:
			t.Errorf("entryKindOK(%s, %s): %v", tc.entry, tc.rule, err)
		case ok != tc.ok:
			t.Errorf("entryKindOK(%s, %s) = %t, %q, want %t", tc.entry, tc.rule, ok, why, tc.ok)
		case ok && why != "":
			t.Errorf("entryKindOK(%s, %s) passed the entry and gave the reason %q, want none", tc.entry, tc.rule, why)
		}
		for _, want := range tc.why {
			if !strings.Contains(why, want) {
				t.Errorf("entryKindOK(%s, %s) gave the reason %q, want %q in it", tc.entry, tc.rule, why, want)
			}
		}
	}
	if _, err := os.Stat(workspace); err != nil {
		t.Errorf("the workspace the link points into: %v", err)
	}
	if ok, why, err := entryKindOK(held, "absent", ImmediateChildren); err == nil || ok || why != "" {
		t.Errorf("entryKindOK over an absent entry = %t, %q, %v, want the read's own error", ok, why, err)
	}
}

type guardTree struct {
	Self   string
	Copy   string
	Open   string
	Mapped string
	Cwd    string
	Root   string
	Unused string
	Ready  string
}

type volumeGuardProcess struct {
	Kind   string
	Open   string
	Mapped string
	Cwd    string
	Root   string
	Marker string
}

var guardHeldFile *os.File

func TestThePodsProcessesAreVisibleThroughEveryProcEntry(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	tree := guardTree{
		Self:   self,
		Copy:   filepath.Join(dir, "bin", "legion-volume-guard-probe"),
		Open:   filepath.Join(dir, "open", "held.bin"),
		Mapped: filepath.Join(dir, "mapped", "loaded.so"),
		Cwd:    filepath.Join(dir, "cwd"),
		Root:   filepath.Join(dir, "root"),
		Unused: filepath.Join(dir, "unused"),
		Ready:  filepath.Join(dir, "ready"),
	}
	for _, made := range []string{filepath.Dir(tree.Copy), filepath.Dir(tree.Open), filepath.Dir(tree.Mapped), tree.Cwd, tree.Root, tree.Unused, tree.Ready} {
		mkdirFixture(t, made)
	}
	for _, held := range []string{tree.Open, tree.Mapped} {
		if err := os.WriteFile(held, []byte("held"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyExecutable(self, tree.Copy); err != nil {
		t.Fatal(err)
	}
	plan, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	attr, err := roleNamespaceAttr(false)
	if err != nil {
		t.Fatal(err)
	}
	output := &lockedBuffer{}
	child := exec.Command(self, reentry(t, "TestVolumeGuardNamespaceHelper")...)
	child.Dir = "/"
	child.Env = append(os.Environ(), volumeGuardNamespaceEnv+"="+string(plan))
	child.SysProcAttr = attr
	child.Stdout, child.Stderr = output, output
	if _, err := child.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatalf("the child in the role's namespaces: %v", err)
	}
	ended := make(chan error, 1)
	go func() {
		ended <- child.Wait()
		close(ended)
	}()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		<-ended
	})

	markers := []string{filepath.Join(tree.Ready, "opener"), filepath.Join(tree.Ready, "runner"), filepath.Join(tree.Ready, "mapper"), filepath.Join(tree.Root, "chrooted")}
	testwait.Eventually(t, "the four processes' ready markers", func() bool {
		select {
		case err := <-ended:
			t.Fatalf("the child in the role's namespaces ended before its processes were ready: %v\n%s", err, output.String())
		default:
		}
		for _, marker := range markers {
			if _, err := os.Stat(marker); err != nil {
				return false
			}
		}
		return true
	})

	used := readUsedPaths("/proc", []string{dir}, os.Getpid())
	if len(used.paths) == 0 {
		t.Fatalf("the reader found no path at all in this container's /proc; refused %v", used.Refused)
	}
	t.Logf("the container's /proc gave %d paths, and refused %d processes: %v", len(used.paths), len(used.Refused), used.Refused)
	for _, tc := range []struct {
		entries string
		path    string
	}{
		{"fd", tree.Open},
		{"cwd and task/<tid>/cwd", tree.Cwd},
		{"exe and maps", tree.Copy},
		{"maps alone", tree.Mapped},
		{"root", tree.Root},
	} {
		if !used.Covers(tc.path) {
			t.Errorf("Covers(%s) = false, want this container's own /proc to name it through %s; refused %v", tc.path, tc.entries, used.Refused)
		}
	}
	if !threadCwdNames(t, tree.Cwd) {
		t.Errorf("no task/<tid>/cwd of this container's /proc names %s, so the reader's thread entry read nothing here", tree.Cwd)
	}
	if used.Covers(tree.Unused) {
		t.Errorf("Covers(%s) = true, want nothing: no process of the tree uses it, and a reader that answers yes to everything guards nothing", tree.Unused)
	}
}

func threadCwdNames(t *testing.T, cwd string) bool {
	t.Helper()
	processes, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, process := range processes {
		if _, err := strconv.Atoi(process.Name()); err != nil {
			continue
		}
		threads, err := os.ReadDir(filepath.Join("/proc", process.Name(), "task"))
		if err != nil {
			continue
		}
		for _, thread := range threads {
			if target, err := os.Readlink(filepath.Join("/proc", process.Name(), "task", thread.Name(), "cwd")); err == nil && target == cwd {
				return true
			}
		}
	}
	return false
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestVolumeGuardNamespaceHelper(t *testing.T) {
	encoded := os.Getenv(volumeGuardNamespaceEnv)
	if encoded == "" {
		return
	}
	var tree guardTree
	if err := json.Unmarshal([]byte(encoded), &tree); err != nil {
		fmt.Fprintln(os.Stderr, "volume-guard namespace child:", err)
		os.Exit(2)
	}
	var pipes []io.WriteCloser
	for _, process := range []volumeGuardProcess{
		{Kind: "opener", Open: tree.Open, Cwd: tree.Cwd, Marker: filepath.Join(tree.Ready, "opener")},
		{Kind: "runner", Marker: filepath.Join(tree.Ready, "runner")},
		{Kind: "mapper", Mapped: tree.Mapped, Marker: filepath.Join(tree.Ready, "mapper")},
		{Kind: "chrooter", Root: tree.Root, Marker: "/chrooted"},
	} {
		plan, err := json.Marshal(process)
		if err != nil {
			fmt.Fprintln(os.Stderr, "volume-guard namespace child:", err)
			os.Exit(2)
		}
		argv0 := tree.Self
		if process.Kind == "runner" {
			argv0 = tree.Copy
		}
		started := exec.Command(argv0, reentry(t, "TestVolumeGuardProcessHelper")...)
		started.Dir = "/"
		started.Env = append(os.Environ(), volumeGuardProcessEnv+"="+string(plan))
		started.Stdout, started.Stderr = os.Stdout, os.Stderr
		stdin, err := started.StdinPipe()
		if err != nil {
			fmt.Fprintln(os.Stderr, "volume-guard namespace child:", process.Kind, err)
			os.Exit(2)
		}
		pipes = append(pipes, stdin)
		if err := started.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "volume-guard namespace child:", process.Kind, err)
			os.Exit(2)
		}
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	runtime.KeepAlive(pipes)
	exitHelper(t)
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestVolumeGuardProcessHelper(t *testing.T) {
	encoded := os.Getenv(volumeGuardProcessEnv)
	if encoded == "" {
		return
	}
	var plan volumeGuardProcess
	if err := json.Unmarshal([]byte(encoded), &plan); err != nil {
		fmt.Fprintln(os.Stderr, "volume-guard process:", err)
		os.Exit(2)
	}
	fail := func(err error) {
		fmt.Fprintln(os.Stderr, "volume-guard process:", plan.Kind, err)
		os.Exit(2)
	}
	switch plan.Kind {
	case "opener":
		if err := os.Chdir(plan.Cwd); err != nil {
			fail(err)
		}
		file, err := os.Open(plan.Open)
		if err != nil {
			fail(err)
		}
		guardHeldFile = file
	case "runner":
	case "mapper":
		file, err := os.Open(plan.Mapped)
		if err != nil {
			fail(err)
		}
		info, err := file.Stat()
		if err != nil {
			fail(err)
		}
		if _, err := unix.Mmap(int(file.Fd()), 0, int(info.Size()), unix.PROT_READ, unix.MAP_PRIVATE); err != nil {
			fail(err)
		}
		if err := file.Close(); err != nil {
			fail(err)
		}
	case "chrooter":
		if err := unix.Chroot(plan.Root); err != nil {
			fail(err)
		}
	default:
		fail(fmt.Errorf("no kind named %q", plan.Kind))
	}
	if err := os.WriteFile(plan.Marker, nil, 0o644); err != nil {
		fail(err)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	exitHelper(t)
}

func TestAProcessStandingInARootIsNoHoldOnIt(t *testing.T) {
	t.Parallel()
	for _, stand := range []struct {
		name  string
		place func(process *fixtureProcess, path string)
	}{
		{"its working directory", func(p *fixtureProcess, path string) { p.cwd = path }},
		{"a thread's working directory", func(p *fixtureProcess, path string) { p.threads = map[int]string{p.pid + 1: path} }},
	} {
		t.Run(stand.name, func(t *testing.T) {
			f := newTrimFixture(t, 3)
			root := f.roots[0]
			if root.Entry != GoBuildTrees {
				t.Fatalf("the first reclaimable root is %+v, want the Go build trees' root, $TMPDIR", root)
			}
			process := fixtureProcess{pid: 4201}
			stand.place(&process, root.Path)
			f.proc, _ = writeProcFixture(t, process)
			f.useVolume(steady(90))
			f.setSettings(trimSettings())

			f.trimmer().sweep(context.Background(), *trimSettings(), steady(90)(0))

			under := 0
			for _, entry := range f.entries {
				if !strings.HasPrefix(entry.path, root.Path+"/") {
					continue
				}
				under++
				if f.exists(entry.path) {
					t.Errorf("the sweep left %s, under the root %s that a process stands in through %s and holds no handle on", entry.path, root.Path, stand.name)
				}
			}
			if under == 0 {
				t.Fatalf("the fixture holds no entry under %s: the case can tell nothing apart", root.Path)
			}
			if said := f.logged("is held open by a process of the pod"); said != 0 {
				t.Errorf("the sweep said %d times that a root is held open, want none: %q", said, f.linesWritten())
			}
			f.assertProtected()
		})
	}
}
