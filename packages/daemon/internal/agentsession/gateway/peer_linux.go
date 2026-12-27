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
	"strconv"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func inspectUnixPeer(ctx context.Context, conn *net.UnixConn, accepted unix.Timespec, delegated string, lookup SessionCgroupLookup, forceFallback bool) (UnixPeer, error) {
	if conn == nil || lookup == nil || delegated == "" || path.Clean(delegated) != delegated || !strings.HasPrefix(delegated, "/") {
		return UnixPeer{}, errors.New("invalid Unix peer policy")
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return UnixPeer{}, fmt.Errorf("read Unix peer socket: %w", err)
	}
	var cred *unix.Ucred
	var peerFD = -1
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		cred, sockErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if sockErr != nil || forceFallback {
			return
		}
		peerFD, sockErr = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	}); err != nil {
		return UnixPeer{}, fmt.Errorf("read Unix peer socket: %w", err)
	}
	if cred == nil || cred.Pid <= 0 {
		return UnixPeer{}, errors.New("Unix peer has no process identity")
	}
	mode := "socket"
	if forceFallback || errors.Is(sockErr, unix.ENOPROTOOPT) || errors.Is(sockErr, unix.EINVAL) || errors.Is(sockErr, unix.EOPNOTSUPP) {
		mode = "pidfd_open"
		peerFD, err = unix.PidfdOpen(int(cred.Pid), 0)
		if err != nil {
			return UnixPeer{}, fmt.Errorf("open Unix peer pidfd: %w", err)
		}
		start, err := processStartTicks(int(cred.Pid))
		if err != nil {
			_ = unix.Close(peerFD)
			return UnixPeer{}, err
		}
		hz, err := clockTicks()
		if err != nil {
			_ = unix.Close(peerFD)
			return UnixPeer{}, err
		}
		if accepted.Sec < 0 || accepted.Nsec < 0 || accepted.Nsec >= 1_000_000_000 {
			_ = unix.Close(peerFD)
			return UnixPeer{}, errors.New("invalid Unix accept timestamp")
		}
		acceptedTicks := uint64(accepted.Sec)*hz + uint64(accepted.Nsec)*hz/1_000_000_000
		if start > acceptedTicks {
			_ = unix.Close(peerFD)
			return UnixPeer{}, errors.New("Unix peer process started after accept")
		}
	} else if sockErr != nil {
		return UnixPeer{}, fmt.Errorf("read Unix peer pidfd: %w", sockErr)
	}
	defer unix.Close(peerFD)
	cgroup, err := processCgroup(int(cred.Pid))
	if err != nil {
		return UnixPeer{}, err
	}
	if err := unix.PidfdSendSignal(peerFD, 0, nil, 0); err != nil && !errors.Is(err, unix.EPERM) {
		return UnixPeer{}, fmt.Errorf("Unix peer no longer live: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return UnixPeer{}, err
	}
	peer := UnixPeer{UID: cred.Uid, PIDFDMode: mode}
	if cgroup != delegated && !strings.HasPrefix(cgroup, strings.TrimSuffix(delegated, "/")+"/") {
		return peer, nil
	}
	sid, found, err := lookup.SessionForCgroup(ctx, cgroup)
	if err != nil {
		return UnixPeer{}, fmt.Errorf("resolve Unix peer cgroup: %w", err)
	}
	if !found || sid == uuid.Nil {
		return UnixPeer{}, errors.New("Unix peer is in an unregistered service cgroup")
	}
	peer.IsTool, peer.Session = true, sid
	return peer, nil
}

func processCgroup(pid int) (string, error) {
	name := "/proc/" + strconv.Itoa(pid) + "/cgroup"
	data, err := os.ReadFile(name)
	if err != nil {
		return "", fmt.Errorf("read Unix peer cgroup: %w", err)
	}
	var found string
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 || parts[0] != "0" || parts[1] != "" {
			continue
		}
		if found != "" || parts[2] == "" || !strings.HasPrefix(parts[2], "/") || path.Clean(parts[2]) != parts[2] {
			return "", errors.New("Unix peer has invalid unified cgroup")
		}
		found = parts[2]
	}
	if found == "" {
		return "", errors.New("Unix peer has no unified cgroup")
	}
	return found, nil
}

func processStartTicks(pid int) (uint64, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, fmt.Errorf("read Unix peer start time: %w", err)
	}
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 {
		return 0, errors.New("invalid Unix peer process stat")
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 20 {
		return 0, errors.New("short Unix peer process stat")
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("read Unix peer start time: %w", err)
	}
	return start, nil
}

func clockTicks() (uint64, error) {
	data, err := os.ReadFile("/proc/self/auxv")
	if err != nil {
		return 0, fmt.Errorf("read clock tick rate: %w", err)
	}
	width := strconv.IntSize / 8
	for len(data) >= 2*width {
		var tag, value uint64
		if width == 8 {
			tag, value = binary.NativeEndian.Uint64(data[:8]), binary.NativeEndian.Uint64(data[8:16])
		} else {
			tag, value = uint64(binary.NativeEndian.Uint32(data[:4])), uint64(binary.NativeEndian.Uint32(data[4:8]))
		}
		if tag == 17 && value != 0 {
			return value, nil
		}
		if tag == 0 {
			break
		}
		data = data[2*width:]
	}
	return 0, errors.New("clock tick rate missing from process auxiliary vector")
}
