//go:build linux

package gateway

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

// peerMode is how the gateway holds a Unix peer's process. The service decides it once, at start,
// from what the kernel supports; an error in one connection never changes it.
type peerMode int

const (
	// peerPidfdSocket takes the socket's own pidfd (SO_PEERPIDFD, Linux 6.5): the process that
	// connected, whatever happened to its pid since.
	peerPidfdSocket peerMode = iota + 1
	// peerPidfdOpen opens a pidfd for the pid SO_PEERCRED names, and accepts it only for a process
	// that started before the accept. A connector that exits while its connection waits in the
	// backlog, with its pid reused before the accept, still passes (D31).
	peerPidfdOpen
)

func (m peerMode) String() string {
	switch m {
	case peerPidfdSocket:
		return "SO_PEERPIDFD"
	case peerPidfdOpen:
		return "pidfd_open of the SO_PEERCRED pid, started before the accept"
	}
	return "unknown"
}

func probePeerMode() (peerMode, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, fmt.Errorf("probe SO_PEERPIDFD: %w", err)
	}
	defer unix.Close(fds[0])
	defer unix.Close(fds[1])
	pidfd, err := unix.GetsockoptInt(fds[0], unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	switch {
	case err == nil:
		_ = unix.Close(pidfd)
		return peerPidfdSocket, nil
	case errors.Is(err, unix.ENOPROTOOPT):
		return peerPidfdOpen, nil
	}
	return 0, fmt.Errorf("probe SO_PEERPIDFD: %w", err)
}

// peerProbe names the process at the other end of an accepted Unix connection.
type peerProbe struct {
	mode      peerMode
	hz        uint64
	procRoot  string
	delegated string
	lookup    SessionCgroupLookup
	peerPidfd func(sock int) (int, error)
	held      func(pid int)
}

func newPeerProbe(mode peerMode, delegated string, lookup SessionCgroupLookup) (peerProbe, error) {
	if lookup == nil || !filepath.IsAbs(delegated) || path.Clean(delegated) != delegated {
		return peerProbe{}, errors.New("gateway: a local socket needs the delegated cgroup root and its session lookup")
	}
	hz, err := clockTicks()
	if err != nil {
		return peerProbe{}, err
	}
	return peerProbe{mode: mode, hz: hz, procRoot: "/proc", delegated: delegated, lookup: lookup, peerPidfd: socketPeerPidfd}, nil
}

func socketPeerPidfd(sock int) (int, error) {
	return unix.GetsockoptInt(sock, unix.SOL_SOCKET, unix.SO_PEERPIDFD)
}

// inspect reads the peer's uid and cgroup. bound is a time read before the accept4 that returned
// conn. Every /proc read comes before the pidfd's liveness check, so a reading that passes belongs
// to the process the pidfd holds and not to a process that took its pid.
func (p peerProbe) inspect(ctx context.Context, conn *net.UnixConn, bound unix.Timespec) (UnixPeer, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return UnixPeer{}, fmt.Errorf("read the peer's socket: %w", err)
	}
	var (
		cred    *unix.Ucred
		pidfd   = -1
		credErr error
		fdErr   error
	)
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if credErr == nil && p.mode == peerPidfdSocket {
			pidfd, fdErr = p.peerPidfd(int(fd))
		}
	}); err != nil {
		return UnixPeer{}, fmt.Errorf("read the peer's socket: %w", err)
	}
	if credErr != nil {
		return UnixPeer{}, fmt.Errorf("read the peer's credentials: %w", credErr)
	}
	if cred.Pid <= 0 {
		return UnixPeer{}, errors.New("the peer has no process")
	}
	switch p.mode {
	case peerPidfdSocket:
		if fdErr != nil {
			return UnixPeer{}, fmt.Errorf("take the peer's pidfd: %w", fdErr)
		}
	case peerPidfdOpen:
		if pidfd, err = unix.PidfdOpen(int(cred.Pid), 0); err != nil {
			return UnixPeer{}, fmt.Errorf("open the peer's pidfd: %w", err)
		}
	default:
		return UnixPeer{}, errors.New("the gateway has no peer mode")
	}
	defer unix.Close(pidfd)
	if p.held != nil {
		p.held(int(cred.Pid))
	}
	state, start, err := p.processStat(int(cred.Pid))
	if err != nil {
		return UnixPeer{}, err
	}
	if state == 'Z' || state == 'X' {
		return UnixPeer{}, errors.New("the peer has exited")
	}
	if p.mode == peerPidfdOpen && !startedBefore(start, bound, p.hz) {
		return UnixPeer{}, errors.New("the peer's process did not start before the accept")
	}
	cgroup, err := p.processCgroup(int(cred.Pid))
	if err != nil {
		return UnixPeer{}, err
	}
	if err := unix.PidfdSendSignal(pidfd, 0, nil, 0); err != nil && !errors.Is(err, unix.EPERM) {
		return UnixPeer{}, fmt.Errorf("the peer has exited: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return UnixPeer{}, err
	}
	peer := UnixPeer{UID: cred.Uid, PIDFDMode: p.mode.String()}
	if cgroup != p.delegated && !strings.HasPrefix(cgroup, strings.TrimSuffix(p.delegated, "/")+"/") {
		return peer, nil
	}
	sid, found, err := p.lookup.SessionForCgroup(ctx, cgroup)
	if err != nil {
		return UnixPeer{}, fmt.Errorf("resolve the peer's cgroup: %w", err)
	}
	if !found || sid == uuid.Nil {
		return UnixPeer{}, errors.New("the peer is in the service's cgroup but in no session's")
	}
	peer.IsTool, peer.Session = true, sid
	return peer, nil
}

// startedBefore reports whether a process whose start is start, in clock ticks since boot, began
// before bound. A start in bound's own tick may have come after it, so it does not count.
func startedBefore(start uint64, bound unix.Timespec, hz uint64) bool {
	if bound.Sec < 0 || bound.Nsec < 0 || bound.Nsec >= 1_000_000_000 || hz == 0 {
		return false
	}
	ticks := uint64(bound.Sec)*hz + uint64(bound.Nsec)*hz/1_000_000_000
	return start < ticks
}

// WaitPastStartTick returns once the clock has left the tick this process started in. A process
// that connects to the local socket in its first tick is refused on a kernel without SO_PEERPIDFD
// (startedBefore), so a client that connects at once, like the run --stdio relay, waits first.
func WaitPastStartTick(ctx context.Context) error {
	hz, err := clockTicks()
	if err != nil {
		return err
	}
	_, start, err := peerProbe{procRoot: "/proc"}.processStat(os.Getpid())
	if err != nil {
		return err
	}
	for {
		now, err := bootTime()
		if err != nil {
			return err
		}
		if startedBefore(start, now, hz) {
			return nil
		}
		timer := time.NewTimer(time.Second / time.Duration(hz))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (p peerProbe) processCgroup(pid int) (string, error) {
	data, err := os.ReadFile(filepath.Join(p.procRoot, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return "", fmt.Errorf("read the peer's cgroup: %w", err)
	}
	cgroup, err := unifiedCgroup(data)
	if err != nil {
		return "", fmt.Errorf("the peer's cgroup: %w", err)
	}
	return cgroup, nil
}

// SelfCgroup is this process's cgroup v2 path. The host's service reads it at start, before it
// moves itself into its own leaf, as the root of the subtree systemd delegates to it.
func SelfCgroup() (string, error) {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", fmt.Errorf("read this process's cgroup: %w", err)
	}
	cgroup, err := unifiedCgroup(data)
	if err != nil {
		return "", fmt.Errorf("this process's cgroup: %w", err)
	}
	return cgroup, nil
}

func unifiedCgroup(data []byte) (string, error) {
	var found string
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 || parts[0] != "0" || parts[1] != "" {
			continue
		}
		if found != "" || !strings.HasPrefix(parts[2], "/") || path.Clean(parts[2]) != parts[2] {
			return "", errors.New("the unified cgroup is not one clean path")
		}
		found = parts[2]
	}
	if found == "" {
		return "", errors.New("there is no unified cgroup (cgroup v2)")
	}
	return found, nil
}

func (p peerProbe) processStat(pid int) (byte, uint64, error) {
	data, err := os.ReadFile(filepath.Join(p.procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, 0, fmt.Errorf("read the peer's process state: %w", err)
	}
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 {
		return 0, 0, errors.New("the peer's process state has no command")
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 20 || len(fields[0]) != 1 {
		return 0, 0, errors.New("the peer's process state is short")
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("read the peer's start time: %w", err)
	}
	return fields[0][0], start, nil
}

func clockTicks() (uint64, error) {
	data, err := os.ReadFile("/proc/self/auxv")
	if err != nil {
		return 0, fmt.Errorf("read the clock tick rate: %w", err)
	}
	width := strconv.IntSize / 8
	for len(data) >= 2*width {
		var tag, value uint64
		if width == 8 {
			tag, value = binary.NativeEndian.Uint64(data[:8]), binary.NativeEndian.Uint64(data[8:16])
		} else {
			tag, value = uint64(binary.NativeEndian.Uint32(data[:4])), uint64(binary.NativeEndian.Uint32(data[4:8]))
		}
		if tag == unix.AT_CLKTCK && value != 0 {
			return value, nil
		}
		if tag == unix.AT_NULL {
			break
		}
		data = data[2*width:]
	}
	return 0, errors.New("the clock tick rate is missing from the auxiliary vector")
}
