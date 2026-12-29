//go:build linux

package helper

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const maxAncestryHops = 64

type Peer struct {
	pidfd int
}

func PeerOf(conn *net.UnixConn) (*Peer, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	var pidfd int
	var gerr error
	if err := raw.Control(func(fd uintptr) {
		pidfd, gerr = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	}); err != nil {
		return nil, err
	}
	if gerr != nil {
		return nil, fmt.Errorf("SO_PEERPIDFD: %w", gerr)
	}
	return &Peer{pidfd: pidfd}, nil
}

func PinPID(pid int) (*Peer, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return nil, fmt.Errorf("pidfd_open(%d): %w", pid, err)
	}
	return &Peer{pidfd: fd}, nil
}

var errPeerGone = errors.New("the peer no longer matches the identified pid")

// launcherComm is the kernel comm of a session launcher, an `omp` process: the one root a
// register may name (OpenAncestor), and the one the client looks for above itself.
const launcherComm = "omp"

func OpenAncestor(peer *Peer, root int) (*Peer, error) {
	return openAncestor(peer, root, procParent, processUID, procComm)
}

func openAncestor(peer *Peer, root int, parent func(int) (int, error), owner func(int) (uint32, error), comm func(int) (string, error)) (*Peer, error) {
	pid := peer.PID()
	if pid == 0 {
		return nil, errPeerGone
	}
	switch {
	case root <= 1:
		return nil, fmt.Errorf("pid %d is no session root: a session's root is a process of this login, never init or the kernel", root)
	case root == pid:
		return nil, fmt.Errorf("pid %d is the calling process itself, not the launcher above it", root)
	}
	opened, err := PinPID(root)
	if err != nil {
		return nil, err
	}
	if err := checkAncestor(pid, root, parent, owner, comm); err != nil {
		opened.Close()
		return nil, err
	}
	if opened.PID() != root {
		opened.Close()
		return nil, fmt.Errorf("pid %d was replaced while this register was being answered", root)
	}
	if peer.PID() != pid {
		opened.Close()
		return nil, errPeerGone
	}
	return opened, nil
}

func checkAncestor(pid, root int, parent func(int) (int, error), owner func(int) (uint32, error), comm func(int) (string, error)) error {
	in, err := descendsFrom(pid, root, parent)
	if err != nil {
		return fmt.Errorf("the ancestry of pid %d: %w", pid, err)
	}
	if !in {
		return fmt.Errorf("pid %d is not an ancestor of the calling process %d", root, pid)
	}
	callerUID, err := owner(pid)
	if err != nil {
		return fmt.Errorf("reading the owner of pid %d: %w", pid, err)
	}
	rootUID, err := owner(root)
	if err != nil {
		return fmt.Errorf("reading the owner of pid %d: %w", root, err)
	}
	if rootUID != callerUID {
		return fmt.Errorf("pid %d is uid %d's, not the calling process's own uid %d: a session's root is a process of the login that registers it", root, rootUID, callerUID)
	}
	name, err := comm(root)
	if err != nil {
		return fmt.Errorf("reading the comm of pid %d: %w", root, err)
	}
	if name != launcherComm {
		return fmt.Errorf("pid %d is %q, not a session launcher (%s): a session's root is the launcher its caller runs under, never a process above other sessions such as a tmux server or a login shell", root, name, launcherComm)
	}
	return nil
}

func processUID(pid int) (uint32, error) {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		rest, ok := strings.CutPrefix(line, "Uid:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			break
		}
		uid, err := strconv.ParseUint(fields[0], 10, 32)
		if err != nil {
			return 0, fmt.Errorf("/proc/%d/status names the uid %q: %w", pid, fields[0], err)
		}
		return uint32(uid), nil
	}
	return 0, fmt.Errorf("/proc/%d/status names no Uid", pid)
}

func procComm(pid int) (string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(data), "\n"), nil
}

// serviceBrokerArgs are the arguments omp starts its service broker with: one broker per project up
// to omp 18, and one for all of a user's sessions from omp 19 on. Both run side by side on a machine
// where sessions of both versions run.
var serviceBrokerArgs = []string{"__omp_worker_daemon_broker", "__omp_worker_daemon"}

// RequesterVar names, in a service's environment, the process that asked omp's service broker for
// the service: `<boot id>:<pid>:<start ticks>`, the boot it ran in (readBootID), its pid and its
// start time in clock ticks since boot (StartTicks), as Requester writes it and parseRequester
// reads it. pi-envoy sets it in omp's process environment to name omp itself, at its load, and omp
// passes it on to each service it asks its broker for: cybermonklabs/oh-my-pi's startService builds
// a service's environment from omp's own. `agent-secrets register --exec` sets it in the
// environment its command starts with, to name the session's root, the command itself unless the
// register joined a session rooted at another process; that value is the one an omp without
// pi-envoy passes on, and the one /proc/<pid>/environ shows for the command. The pid is in the pid
// namespace the requester and this helper share, as /proc reads it here; nothing translates it.
const RequesterVar = "OMP_SERVICE_REQUESTER"

func Requester(pid int) (string, error) {
	boot := readBootID()
	if boot == "" {
		return "", fmt.Errorf("this boot's id cannot be read from %s", bootIDPath)
	}
	ticks, err := StartTicks(pid)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s:%d:%d", boot, pid, ticks), nil
}

func parseRequester(value string) (boot string, pid int, ticks uint64, ok bool) {
	parts := strings.Split(value, ":")
	if len(parts) != 3 || parts[0] == "" {
		return "", 0, 0, false
	}
	pid, err := strconv.Atoi(parts[1])
	if err != nil || pid <= 0 {
		return "", 0, 0, false
	}
	ticks, err = strconv.ParseUint(parts[2], 10, 64)
	if err != nil {
		return "", 0, 0, false
	}
	return parts[0], pid, ticks, true
}

func procServiceBroker(pid int) (bool, error) {
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false, nil
	}
	args := strings.Split(strings.TrimSuffix(string(cmdline), "\x00"), "\x00")
	if len(args) != 2 || !slices.Contains(serviceBrokerArgs, args[1]) {
		return false, nil
	}
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return false, fmt.Errorf("reading the executable of pid %d, started as %s: %w", pid, args[1], err)
	}
	return ompExecutable(exe), nil
}

func ompExecutable(exe string) bool {
	base := filepath.Base(strings.TrimSuffix(exe, " (deleted)"))
	return base == "omp" || strings.HasPrefix(base, "omp.")
}

func procEnvValue(pid int, name string) (string, error) {
	environ, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return "", err
	}
	for _, entry := range strings.Split(string(environ), "\x00") {
		if value, ok := strings.CutPrefix(entry, name+"="); ok {
			return value, nil
		}
	}
	return "", nil
}

var errNotTheRequester = errors.New("it is not the live process started at those start ticks")

func pinLiveProcess(pid int, ticks uint64) (recheck func() bool, err error) {
	pin, err := PinPID(pid)
	if err != nil {
		return nil, err
	}
	live := func() bool {
		fields, err := statFields(pid)
		if err != nil || len(fields) < 20 || fields[0] == "Z" || fields[0] == "X" {
			return false
		}
		started, err := strconv.ParseUint(fields[19], 10, 64)
		return err == nil && started == ticks && pin.PID() == pid
	}
	if !live() {
		pin.Close()
		return nil, errNotTheRequester
	}
	return func() bool {
		defer pin.Close()
		return live()
	}, nil
}

func (p *Peer) PID() int {
	info, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", p.pidfd))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(info), "\n") {
		rest, ok := strings.CutPrefix(line, "Pid:")
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(rest))
		if err != nil || pid <= 0 {
			return 0
		}
		return pid
	}
	return 0
}

func (p *Peer) WaitExit(stop <-chan struct{}) bool {
	fds := [2]unix.PollFd{{Fd: int32(p.pidfd), Events: unix.POLLIN}}
	wake, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		return waitExitPoll(fds[:1], 1000, stop)
	}
	fds[1] = unix.PollFd{Fd: int32(wake), Events: unix.POLLIN}
	done := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-done:
			return
		case <-stop:
			var value [8]byte
			binary.NativeEndian.PutUint64(value[:], 1)
			for {
				if _, err := unix.Write(wake, value[:]); err != unix.EINTR {
					return
				}
			}
		}
	}()
	defer func() {
		close(done)
		<-watcherDone
		_ = unix.Close(wake)
	}()

	return waitExitPoll(fds[:], -1, nil)
}

func waitExitPoll(fds []unix.PollFd, timeout int, stop <-chan struct{}) bool {
	for {
		n, err := unix.Poll(fds, timeout)
		if n > 0 && fds[0].Revents&unix.POLLIN != 0 {
			return true
		}
		if n > 0 && fds[0].Revents&unix.POLLNVAL != 0 {
			return false
		}
		if n > 0 && len(fds) == 2 && fds[1].Revents != 0 {
			return false
		}
		if err != nil && err != unix.EINTR {
			return false
		}
		select {
		case <-stop:
			return false
		default:
		}
	}
}

func (p *Peer) Close() { _ = unix.Close(p.pidfd) }

func statFields(pid int) ([]string, error) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil, err
	}
	i := strings.LastIndexByte(string(stat), ')')
	if i < 0 || i+2 > len(stat) {
		return nil, fmt.Errorf("/proc/%d/stat has no comm", pid)
	}
	return strings.Fields(string(stat[i+2:])), nil
}

func StartTicks(pid int) (uint64, error) {
	f, err := statFields(pid)
	if err != nil {
		return 0, err
	}
	if len(f) < 20 {
		return 0, fmt.Errorf("/proc/%d/stat has %d fields", pid, len(f))
	}
	return strconv.ParseUint(f[19], 10, 64)
}

const bootIDPath = "/proc/sys/kernel/random/boot_id"

func readBootID() string {
	data, err := os.ReadFile(bootIDPath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func procParent(pid int) (int, error) {
	f, err := statFields(pid)
	if err != nil {
		return 0, err
	}
	if len(f) < 2 {
		return 0, fmt.Errorf("/proc/%d/stat has %d fields", pid, len(f))
	}
	return strconv.Atoi(f[1])
}

func descendsFrom(pid, root int, parent func(int) (int, error)) (bool, error) {
	_, in, err := nearestAncestor(pid, parent, func(p int) bool { return p == root })
	return in, err
}

func nearestAncestor(pid int, parent func(int) (int, error), match func(int) bool) (int, bool, error) {
	start := pid
	seen := make(map[int]bool, 8)
	for range maxAncestryHops {
		if match(pid) {
			return pid, true, nil
		}
		if pid <= 1 {
			return 0, false, nil
		}
		if seen[pid] {
			return 0, false, fmt.Errorf("pid %d's ancestry loops at pid %d", start, pid)
		}
		seen[pid] = true
		next, err := parent(pid)
		if err != nil {
			return 0, false, fmt.Errorf("reading the parent of pid %d: %w", pid, err)
		}
		pid = next
	}
	return 0, false, fmt.Errorf("pid %d's ancestry runs past %d processes", start, maxAncestryHops)
}
