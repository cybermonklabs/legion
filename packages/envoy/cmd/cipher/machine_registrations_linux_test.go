// packages/envoy/cmd/cipher/machine_registrations_linux_test.go
//go:build linux

// Use commands that each find the machine cache empty at once, run as the built binary in a rig
// of their own (chainRig) against chainBroker, as chain_test.go does. The test meets them at the
// cache's lock, which it holds until each of them holds the lock file open; it reads that from
// /proc/<pid>/fd, which only Linux has.
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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
	type process struct {
		cmd         *exec.Cmd
		out, errOut strings.Builder
		ended       chan struct{}
		err         error
	}
	started := make([]*process, processes)
	for i := range started {
		p := &process{cmd: r.command(useArgs...), ended: make(chan struct{})}
		p.cmd.Stdout, p.cmd.Stderr = &p.out, &p.errOut
		if err := p.cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { p.err = p.cmd.Wait(); close(p.ended) }()
		t.Cleanup(func() { _ = p.cmd.Process.Kill(); <-p.ended })
		started[i] = p
	}
	testwait.Until(t, fmt.Sprintf("all %d use commands to hold the machine cache's lock file open before the test releases the lock (the count that held it)", processes), func() (int, bool) {
		holding := 0
		for _, p := range started {
			select {
			case <-p.ended:
				t.Fatalf("a use command ended before it was seen holding the machine cache's lock file, so not all %d held it before the release: %v: stdout %q, stderr %q", processes, p.err, p.out.String(), p.errOut.String())
			default:
			}
			if holdsOpen(t, p.cmd.Process.Pid, lock) {
				holding++
			}
		}
		return holding, holding == processes
	})
	release()

	for _, p := range started {
		testwait.Receive(t, "a use command to end once the test released the machine cache's lock", p.ended)
		if p.err != nil || strings.TrimSpace(p.out.String()) != fmt.Sprint(len(chainValue)) {
			t.Errorf("a use command: %v: stdout %q, stderr %q", p.err, p.out.String(), p.errOut.String())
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

// holdsOpen reports whether process pid holds file open: whether a descriptor in /proc/<pid>/fd,
// which os.Stat follows to the file it names, is that file. A descriptor closed between the read
// of the directory and its stat is passed over, and a process already reaped holds nothing.
func holdsOpen(t *testing.T, pid int, file os.FileInfo) bool {
	t.Helper()
	dir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	fds, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatalf("read the descriptors of process %d: %v", pid, err)
	}
	for _, fd := range fds {
		info, err := os.Stat(filepath.Join(dir, fd.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("stat descriptor %s of process %d: %v", fd.Name(), pid, err)
		}
		if os.SameFile(info, file) {
			return true
		}
	}
	return false
}
