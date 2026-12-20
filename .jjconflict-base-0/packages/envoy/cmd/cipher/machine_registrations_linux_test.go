// packages/envoy/cmd/cipher/machine_registrations_linux_test.go
//go:build linux && (amd64 || arm64)

// Use commands that each find the machine cache empty at once, run as the built binary in a rig
// of their own (chainRig) against chainBroker, as chain_test.go does. The test meets them at the
// cache's lock, which it holds until each of them holds the lock file open; it reads that from
// /proc/<pid>/fd, which only Linux has, once /proc/<pid>/stat names the process by the built
// binary, and reads the stat file again where the descriptors refuse the test. The build
// constraint is that of readProcStat (secret_prompt_linux.go), which makes that second read.
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMachineRegistrationsAtOnceKeepOneSession: processes that each find the machine cache empty
// at once register one session between them, and every one signs with it: the cache's key.pem is
// always the key its enrollment was registered for.
func TestMachineRegistrationsAtOnceKeepOneSession(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	r := newChainRig(t, binary, broker)
	r.withMetadata()
	// The processes run side by side, each on one P: one left to size GOMAXPROCS to the host starts
	// a thread for each P its collector's idle mark workers take, about 80 on a 288-CPU host.
	r.env["GOMAXPROCS"] = "1"

	// The test holds the cache's exclusive lock, which a registration takes before it reads the
	// cache again (registerMachine), until every process holds the lock file open. A process
	// opens it only after it found the cache empty (readMachineCache takes no lock while key.pem
	// is absent), and then waits at its flock, so all of them found the cache empty before any
	// registered: with nothing between them, each would register a session of its own.
	if err := ensureMachineCacheDir(r.machineCache()); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockMachineCache(r.machineCache(), true, true)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(unlock)
	t.Cleanup(release)
	lock, err := os.Stat(filepath.Join(r.machineCache(), machineCacheLock))
	if err != nil {
		t.Fatal(err)
	}

	const processes = 4
	started := make([]*call, processes)
	for i := range started {
		started[i] = startCall(t, r.command(useArgs...))
	}
	// held is whether each process has been seen holding the lock file, read from /proc/<pid>/fd
	// once its comm is the built binary's: one that has holds it until the release, waiting at its
	// blocking flock, so holdsOpen does not read it again. comm is the binary's file name, which
	// fits in the 15 bytes of a name the kernel keeps as a process's comm.
	held := make([]bool, processes)
	comm := filepath.Base(binary)
	testwait.Until(t, fmt.Sprintf("all %d use commands to hold the machine cache's lock file open before the test releases the lock (the count that held it)", processes), func() (int, bool) {
		holding := 0
		for i, c := range started {
			if c.ended() {
				t.Fatalf("a use command ended before it was seen holding the machine cache's lock file, so not all %d held it before the release: %v: stdout %q, stderr %q", processes, c.err, c.stdout.String(), c.stderr.String())
			}
			if !held[i] {
				held[i] = holdsOpen(t, c, comm, lock, processes)
			}
			if held[i] {
				holding++
			}
		}
		return holding, holding == processes
	})
	release()

	for _, c := range started {
		testwait.Receive(t, "a use command to end once the test released the machine cache's lock", c.exited)
		if c.err != nil || strings.TrimSpace(c.stdout.String()) != fmt.Sprint(len(chainValue)) {
			t.Errorf("a use command: %v: stdout %q, stderr %q", c.err, c.stdout.String(), c.stderr.String())
		}
	}
	if n, e := len(machineExchanges(broker)), broker.enrolled(); n != 1 || e != 1 {
		t.Fatalf("the broker saw %d machine exchanges and %d enrollments; want one of each", n, e)
	}
	key, err := os.ReadFile(filepath.Join(r.machineCache(), "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	id, err := readTrimmed(filepath.Join(r.machineCache(), "enrollment"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := pemThumbprint(t, key), broker.thumbprintOf(id); got != want {
		t.Fatalf("the cache pairs a key of thumbprint %s with %s, which was registered for %s", got, id, want)
	}
}

// holdsOpen reports whether the use command c, one of processes the test started, holds file
// open: whether a descriptor in /proc/<pid>/fd, which os.Stat follows to the file it names, is
// that file. It reads the descriptors only once c's comm, field 2 of /proc/<pid>/stat, which every
// process may read, is comm. Before then c has not finished its exec: begin_new_exec (fs/exec.c)
// makes the process dumpable before it sets its comm, and until then the process keeps the
// dumpable setting of the test process that started it, under which its /proc/<pid>/fd can be
// root's and refuse the test. A stat file gone, or one whose task is gone (ESRCH), answers not
// yet too, and the poll then names the ended call; any other error of that read fails the test.
//
// A descriptor closed between the read of the directory and its stat is passed over, and a
// process already reaped holds nothing. Any other refusal of the directory or of a descriptor is
// checked against one read of c's /proc/<pid>/stat (readProcStat): a child reaped (the file or
// its task gone), or exiting (state Z or X, or PF_EXITING in its flags, which do_exit sets before
// exit_mm drops the mm the directory's owner comes from), ended before it was seen holding the
// file, and the test fails as the poll does on an ended call once it has the call's output. A
// live child's refusal fails the test as it is, and so does any other error of the stat read.
func holdsOpen(t *testing.T, c *call, comm string, file os.FileInfo, processes int) bool {
	t.Helper()
	pid := c.cmd.Process.Pid
	got, _, err := procCommAndParent(pid)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return false
	}
	if err != nil {
		t.Fatalf("read the comm of process %d: %v", pid, err)
	}
	if got != comm {
		return false
	}
	// failIfEnded fails the test as the poll does on an ended call when c, whose descriptors
	// refused the test with refusal, has ended or begun to, and returns while c is live.
	failIfEnded := func(refusal error) {
		t.Helper()
		stat, err := readProcStat(pid)
		reaped := errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
		if err != nil && !reaped {
			t.Fatalf("read the state of process %d, whose descriptors refused the test (%v): %v", pid, refusal, err)
		}
		if reaped || stat.state == 'Z' || stat.state == 'X' || stat.flags&pfExiting != 0 {
			testwait.Receive(t, "a use command to end that was ending when its descriptors refused the test", c.exited)
			t.Fatalf("a use command ended before it was seen holding the machine cache's lock file, so not all %d held it before the release: %v: stdout %q, stderr %q", processes, c.err, c.stdout.String(), c.stderr.String())
		}
	}
	dir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	fds, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		failIfEnded(err)
		t.Fatalf("read the descriptors of process %d: %v", pid, err)
	}
	for _, fd := range fds {
		info, err := os.Stat(filepath.Join(dir, fd.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			failIfEnded(err)
			t.Fatalf("stat descriptor %s of process %d: %v", fd.Name(), pid, err)
		}
		if os.SameFile(info, file) {
			return true
		}
	}
	return false
}
