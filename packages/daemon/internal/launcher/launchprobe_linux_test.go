//go:build linux

package launcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/sjawhar/legion/daemon/internal/launchreport"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

// reportProbeEnv names the directory where a launch probe writes what it was handed. The launcher
// starts the probe as a stand-in for role-init or for the worker shim.
const reportProbeEnv = "LEGION_LAUNCHER_TEST_REPORT_PROBE"

func init() {
	mainHelpers[reportProbeEnv] = reportProbeMain
	mainHelpers[accessSubjectEnv] = accessSubjectMain
}

// What a case asks of a worker shim probe beyond recording what it was handed.
const (
	// probeIgnoreTermEnv makes the probe and what it starts ignore SIGTERM.
	probeIgnoreTermEnv = "LEGION_LAUNCHER_TEST_PROBE_IGNORE_TERM"
	// probeDescendantEnv makes the probe start one more process: "detach" starts it in a POSIX session
	// of its own, and a number starts it in that process group.
	probeDescendantEnv = "LEGION_LAUNCHER_TEST_PROBE_DESCENDANT"
	// probeExitEnv makes the probe exit 0 once it has written its record: at once for "1", and
	// otherwise once the file its value names exists.
	probeExitEnv = "LEGION_LAUNCHER_TEST_PROBE_EXIT"
	// probeSubjectEnv makes the probe non-dumpable, start a non-dumpable subject beside it in its own
	// namespaces and answer the case's asks to read another process's memory.
	probeSubjectEnv = "LEGION_LAUNCHER_TEST_PROBE_SUBJECT"
	// accessSubjectEnv names the directory where a non-dumpable subject marks itself ready.
	accessSubjectEnv = "LEGION_LAUNCHER_TEST_ACCESS_SUBJECT"
)

// probeFD is one descriptor a probe held at entry.
type probeFD struct {
	FD      int
	Socket  bool
	Inode   uint64
	Type    int
	CloseOn bool
}

// reportProbe is what a probe was handed: its arguments, the reserved names of its environment, the
// descriptors past stdio, and, as a worker shim with a report endpoint, the slot it sent. As a worker
// shim it also records what the real worker-shim flags and launch binding made of its command line.
type reportProbe struct {
	Args     []string
	PID      int
	Reserved []string
	Sentinel string
	FDs      []probeFD
	Slot     int
	SendErr  string
	Bound    probeBound
	ShimErr  string

	Group, Session int
	UserNS         uint64
	Descendant     int
	DescendantErr  string
	Subject        int
	SubjectErr     string
}

// probeBound is what the worker shim's own parser and launch binding took from a probe's command
// line: whether it binds a report endpoint, the launch inputs it bound and the wrapped command.
type probeBound struct {
	Parsed, Reporting              bool
	Entry, Exec, Selector, Session string
	Generation                     uint64
	Vector                         []string
}

// boundLaunches keeps each launch a probe bound reachable, so that no finalizer closes its descriptor
// number after the probe closed the duplicate itself.
var boundLaunches []*shim.Launch

// parseShimLine runs a worker-shim command line through shim.RegisterFlags and BindLaunch, as the
// legion CLI does. The binding takes a close-on-exec duplicate of the report descriptor, which a
// later --launch-report-fd names, so that the probe keeps its own descriptor for the slot it sends.
// The duplicate is closed again before the probe sends anything.
func parseShimLine(args []string) (probeBound, string) {
	flags := pflag.NewFlagSet(shimArgument, pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	given := shim.RegisterFlags(flags)
	line, dup := slices.Clone(args), -1
	if fdText, ok := (reportProbe{Args: args}).flag(shimwire.LaunchReportFlag); ok {
		fd, err := strconv.Atoi(fdText)
		if err != nil {
			return probeBound{}, fmt.Sprintf("--%s %q is no descriptor", shimwire.LaunchReportFlag, fdText)
		}
		if dup, err = unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 3); err != nil {
			return probeBound{}, fmt.Sprintf("duplicate the report descriptor %d: %v", fd, err)
		}
		at := slices.Index(line, "--")
		if at < 0 {
			at = len(line)
		}
		line = slices.Insert(line, at, launchReportFlag(dup))
	}
	if err := flags.Parse(line); err != nil {
		if dup >= 0 {
			_ = unix.Close(dup)
		}
		return probeBound{}, "parse: " + err.Error()
	}
	bound := probeBound{Parsed: true, Vector: flags.Args()}
	launch, err := given.BindLaunch(shim.Visited(flags))
	if err != nil {
		return bound, "bind: " + err.Error()
	}
	if launch != nil {
		boundLaunches = append(boundLaunches, launch)
		_ = unix.Close(dup)
		bound.Reporting = true
		bound.Entry, bound.Exec, bound.Selector, bound.Session = launch.Entry, launch.Exec, launch.Selector, launch.Session
		bound.Generation = launch.Generation
	}
	return bound, ""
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
	if len(probe.Args) > 0 && probe.Args[0] == shimArgument {
		probe.Bound, probe.ShimErr = parseShimLine(probe.Args[1:])
	}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if slices.Contains(shimwire.ReservedLaunchNames, name) {
			probe.Reserved = append(probe.Reserved, name)
		}
	}
	if os.Getenv(probeIgnoreTermEnv) != "" {
		signal.Ignore(syscall.SIGTERM)
	} else {
		takeDefaultTerm()
	}
	probe.Group, _ = unix.Getpgid(0)
	probe.Session, _ = unix.Getsid(0)
	probe.UserNS = nsInode("/proc/self/ns/user")
	dir := os.Getenv(reportProbeEnv)
	subject := os.Getenv(probeSubjectEnv) != ""
	if subject {
		if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
			probe.SubjectErr = err.Error()
		} else {
			probe.Subject, probe.SubjectErr = startAccessSubject(dir)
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
	if how := os.Getenv(probeDescendantEnv); how != "" {
		probe.Descendant, probe.DescendantErr = startDescendant(how)
	}
	raw, _ := json.Marshal(probe)
	name := filepath.Join(dir, fmt.Sprintf("probe-%d.json", probe.PID))
	if err := os.WriteFile(name+".tmp", raw, 0o600); err == nil {
		_ = os.Rename(name+".tmp", name)
	}
	if gate := os.Getenv(probeExitEnv); gate != "" {
		waitForGate(gate)
		os.Exit(0)
	}
	if subject {
		go answerAccess(dir, probe.PID)
	}
	if slot != nil && slot.Process != nil {
		_ = slot.Wait()
	}
	for {
		time.Sleep(time.Hour)
	}
}

// takeDefaultTerm gives a stand-in SIGTERM's default back. A stand-in runs in place of a shim or an
// agent, which SIGTERM ends; under Bazel it is this test binary, whose rules_go main catches SIGTERM
// whenever TEST_TIMEOUT is set, and the launcher passes TEST_TIMEOUT on to what it starts.
func takeDefaultTerm() { signal.Reset(syscall.SIGTERM) }

// waitForGate returns at once for "1", and otherwise once the file that gate names exists.
func waitForGate(gate string) {
	for gate != "1" {
		if _, err := os.Stat(gate); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// startDescendant starts a process that ignores SIGTERM, either in a POSIX session of its own or in the
// process group how names.
func startDescendant(how string) (int, string) {
	cmd := exec.Command("/bin/sh", "-c", `trap "" TERM; exec /bin/sleep 600`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if how != "detach" {
		group, err := strconv.Atoi(how)
		if err != nil {
			return 0, err.Error()
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: group}
	}
	if err := cmd.Start(); err != nil {
		return 0, err.Error()
	}
	go func() { _ = cmd.Wait() }()
	return cmd.Process.Pid, ""
}

// startAccessSubject starts a non-dumpable subject in the probe's own namespaces and waits until it is.
func startAccessSubject(dir string) (int, string) {
	self, err := os.Executable()
	if err != nil {
		return 0, err.Error()
	}
	cmd := exec.Command(self)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, reportProbeEnv+"=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, accessSubjectEnv+"="+dir)
	if err := cmd.Start(); err != nil {
		return 0, err.Error()
	}
	go func() { _ = cmd.Wait() }()
	ready := filepath.Join(dir, fmt.Sprintf("subject-%d", cmd.Process.Pid))
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			return cmd.Process.Pid, ""
		}
	}
	return cmd.Process.Pid, "the subject did not mark itself ready"
}

func accessSubjectMain() {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		os.Exit(3)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv(accessSubjectEnv), fmt.Sprintf("subject-%d", os.Getpid())), nil, 0o600); err != nil {
		os.Exit(4)
	}
	for {
		time.Sleep(time.Hour)
	}
}

// answerAccess answers each ask the case writes to dir for this probe with the result of reading the
// asked process's memory.
func answerAccess(dir string, self int) {
	ask := filepath.Join(dir, fmt.Sprintf("ask-%d", self))
	for ; ; time.Sleep(10 * time.Millisecond) {
		raw, err := os.ReadFile(ask)
		if err != nil {
			continue
		}
		_ = os.Remove(ask)
		target, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			continue
		}
		answer := filepath.Join(dir, fmt.Sprintf("answer-%d-%d", self, target))
		if os.WriteFile(answer+".tmp", []byte(memoryAccess(target)), 0o600) == nil {
			_ = os.Rename(answer+".tmp", answer)
		}
	}
}

// memoryAccess reads one byte at address 0 of pid. The kernel checks ptrace access before it reads, so
// EPERM is a refusal and EFAULT is access to a page that is not there.
func memoryAccess(pid int) string {
	local := make([]byte, 1)
	_, err := unix.ProcessVMReadv(pid, []unix.Iovec{{Base: &local[0], Len: 1}}, []unix.RemoteIovec{{Base: 0, Len: 1}}, 0)
	switch {
	case errors.Is(err, unix.EFAULT):
		return "permitted"
	case errors.Is(err, unix.EPERM):
		return "denied"
	case err == nil:
		return "read"
	default:
		return err.Error()
	}
}

func nsInode(path string) uint64 {
	var stat unix.Stat_t
	if unix.Stat(path, &stat) != nil {
		return 0
	}
	return stat.Ino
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
