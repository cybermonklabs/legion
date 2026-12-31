//go:build linux

package launchreport

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const packetSize = 16
const protocol = "LGR\x01"

// Socketpair creates a generation-local receiver and its sender.
func Socketpair() (*os.File, *os.File, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	if err := unix.SetsockoptInt(fds[0], unix.SOL_SOCKET, unix.SO_PASSCRED, 1); err != nil {
		_ = unix.Close(fds[0])
		_ = unix.Close(fds[1])
		return nil, nil, err
	}
	return os.NewFile(uintptr(fds[0]), "launch-report-receiver"), os.NewFile(uintptr(fds[1]), "launch-report-sender"), nil
}

// WireSlot takes ownership of the inherited generation endpoint and closes it on validation failure.
func WireSlot(fd int) (*os.File, error) {
	if fd < 3 {
		return nil, fmt.Errorf("report endpoint %d: %w", fd, ErrInvalidMessage)
	}
	unix.CloseOnExec(fd)
	name, err := unix.Getpeername(fd)
	kind, kindErr := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
	if _, ok := name.(*unix.SockaddrUnix); !ok || err != nil || kindErr != nil || kind != unix.SOCK_SEQPACKET {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("report endpoint is not a connected Unix packet socket: %w", ErrInvalidMessage)
	}
	return os.NewFile(uintptr(fd), "launch-report-sender"), nil
}

// SendSlot publishes the exact process created for the reporting exec.
func SendSlot(sender *os.File, pid int) error {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return err
	}
	process := os.NewFile(uintptr(fd), "launch-slot-process")
	defer process.Close()
	return Send(sender, Slot, int64(pid), process)
}

// Send writes one packet without waiting for available queue space.
func Send(sender *os.File, kind Kind, value int64, process *os.File) error {
	if !validPacket(kind, value) || (process != nil) != carriesProcess(kind) {
		return ErrInvalidMessage
	}
	var packet [packetSize]byte
	copy(packet[:4], protocol)
	packet[4] = byte(kind)
	binary.LittleEndian.PutUint64(packet[8:], uint64(value))
	write := func(control []byte) error {
		return withFD(sender, func(fd int) error {
			for {
				n, err := unix.SendmsgN(fd, packet[:], control, nil, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
				if errors.Is(err, unix.EINTR) {
					continue
				}
				if err == nil && n != len(packet) {
					return io.ErrShortWrite
				}
				return err
			}
		})
	}
	if process == nil {
		return write(nil)
	}
	return withFD(process, func(fd int) error { return write(unix.UnixRights(fd)) })
}

// Receive reads the next packet and authenticates its immediate sender through kernel credentials.
// A malformed packet can still carry authenticated Sender fields. Its descriptors are closed.
func Receive(receiver *os.File, deadline time.Time) (Message, error) {
	if err := receiver.SetReadDeadline(deadline); err != nil {
		return Message{}, err
	}
	raw, err := receiver.SyscallConn()
	if err != nil {
		return Message{}, err
	}
	var packet [packetSize]byte
	control := make([]byte, unix.CmsgSpace(unix.SizeofUcred)+unix.CmsgSpace(4*4))
	var size, controlSize, flags int
	var readErr error
	if err := raw.Read(func(fd uintptr) bool {
		for {
			size, controlSize, flags, _, readErr = unix.Recvmsg(int(fd), packet[:], control, unix.MSG_DONTWAIT|unix.MSG_CMSG_CLOEXEC)
			if !errors.Is(readErr, unix.EINTR) {
				return !errors.Is(readErr, unix.EAGAIN)
			}
		}
	}); err != nil {
		return Message{}, err
	}
	if readErr != nil {
		return Message{}, readErr
	}
	if size == 0 && controlSize == 0 {
		return Message{}, io.EOF
	}
	message := Message{Kind: Kind(packet[4]), Value: int64(binary.LittleEndian.Uint64(packet[8:]))}
	var fds []int
	message.Sender, fds, err = receiveControl(control[:controlSize])
	keep := false
	defer func() {
		if !keep {
			for _, fd := range fds {
				_ = unix.Close(fd)
			}
		}
	}()
	want := 0
	if carriesProcess(message.Kind) {
		want = 1
	}
	if err != nil || flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 || size != packetSize ||
		string(packet[:4]) != protocol || packet[5] != 0 || packet[6] != 0 || packet[7] != 0 ||
		len(fds) != want || !validPacket(message.Kind, message.Value) {
		return message, ErrInvalidMessage
	}
	if want == 1 {
		message.Process = os.NewFile(uintptr(fds[0]), "reported-process")
		keep = true
	}
	return message, nil
}

func receiveControl(raw []byte) (Sender, []int, error) {
	var sender Sender
	var descriptors []int
	var invalid bool
	for len(raw) > 0 {
		header, data, rest, err := unix.ParseOneSocketControlMessage(raw)
		if err != nil {
			return sender, descriptors, ErrInvalidMessage
		}
		message := unix.SocketControlMessage{Header: header, Data: data}
		raw = rest
		switch {
		case header.Level == unix.SOL_SOCKET && header.Type == unix.SCM_CREDENTIALS:
			credential, err := unix.ParseUnixCredentials(&message)
			if err != nil || len(data) != unix.SizeofUcred || credential.Pid <= 0 || sender.PID != 0 {
				invalid = true
			} else {
				sender = Sender{PID: int(credential.Pid), UID: int(credential.Uid), GID: int(credential.Gid)}
			}
		case header.Level == unix.SOL_SOCKET && header.Type == unix.SCM_RIGHTS:
			fds, err := unix.ParseUnixRights(&message)
			descriptors = append(descriptors, fds...)
			invalid = invalid || err != nil
		default:
			invalid = true
		}
	}
	if invalid || sender.PID == 0 {
		return sender, descriptors, ErrInvalidMessage
	}
	return sender, descriptors, nil
}

func carriesProcess(kind Kind) bool { return kind == Slot || kind == Prepare }

func validPacket(kind Kind, value int64) bool {
	switch kind {
	case Slot, Prepare:
		return value > 0 && value <= math.MaxInt32
	case Arm:
		return value > 0
	case Commit:
		return value == 0
	default:
		return false
	}
}

// IdentifyProcess returns a PID descriptor's current receiver-relative identity.
func IdentifyProcess(process *os.File) (ProcessIdentity, error) {
	var identity ProcessIdentity
	err := withFD(process, func(fd int) error {
		if err := requireLiveDescriptor(fd); err != nil {
			return err
		}
		facts, err := os.Open(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
		if err != nil {
			return err
		}
		defer facts.Close()
		scanner := bufio.NewScanner(facts)
		var pids []string
		for scanner.Scan() {
			field, value, _ := strings.Cut(scanner.Text(), ":")
			switch field {
			case "Pid":
				identity.PID, _ = strconv.Atoi(strings.TrimSpace(value))
			case "NSpid":
				pids = strings.Fields(value)
			}
		}
		if err := scanner.Err(); err != nil {
			return err
		}
		for _, text := range pids {
			pid, err := strconv.Atoi(text)
			if err != nil || pid <= 0 {
				return ErrInvalidMessage
			}
			identity.NamespacePIDs = append(identity.NamespacePIDs, pid)
		}
		if identity.PID <= 0 || len(identity.NamespacePIDs) == 0 || identity.NamespacePIDs[0] != identity.PID {
			return fmt.Errorf("report descriptor does not identify a live process: %w", ErrInvalidMessage)
		}
		return requireLiveDescriptor(fd)
	})
	if err != nil {
		return ProcessIdentity{}, err
	}
	return identity, nil
}

func requireLiveDescriptor(fd int) error {
	for {
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if n != 0 {
			return fmt.Errorf("report descriptor is no longer live: %w", ErrInvalidMessage)
		}
		return nil
	}
}

func withFD(file *os.File, use func(int) error) error {
	raw, err := file.SyscallConn()
	if err != nil {
		return err
	}
	if err := raw.Control(func(fd uintptr) { err = use(int(fd)) }); err != nil {
		return err
	}
	return err
}

// MonotonicNow returns the monotonic time in nanoseconds for comparison with an Arm packet.
func MonotonicNow() (int64, error) {
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &now); err != nil {
		return 0, err
	}
	return now.Nano(), nil
}
