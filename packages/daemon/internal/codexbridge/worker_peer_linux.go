package codexbridge

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func authenticateWorkerPeer(conn net.Conn, pid int, binary string) (workerProcess, error) {
	socket, ok := conn.(*net.UnixConn)
	if !ok || pid <= 1 {
		return workerProcess{}, errors.New("expected a Unix socket connection to the launched Codex process")
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return workerProcess{}, err
	}
	var credentials *syscall.Ucred
	var peerErr error
	if err := raw.Control(func(fd uintptr) {
		credentials, peerErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return workerProcess{}, err
	}
	if peerErr != nil {
		return workerProcess{}, fmt.Errorf("read SO_PEERCRED: %w", peerErr)
	}
	if credentials == nil || int(credentials.Pid) != pid || credentials.Uid != uint32(os.Geteuid()) {
		return workerProcess{}, errors.New("the socket peer is not the launched Codex process")
	}
	peer, err := readWorkerProcess(int(credentials.Pid))
	if err != nil {
		return workerProcess{}, err
	}
	configured, err := os.Stat(binary)
	if err != nil {
		return workerProcess{}, fmt.Errorf("inspect the configured Codex executable: %w", err)
	}
	device, inode := workerExecutableIdentity(configured)
	if peer.Device != device || peer.Inode != inode {
		return workerProcess{}, errors.New("the socket peer does not run the configured native Codex executable")
	}
	return peer, nil
}

func readWorkerProcess(pid int) (workerProcess, error) {
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	data, err := os.ReadFile(filepath.Join(proc, "stat"))
	if err != nil {
		return workerProcess{}, fmt.Errorf("read the Codex process start tick: %w", err)
	}
	end := strings.LastIndexByte(string(data), ')')
	if end == -1 {
		return workerProcess{}, errors.New("Codex process stat has no command field")
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) <= 19 || fields[0] == "Z" || launchGeneration(fields[19]) == 0 {
		return workerProcess{}, errors.New("Codex process stat has no live start tick")
	}
	exe, err := os.Stat(filepath.Join(proc, "exe"))
	if err != nil {
		return workerProcess{}, fmt.Errorf("read the Codex process executable: %w", err)
	}
	device, inode := workerExecutableIdentity(exe)
	return workerProcess{PID: pid, Start: fields[19], Device: device, Inode: inode}, nil
}

func workerExecutableIdentity(file os.FileInfo) (device, inode string) {
	stat := file.Sys().(*syscall.Stat_t)
	return strconv.FormatUint(uint64(stat.Dev), 10), strconv.FormatUint(stat.Ino, 10)
}
