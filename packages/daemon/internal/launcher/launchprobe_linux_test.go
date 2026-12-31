//go:build linux

package launcher

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/launchreport"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

// reportProbeEnv names the directory where a launch probe writes what it was handed. The launcher
// starts the probe as a stand-in for role-init or for the worker shim.
const reportProbeEnv = "LEGION_LAUNCHER_TEST_REPORT_PROBE"

func init() { mainHelpers[reportProbeEnv] = reportProbeMain }

// probeFD is one descriptor a probe held at entry.
type probeFD struct {
	FD      int
	Socket  bool
	Inode   uint64
	Type    int
	CloseOn bool
}

// reportProbe is what a probe was handed: its arguments, the reserved names of its environment, the
// descriptors past stdio, and, as a worker shim with a report endpoint, the slot it sent.
type reportProbe struct {
	Args     []string
	PID      int
	Reserved []string
	Sentinel string
	FDs      []probeFD
	Slot     int
	SendErr  string
}

func (p reportProbe) flag(name string) (string, bool) {
	for _, arg := range p.Args {
		if arg == "--" {
			break
		}
		if value, ok := strings.CutPrefix(arg, "--"+name+"="); ok {
			return value, true
		}
	}
	return "", false
}

func (p reportProbe) vector() []string {
	at := slices.Index(p.Args, "--")
	if at < 0 {
		return nil
	}
	return p.Args[at+1:]
}

func (p reportProbe) sockets() []probeFD {
	var sockets []probeFD
	for _, fd := range p.FDs {
		if fd.Socket {
			sockets = append(sockets, fd)
		}
	}
	return sockets
}

func describeFDs() []probeFD {
	entries, _ := os.ReadDir("/proc/self/fd")
	var fds []probeFD
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil || fd < 3 {
			continue
		}
		var stat unix.Stat_t
		if unix.Fstat(fd, &stat) != nil {
			continue
		}
		described := probeFD{FD: fd, Inode: stat.Ino, Socket: stat.Mode&unix.S_IFMT == unix.S_IFSOCK}
		if described.Socket {
			described.Type, _ = unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
		}
		flags, _ := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		described.CloseOn = flags&unix.FD_CLOEXEC != 0
		fds = append(fds, described)
	}
	return fds
}

func reportProbeMain() {
	probe := reportProbe{Args: os.Args[1:], PID: os.Getpid(), FDs: describeFDs(), Sentinel: os.Getenv(probeSentinelEnv)}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if slices.Contains(shimwire.ReservedLaunchNames, name) {
			probe.Reserved = append(probe.Reserved, name)
		}
	}
	var slot *exec.Cmd
	if fdText, ok := probe.flag(shimwire.LaunchReportFlag); ok && len(probe.Args) > 0 && probe.Args[0] == shimArgument {
		fd, _ := strconv.Atoi(fdText)
		endpoint, err := launchreport.WireSlot(fd)
		if err == nil {
			slot = exec.Command("/bin/sleep", "300")
			if err = slot.Start(); err == nil {
				probe.Slot = slot.Process.Pid
				err = launchreport.SendSlot(endpoint, slot.Process.Pid)
			}
			_ = endpoint.Close()
		}
		if err != nil {
			probe.SendErr = err.Error()
		}
	}
	raw, _ := json.Marshal(probe)
	dir := os.Getenv(reportProbeEnv)
	name := filepath.Join(dir, fmt.Sprintf("probe-%d.json", probe.PID))
	if err := os.WriteFile(name+".tmp", raw, 0o600); err == nil {
		_ = os.Rename(name+".tmp", name)
	}
	if slot != nil && slot.Process != nil {
		_ = slot.Wait()
	}
	for {
		time.Sleep(time.Hour)
	}
}

const probeSentinelEnv = "LEGION_LAUNCHER_TEST_PROBE_SENTINEL"

// readProbes waits for want probe records in dir and returns them.
func readProbes(t *testing.T, dir string, want int) []reportProbe {
	t.Helper()
	var probes []reportProbe
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		probes = probes[:0]
		entries, _ := filepath.Glob(filepath.Join(dir, "probe-*.json"))
		for _, name := range entries {
			raw, err := os.ReadFile(name)
			if err != nil {
				return false
			}
			var probe reportProbe
			if json.Unmarshal(raw, &probe) != nil {
				return false
			}
			probes = append(probes, probe)
		}
		return len(probes) >= want
	}) {
		t.Fatalf("the probes in %s = %d, want %d", dir, len(probes), want)
	}
	return probes
}

// socketInode is the inode of an open socket.
func socketInode(t *testing.T, file *os.File) uint64 {
	t.Helper()
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		t.Fatal(err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFSOCK {
		t.Fatalf("%s is no socket", file.Name())
	}
	return stat.Ino
}

// heldInodes are the inodes of every descriptor this process holds.
func heldInodes() []uint64 {
	var inodes []uint64
	for _, fd := range describeFDs() {
		inodes = append(inodes, fd.Inode)
	}
	return inodes
}

// probeEntry writes an executable stand-in for the agent entry and its outer wrapper.
func probeEntry(t *testing.T) (entry, outer string) {
	t.Helper()
	dir := t.TempDir()
	entry, outer = filepath.Join(dir, "omp"), filepath.Join(dir, "omp-outer")
	for _, name := range []string{entry, outer} {
		if err := os.WriteFile(name, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return entry, outer
}

// shellStart is the worker shim's shell start shape with setup words and an optional plugin step.
func shellStart(plugins bool, setup []string, agent []string) []string {
	script := "set -eu\n"
	if plugins {
		script += "(\n  mkdir -p -- \"$HOME/.plugins\"\n) 1>&2\n"
	}
	argv := []string{"/bin/sh", "-c", shimwire.AgentStartScript(script), shimwire.AgentStartName, strconv.Itoa(len(setup))}
	return slices.Concat(argv, setup, agent)
}
