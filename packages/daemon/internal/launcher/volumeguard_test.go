//go:build linux

package launcher

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

// The guards' cases. The file builds only under Linux, as roleinit_test.go does: the last case
// runs real processes in the namespaces a role runs in, with roleNamespaceAttr's own clone flags
// and uid mapping, and reads them through the container's own /proc — the pod this trimmer was
// written for, and the one thing a fixture /proc cannot prove. The fixture cases keep company
// with it because they are the same guards read a cheaper way.

// The two re-entrant helpers the pod case runs as processes of its own: the child cloned into
// the role's namespaces, and each of the four processes it starts inside them. Each is the test
// binary re-executed with its own LEGION_ marker, which fixtureenv.Guard would take out, so
// TestMain runs no Guard in such a child (helperChildVariables, main_test.go); this file is
// Linux-only, so it registers its markers itself rather than leaving them in that list.
const (
	volumeGuardNamespaceEnv = "LEGION_LAUNCHER_VOLUME_GUARD_NAMESPACE"
	volumeGuardProcessEnv   = "LEGION_LAUNCHER_VOLUME_GUARD_PROCESS"
)

func init() {
	helperChildVariables = append(helperChildVariables, volumeGuardNamespaceEnv, volumeGuardProcessEnv)
}

// fixtureProcess is one process of a /proc a case builds: only the entries that case needs, so a
// reader that found the path through another entry fails the case that asked for this one.
type fixtureProcess struct {
	pid     int
	cwd     string
	exe     string
	root    string
	fds     []string
	maps    []string
	threads map[int]string
	// fdRefused stages a refusal: the fd directory is made unreadable (mode 000), which refuses
	// only a reader that is not root. fdIsFile stages the same branch for any reader, with a
	// regular file where the fd directory belongs.
	fdRefused bool
	fdIsFile  bool
	// reader places the process at the test binary's own pid, os.Getpid(), and pid is then not
	// read: it is the process readUsedPaths is told is its own and must leave out. Every other
	// process is moved off that pid (writeFakeProcess).
	reader bool
}

// writeProcFixture builds a /proc of the test's own and answers its path and the pid each
// process was given, in the order given, which a case reads back rather than the pid it asked
// for (writeFakeProcess).
func writeProcFixture(t *testing.T, processes ...fixtureProcess) (string, []int) {
	t.Helper()
	root := t.TempDir()
	pids := make([]int, 0, len(processes))
	for _, process := range processes {
		pids = append(pids, writeFakeProcess(t, root, process))
	}
	return root, pids
}

// writeFakeProcess writes one process into the fixture /proc at root and answers the pid it
// used. The used-path reader passes over its own process (readUsedPaths, pid == self), and self
// is this test binary's real pid, so a fake process given that number would be read as the
// reader itself and skipped. A pod that has run for a while hands the test binary pids in the
// very ranges these cases stage, which made the two-hundred-process case count 199 about once a
// run on 2026-11-13. So a process asking for os.Getpid() is moved to a pid no case stages, and a
// case that means the reader's own process says so with reader.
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
		// The target need not exist: /proc's entries are the kernel's answer about a path, and a
		// fixture that made each one would be making the very directories it asks the guard
		// about.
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
			// One mapping as /proc writes it: the address range, the permissions, the offset,
			// the device and the inode, then the path.
			fmt.Fprintf(&body, "7f0b2c000000-7f0b2c021000 r-xp 00000000 fd:01 131074 %s\n", mapped)
		}
		// The two kinds of line that name no file, which every real maps file carries.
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

// reclaimableRootPaths is the pod's reclaimable roots as the used-path read is given them: the
// paths whose own use, or a use under which, the sweep asks about (readUsedPaths). The fixture
// cases name paths of the pod's own layout, so they read through the pod's own roots.
func reclaimableRootPaths() []string {
	paths := make([]string, 0, len(ReclaimableRoots))
	for _, root := range ReclaimableRoots {
		paths = append(paths, root.Path)
	}
	return paths
}

// Every one of the six /proc entries is read, driven one path at a time: each case builds a
// /proc holding one process that names the path through that entry alone, so a reader that
// covered only open file descriptors fails five of the six. An open descriptor is not enough on
// its own — a running program holds none for its own binary or for the libraries it mapped,
// which is the Chromium case `exe` and `maps` cover — and a thread may sit in a directory the
// process's own cwd does not name.
//
// Each case asks twice: for the entry a process holds something under, and for the held path
// itself, because a `flock` is held on a directory and not on a file in it, so an entry that is
// itself in use counts as used. The negative control is a sibling path no process names, so a
// pass is not a reader answering yes to everything.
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

// The reader leaves its own process out. Listing a root and removing an entry both hold a handle
// under a root, so a reader that counted the trimmer's own handles would have the sweep skip
// everything it was about to delete. The control is another process holding a path the same way,
// which must count: without it a reader that found nothing at all would pass.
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

// A /proc read the kernel refuses names the process it could not read and is carried back, since
// the sweep decides on it: nothing is deleted when the first read is refused. A refused process
// still contributes the paths the reader found. The policy's errno rows are in proc_test.go.
//
// The mode-000 directory refuses only a reader that is not root. A regular file where the fd
// directory belongs refuses every reader.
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
			// The third process has no readable entries and adds neither paths nor refusals.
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

// A regular file where cwd belongs makes readlink fail even for root. Move
// the fixture's clock on each sleep so the exit and timeout do not race a goroutine.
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
			// A second refused link must not add a second refusal for this process.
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

// Read only the process the test starts. Do not reap it until the guard has
// read it: under gVisor a zombie's cwd link can return EACCES rather than ENOENT.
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

// A process's descriptors on a root are one hold of that root however many there are: the set is
// read again as often as once a second while a sweep deletes, and a process holding hundreds of
// descriptors on one root added hundreds of entries to the roots it holds, sorted and compacted
// only after the whole /proc pass. The case gives one process 300 descriptors on bun's install
// cache root and two on the Go build cache's, beside one on an entry under it, and reads the
// process alone, then the whole set. The negative control is descriptors keeping an entry per
// descriptor, as it did at 8a30be78, which held 302.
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

// The age guard reads the newest modification time anywhere in an entry. A directory's own time
// changes only when its entries are added or removed, so a live build writing inside a
// `go-build` tree leaves the tree's own time as old as its creation; a guard that read that time
// would delete the cache the build is writing.
func TestTheAgeGuardReadsTheNewestTimeAnywhereInAnEntry(t *testing.T) {
	t.Parallel()
	old := time.Now().Add(-48 * time.Hour)
	fresh := time.Now().Add(-time.Minute)
	dir := t.TempDir()
	// The guards read a name in a directory the sweep holds open, never a path of their own, so
	// the case opens the tree it built and asks about the names in it (sweepDir, volumetrim.go).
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
	// The directories are aged after the file is written, since writing it set each parent's own
	// time to now.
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

	// A file is its own time.
	file := filepath.Join(dir, "lone")
	writeAged(t, file, fresh)
	if newest, err := newestModTime(held, "lone", nil); err != nil || newest.Sub(fresh).Abs() > time.Second {
		t.Errorf("newestModTime(%s) = %s, %v, want the file's own time %s", file, newest, err, fresh)
	}

	// newerThan stops at the first file newer than the cutoff. The tree below holds a fresh file
	// under the first name the walk reads and a directory the walk may not read under a later
	// one, so a full walk of it fails where the early stop never reaches it. A root reader is
	// refused by nothing, which is the one case this cannot stage (claims_test.go skips the same
	// way).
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

	// Nothing newer than the cutoff is the answer that lets a sweep delete.
	if newer, err := newerThan(held, "go-build2026", time.Now(), nil); err != nil || newer {
		t.Errorf("newerThan(%s, now) = %v, %v, want false: nothing in it was written in this second", tree, newer, err)
	}
}

// writeAged writes an empty file and gives it the time this case wants it to have.
func writeAged(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// The guard walk reads nothing through a child of an entry that became a symbolic link after
// the listing read it as a directory, and the link it is given is the shape the walk this one
// replaced did follow: `scratch -> zz/sh` is relative and stays lexically inside the directory
// it sits in, so os.Root read it and went on to resolve its own elements, and `zz -> /bait` is
// the absolute escape it would have refused, which it never saw, because the open it resolves a
// non-final element with is the one this kernel follows a link under (volumedir.go, where it is
// measured). fs.WalkDir over a Root's FS, which both guards walked with, named every level
// below the entry by a path and so resolved exactly such names: the age of a cache entry could
// be read off a tree of the role's own, and the sweep's budget spent walking one. The same
// shape is driven for the sweep's shards and for the size walk's children
// (TestAShardSwappedForARelativeLinkCrossingAnAbsoluteOneIsSkipped,
// TestTheWalkMeasuresNothingThroughAChildSwappedForARelativeLinkCrossingAnAbsoluteOne).
//
// A link already in place when a directory is listed is read as the link it is and is never
// opened at all — every listing reads the kind with an lstat through the directory's own
// descriptor (dirHandle.ReadDir) — so the only shape that reaches the open is a child swapped
// for one after the listing. The swap is staged from the walk's own visit, which is the one
// moment inside that window: a directory's listing and the open of a child of it are a single
// call of the walk apart (walkEntries, volumeguard.go). The visit is the age guard's own — the
// newest time anywhere in the entry — so what the case reads back is the answer newestModTime
// would have given, and newerThan walks the same way. A refused level is the error the guard
// answers with, and the listing passes the entry over and names it (list, volumetrim.go).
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

	// The bait: a tree outside the entry whose one file was written far more recently than
	// anything in it, so a walk that read it carries a time the entry does not have — and the
	// file is a role's own, which the age of a cache is no reason for this trimmer to read.
	bait := t.TempDir()
	baitFile := filepath.Join(bait, "sh", "TOKEN")
	mkdirFixture(t, filepath.Dir(baitFile))
	writeAged(t, baitFile, fresh)

	// The entry as the listing reads it: a `go-build` tree of a cache root, every time in it
	// old, with a directory the swap will take the place of and the absolute link that swap
	// crosses standing beside it.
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

	// What the case rests on, read before the walk runs: the bait is there to be read and is
	// newer than everything the entry holds, so a walk that reached it answers with its time
	// rather than with the entry's.
	switch info, err := os.Lstat(baitFile); {
	case err != nil:
		t.Fatalf("the bait %s: %v — the case would read a behaviour nothing staged", baitFile, err)
	case !info.ModTime().After(old):
		t.Fatalf("the bait %s reads %s old, want it newer than the %s of the entry: the case could not tell a walk that read it from one that did not", baitFile, info.ModTime(), old)
	}

	// The swap is made from the visit of `aa`, which the walk reads before `scratch` — the
	// names come back in the order they sort — and so after the listing of the entry that
	// recorded `scratch` as the directory it then was.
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
	// The error names the swapped child from the entry, by the entry's name and its own
	// (walkEntries), as the deleter names what it failed on.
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

// The guards' walk holds a batch of one level's names at a time and not the whole level: a role
// may make a cache entry holding a directory of any number of names, and the walk runs in PID 1
// on every sweep, once in the listing and again before the delete (walkEntries). The case walks
// an entry whose one directory holds twenty thousand names of two hundred bytes, and reads the
// live heap after a collection at every two thousandth name the walk visits: it may rise by no
// more than a megabyte over the heap before the walk. The negative control is the level read
// whole, as fs.ReadDir read it at b7085e21, which held every name's entry and lstat for as long
// as the level was being visited.
func TestTheGuardWalkHoldsABatchOfALevelsNamesAndNotAllOfThem(t *testing.T) {
	// Not parallel: it measures the whole process's heap, which parallel tests allocate on.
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

// The guards' walk asks the sweep's stop between the batches of one directory's names, not only
// before it opens a directory: the age read and the re-read before a delete honour the sweep's
// budget, its settings and the container's stop (the round-23 decision, dispatch://INFRA-2009),
// and a role may put any number of names in one directory of an entry, which a walk asking only
// per directory reads to its end once it has opened it. At this code's own measure of 8,400 to
// 9,700 names a second (volumetrim.go), three million names in one directory is past the
// sweep's five-minute budget. The case walks a directory of two thousand names whose stop is
// asked for once the first name has been visited: the walk ends within the batch it is reading,
// with the stop's own error. The negative control is the walk at dd846980, which asks only before
// it opens the directory: it visited every name and answered no error.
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

// The kind guard reads every entry with lstat and follows no symbolic link, so what the trimmer
// deletes is what it looked at: a regular file where a cache directory belongs — what an
// interrupted `flock` leaves — is passed over and reported, and so is a link into a workspace,
// which a guard that followed links would call a directory and delete through. Each refusal
// carries the reason, since a cache root filling with such entries is why a pod stays over its
// mark.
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
	// The guard reads a name in a directory the sweep holds open (sweepDir, volumetrim.go), so
	// the case asks it about the names of the tree it built.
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
	// The link was read and not followed: what it points at is still there, and the guard called
	// it a link although its target is a directory.
	if _, err := os.Stat(workspace); err != nil {
		t.Errorf("the workspace the link points into: %v", err)
	}
	// An entry that is not there at all is the caller's error to carry, not a reason.
	if ok, why, err := entryKindOK(held, "absent", ImmediateChildren); err == nil || ok || why != "" {
		t.Errorf("entryKindOK over an absent entry = %t, %q, %v, want the read's own error", ok, why, err)
	}
}

// guardTree is the layout the pod case builds and the paths its processes use, one path per
// /proc entry, with one more no process touches.
type guardTree struct {
	Self   string // the test binary, which the namespace child re-enters for its processes
	Copy   string // that binary copied into the tree: the one process's exe and mapping
	Open   string // the file one process holds open
	Mapped string // the file one process maps and holds no descriptor on
	Cwd    string // the directory one process and its threads work in
	Root   string // the directory one process chroots into
	Unused string // the negative control: a path of the tree no process of it uses
	Ready  string // where each process writes its marker once it is holding what it holds
}

// volumeGuardProcess is one process of that tree: what it does before it reports itself ready.
type volumeGuardProcess struct {
	Kind   string
	Open   string
	Mapped string
	Cwd    string
	Root   string
	Marker string
}

// guardHold is how long a process of the tree stays alive unasked. The case kills the namespace
// child, and the kernel ends its PID namespace with it, so the hold matters only to a run that
// died without its cleanup: it is a bound on what such a run leaks, never a wait the case takes.
const guardHold = 5 * time.Minute

// guardHeldFile is the file the opener holds open for as long as it runs. It is a package
// variable because a local one is unreachable while the process sleeps, and a finaliser closing
// it would take the descriptor this case is about out of /proc.
var guardHeldFile *os.File

// A pod's processes are visible to the trimmer through every /proc entry it reads. The case
// clones a child with roleNamespaceAttr's own flags and uid mapping — the user, mount, PID and
// IPC namespaces every role generation runs in — and that child starts four processes inside
// them: one holding a file open from a working directory of the tree, one that is the test
// binary copied into the tree and executed from there, one that maps a file of the tree and
// closes the descriptor it mapped it through, and one that chroots into a directory of the
// tree. The test then reads its own container's /proc, which is what the trimmer reads, and
// must find each of their paths: a role's agent runs in exactly those namespaces, and a guard
// that could not see into them would delete the browser a sibling role is running.
//
// The mapper is what holds `maps` apart from `exe`. The copied binary is named by both, so a
// reader that read no `maps` at all would still find it through `exe`; the mapped file is named
// by `maps` and by nothing else, since its process is the test binary where it already is, works
// in `/` and holds no descriptor on it. That is a library a running program loaded, which is
// half of the Chromium case (readUsedPaths).
//
// The negative control is a path of the same tree no process uses: a reader that answered yes to
// everything would pass every case above and fail this one.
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
	if err := child.Start(); err != nil {
		t.Fatalf("the child in the role's namespaces: %v", err)
	}
	ended := make(chan error, 1)
	go func() { ended <- child.Wait() }()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		<-ended
	})

	// Each process reports itself ready by a marker of its own; the chrooted one writes its
	// marker inside the root it took, which is that same directory from here.
	markers := []string{filepath.Join(tree.Ready, "opener"), filepath.Join(tree.Ready, "runner"), filepath.Join(tree.Ready, "mapper"), filepath.Join(tree.Root, "chrooted")}
	deadline := time.Now().Add(beforeDeadline(t))
	for ready := false; !ready; {
		ready = true
		for _, marker := range markers {
			if _, err := os.Stat(marker); err != nil {
				ready = false
			}
		}
		if ready {
			break
		}
		select {
		case err := <-ended:
			t.Fatalf("the child in the role's namespaces ended before its processes were ready: %v\n%s", err, output.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the four processes were not ready under the test's hang guard\n%s", output.String())
		}
		time.Sleep(testwait.Poll)
	}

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
	// The thread entry is a source of its own in this pod and not a fiction of the fixtures
	// above: a task/<tid>/cwd link of this container's /proc names the directory the opener works
	// in. Go's threads share one working directory, so no process here can hold a thread cwd its
	// own cwd does not name; what this holds is that the entry exists and the kernel answers it.
	if !threadCwdNames(t, tree.Cwd) {
		t.Errorf("no task/<tid>/cwd of this container's /proc names %s, so the reader's thread entry read nothing here", tree.Cwd)
	}
	if used.Covers(tree.Unused) {
		t.Errorf("Covers(%s) = true, want nothing: no process of the tree uses it, and a reader that answers yes to everything guards nothing", tree.Unused)
	}
}

// threadCwdNames is whether any thread of any process of this container has cwd as its working
// directory, read straight from /proc rather than through the guard.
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

// TestVolumeGuardNamespaceHelper is the child the case clones into a role's namespaces: it
// starts the four processes the case looks for and then waits to be killed with its namespace.
func TestVolumeGuardNamespaceHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
	encoded := os.Getenv(volumeGuardNamespaceEnv)
	if encoded == "" {
		return
	}
	var tree guardTree
	if err := json.Unmarshal([]byte(encoded), &tree); err != nil {
		fmt.Fprintln(os.Stderr, "volume-guard namespace child:", err)
		os.Exit(2)
	}
	for _, process := range []volumeGuardProcess{
		{Kind: "opener", Open: tree.Open, Cwd: tree.Cwd, Marker: filepath.Join(tree.Ready, "opener")},
		{Kind: "runner", Marker: filepath.Join(tree.Ready, "runner")},
		{Kind: "mapper", Mapped: tree.Mapped, Marker: filepath.Join(tree.Ready, "mapper")},
		// The marker is written after the chroot, so its path is the one the process sees: the
		// root it took is the case's directory from outside.
		{Kind: "chrooter", Root: tree.Root, Marker: "/chrooted"},
	} {
		plan, err := json.Marshal(process)
		if err != nil {
			fmt.Fprintln(os.Stderr, "volume-guard namespace child:", err)
			os.Exit(2)
		}
		// The runner is the binary copied into the tree, so its exe and its mappings name a path
		// of the tree; the other three are the test binary where it already is.
		argv0 := tree.Self
		if process.Kind == "runner" {
			argv0 = tree.Copy
		}
		started := exec.Command(argv0, reentry(t, "TestVolumeGuardProcessHelper")...)
		started.Dir = "/"
		started.Env = append(os.Environ(), volumeGuardProcessEnv+"="+string(plan))
		started.Stdout, started.Stderr = os.Stdout, os.Stderr
		if err := started.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "volume-guard namespace child:", process.Kind, err)
			os.Exit(2)
		}
	}
	time.Sleep(guardHold)
	exitHelper(t)
}

// TestVolumeGuardProcessHelper is one process inside those namespaces: it takes hold of the one
// thing its kind is for, reports itself ready and waits.
func TestVolumeGuardProcessHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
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
		// Being this process is the whole of it: this binary is the copy under the tree, so the
		// kernel's exe link and its file mappings name a path of the tree, and it holds no
		// descriptor on that path at all — the Chromium case.
	case "mapper":
		// A file of the tree mapped and its descriptor closed, as a program holds a library it
		// loaded: the mapping outlives the descriptor, so `maps` names the file and no other
		// entry of this process does. The mapping is never unmapped, and unix.Mmap keeps the
		// slice it answers reachable until it is, so nothing here need hold it.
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
		// The namespaces are the role's, and this process is root in their user namespace, which
		// is what lets it chroot at all.
		if err := unix.Chroot(plan.Root); err != nil {
			fail(err)
		}
	default:
		fail(fmt.Errorf("no kind named %q", plan.Kind))
	}
	if err := os.WriteFile(plan.Marker, nil, 0o644); err != nil {
		fail(err)
	}
	time.Sleep(guardHold)
	exitHelper(t)
}

// A process whose working directory is a reclaimable root is not a hold on the root: the spec
// skips a root a live `flock` holds, which it sees as an open handle on the root, and a shell
// standing in a root holds no handle on it. A role's bash keeps one shell for its whole session,
// so a `cd "$TMPDIR"` leaves it standing in /legion/scratch/tmp, the Go build trees' root, until
// it moves; a trimmer that read that as a hold would sweep no Go build tree of the pod for as
// long as one shell of any role stood there. The process stands there through its own working
// directory and through a thread's, and the entries under the root are deleted. The negative
// control is the trimmer that took any path a process names on the root for a hold, as the
// trimmer at eaf96c43 does: it skipped the root whole, said so, and deleted nothing under it.
// Measured at eaf96c43 in an issue pod with a real `sleep` started in the root and the
// container's own /proc: the go-build tree under it stayed, and the line said the root "is held
// open by a process of the pod and is skipped whole".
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
