package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// Temporary control, never merged. scripts/heldport-socket-control.sh starts a holder process
// (scripts/heldport-socket-control.py) before go test, so the holder is no descendant of this test
// process, and names the abstract unix socket the holder serves in socketControlVariable. With the
// variable set, requireTheTestsAlone first hands the holder a copy of the held socket by SCM_RIGHTS
// (pinHeldSocketForControl). The holder opens an O_PATH descriptor of the socket through
// /proc/self/fd, closes the socket it received, and acknowledges: from then on it holds a
// descriptor that /proc reads as socket:[<inode>] and no live socket, so no TCP row of the socket
// stays once the test closes its copy. Without the variable the hook does nothing.

// socketControlVariable names the holder's abstract unix socket, as @<name>.
const socketControlVariable = "HELDPORT_SOCKET_CONTROL"

// socketControlOPath is Linux's O_PATH, the same on amd64 and arm64, which the syscall package does
// not define for darwin, where this package is vetted too.
const socketControlOPath = 0o10000000

// socketControlRequest is the message that carries the copy of the held socket.
type socketControlRequest struct {
	Test  string `json:"test"`
	PID   int    `json:"pid"`
	Inode uint64 `json:"inode"`
}

// socketControlAck is the holder's acknowledgment, sent once it holds only its O_PATH descriptor.
type socketControlAck struct {
	PID        int    `json:"pid"`
	PeerPID    int    `json:"peer_pid"`
	ReceivedFD int    `json:"received_fd"`
	PinFD      int    `json:"pin_fd"`
	Inode      uint64 `json:"inode"`
	Link       string `json:"link"`
}

// pinHeldSocketForControl hands the holder socketControlVariable names a copy of the socket held
// listens on, closes this test's copy of that copy, and waits for the holder's acknowledgment.
// It then requires the forcing before the test's own assertions read anything: the holder is no
// descendant of this test process, and of the socket it holds exactly one descriptor, an O_PATH
// one, which /proc/<pid>/fd reads as socket:[<inode>]. No holder, a failed send or acknowledgment,
// or any other state fails the test here. Without the variable it does nothing.
func pinHeldSocketForControl(t *testing.T, held net.Listener) {
	t.Helper()
	name, set := os.LookupEnv(socketControlVariable)
	if !set {
		return
	}
	if len(name) < 2 || name[0] != '@' {
		t.Fatalf("socket control: %s=%q names no abstract unix socket, @<name>", socketControlVariable, name)
	}
	listener, ok := held.(*net.TCPListener)
	if !ok {
		t.Fatalf("socket control: the held listener is a %T, not a *net.TCPListener", held)
	}
	conn, err := net.DialUnix("unixpacket", nil, &net.UnixAddr{Name: name, Net: "unixpacket"})
	if err != nil {
		t.Fatalf("socket control: connect to the holder on %s: %v", name, err)
	}
	defer conn.Close()

	file, err := listener.File()
	if err != nil {
		t.Fatalf("socket control: copy the held socket: %v", err)
	}
	inode, err := sendSocketForControl(t.Name(), conn, file)
	if closed := file.Close(); closed != nil && err == nil {
		err = fmt.Errorf("close this test's copy of the held socket: %w", closed)
	}
	if err != nil {
		t.Fatalf("socket control: %v", err)
	}

	message := make([]byte, 4096)
	n, err := conn.Read(message)
	if err != nil {
		t.Fatalf("socket control: wait for the holder's acknowledgment: %v (the holder's holder.jsonl says why)", err)
	}
	var ack socketControlAck
	if err := json.Unmarshal(message[:n], &ack); err != nil {
		t.Fatalf("socket control: read the holder's acknowledgment %q: %v", message[:n], err)
	}

	link := fmt.Sprintf("socket:[%d]", inode)
	self := os.Getpid()
	switch {
	case ack.Inode != inode || ack.Link != link:
		t.Fatalf("socket control: the holder acknowledged %s (inode %d), not the %s it was sent", ack.Link, ack.Inode, link)
	case ack.PeerPID != self:
		t.Fatalf("socket control: the holder acknowledged peer process %d, not this test process %d", ack.PeerPID, self)
	case ack.PID <= 1 || ack.PID == self:
		t.Fatalf("socket control: the holder acknowledged as process %d", ack.PID)
	}
	ancestors, err := socketControlAncestors(ack.PID)
	if err != nil {
		t.Fatalf("socket control: read the ancestors of the holder %d: %v", ack.PID, err)
	}
	if slices.Contains(ancestors, self) {
		t.Fatalf("socket control: the holder %d descends from this test process %d (its ancestors %v), not from outside its process tree", ack.PID, self, ancestors)
	}
	fds, err := socketControlDescriptors(ack.PID, link)
	if err != nil {
		t.Fatalf("socket control: read the descriptors of the holder %d: %v", ack.PID, err)
	}
	if !slices.Equal(fds, []int{ack.PinFD}) {
		t.Fatalf("socket control: the holder %d keeps %s on descriptors %v, not only on its O_PATH descriptor %d", ack.PID, link, fds, ack.PinFD)
	}
	flags, err := socketControlFlags(ack.PID, ack.PinFD)
	if err != nil {
		t.Fatalf("socket control: read the flags of descriptor %d of the holder %d: %v", ack.PinFD, ack.PID, err)
	}
	if flags&socketControlOPath == 0 {
		t.Fatalf("socket control: descriptor %d of the holder %d, which reads %s, has flags %o, without O_PATH", ack.PinFD, ack.PID, link, flags)
	}
	t.Logf("socket control: handshake complete: process %d, outside this test's process tree (ancestors %v), keeps %s only on O_PATH descriptor %d (flags %o), having closed the socket it received on descriptor %d",
		ack.PID, ancestors, link, ack.PinFD, flags, ack.ReceivedFD)
}

// sendSocketForControl sends file, a copy of the held socket, on conn by SCM_RIGHTS, with a
// socketControlRequest naming test, this process and the socket's inode, and returns that inode.
// It reads the descriptor through Control, not Fd, which would make the copy's open file
// description, the held socket's own, blocking.
func sendSocketForControl(test string, conn *net.UnixConn, file *os.File) (uint64, error) {
	raw, err := file.SyscallConn()
	if err != nil {
		return 0, fmt.Errorf("read the descriptor of the copy of the held socket: %w", err)
	}
	var inode uint64
	var sent error
	err = raw.Control(func(fd uintptr) {
		var info syscall.Stat_t
		if err := syscall.Fstat(int(fd), &info); err != nil {
			sent = fmt.Errorf("fstat the copy of the held socket: %w", err)
			return
		}
		inode = uint64(info.Ino)
		request, err := json.Marshal(socketControlRequest{Test: test, PID: os.Getpid(), Inode: inode})
		if err != nil {
			sent = err
			return
		}
		rights := syscall.UnixRights(int(fd))
		n, oobn, err := conn.WriteMsgUnix(request, rights, nil)
		switch {
		case err != nil:
			sent = fmt.Errorf("send the copy of the held socket by SCM_RIGHTS: %w", err)
		case n != len(request) || oobn != len(rights):
			sent = fmt.Errorf("send the copy of the held socket by SCM_RIGHTS: sent %d of %d bytes and %d of %d control bytes", n, len(request), oobn, len(rights))
		}
	})
	if err != nil {
		return 0, fmt.Errorf("read the descriptor of the copy of the held socket: %w", err)
	}
	return inode, sent
}

// socketControlAncestors returns the parent of process pid, its parent, and so on to the first
// process, each from the fourth field of /proc/<pid>/stat.
func socketControlAncestors(pid int) ([]int, error) {
	var ancestors []int
	for pid > 1 {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return nil, err
		}
		// The second field, the command's name, is in parentheses and may hold spaces and
		// parentheses itself, so the fields read start after the last ')': the state, then the
		// parent.
		text := string(stat)
		end := strings.LastIndexByte(text, ')')
		if end < 0 {
			return nil, fmt.Errorf("/proc/%d/stat reads %q", pid, text)
		}
		fields := strings.Fields(text[end+1:])
		if len(fields) < 2 {
			return nil, fmt.Errorf("/proc/%d/stat reads %q", pid, text)
		}
		parent, err := strconv.Atoi(fields[1])
		if err != nil {
			return nil, fmt.Errorf("/proc/%d/stat names the parent %q", pid, fields[1])
		}
		ancestors = append(ancestors, parent)
		pid = parent
	}
	return ancestors, nil
}

// socketControlDescriptors returns the descriptors of process pid that /proc/<pid>/fd reads as
// link. A directory it cannot read is an error, never an empty answer: the forcing must be read.
func socketControlDescriptors(pid int, link string) ([]int, error) {
	dir := fmt.Sprintf("/proc/%d/fd", pid)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var fds []int
	for _, entry := range entries {
		target, err := os.Readlink(dir + "/" + entry.Name())
		if err != nil || target != link {
			continue
		}
		fd, err := strconv.Atoi(entry.Name())
		if err != nil {
			return nil, fmt.Errorf("%s lists %q", dir, entry.Name())
		}
		fds = append(fds, fd)
	}
	return fds, nil
}

// socketControlFlags returns the flags of descriptor fd of process pid, from the octal flags line
// of /proc/<pid>/fdinfo/<fd>.
func socketControlFlags(pid, fd int) (uint64, error) {
	info, err := os.ReadFile(fmt.Sprintf("/proc/%d/fdinfo/%d", pid, fd))
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(info), "\n") {
		if value, found := strings.CutPrefix(line, "flags:"); found {
			return strconv.ParseUint(strings.TrimSpace(value), 8, 64)
		}
	}
	return 0, fmt.Errorf("/proc/%d/fdinfo/%d has no flags line: %q", pid, fd, info)
}
