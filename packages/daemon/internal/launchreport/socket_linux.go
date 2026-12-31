//go:build linux

package launchreport

import (
	"bytes"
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
// A malformed packet can still carry authenticated Sender fields. Its descriptors are closed. Once
// every sender copy is closed and the queue is empty, it returns io.EOF.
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
	var shut bool
	var readErr error
	if err := raw.Read(func(fd uintptr) bool {
		for {
			size, controlSize, flags, _, readErr = unix.Recvmsg(int(fd), packet[:], control, unix.MSG_DONTWAIT|unix.MSG_CMSG_CLOEXEC)
			if errors.Is(readErr, unix.EINTR) {
				continue
			}
			if readErr == nil && size == 0 {
				shut = sendersShut(int(fd))
			}
			return !errors.Is(readErr, unix.EAGAIN)
		}
	}); err != nil {
		return Message{}, err
	}
	if readErr != nil {
		return Message{}, readErr
	}
	// The end of the stream is an empty read, after every sender shut its end, that names no sender.
	// Linux attaches no control message to it. gVisor attaches credentials of no process: PID 0, with
	// the overflow user and group. A zero-length record names its sender, so it is never the end.
	if size == 0 && shut && namesNoSender(control[:controlSize]) {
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

// sendersShut reports whether the stream's other end is shut for writing, which it is once every
// sender copy is closed or shut down.
func sendersShut(fd int) bool {
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLRDHUP}}
	for {
		n, err := unix.Poll(poll, 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return err == nil && n == 1 && poll[0].Revents&(unix.POLLRDHUP|unix.POLLHUP) != 0
	}
}

// namesNoSender reports whether an empty read's control data names no sender: it holds no control
// message, or only credentials of PID 0.
func namesNoSender(control []byte) bool {
	if len(control) == 0 {
		return true
	}
	header, data, rest, err := unix.ParseOneSocketControlMessage(control)
	if err != nil || len(rest) != 0 || header.Level != unix.SOL_SOCKET || header.Type != unix.SCM_CREDENTIALS {
		return false
	}
	credential, err := unix.ParseUnixCredentials(&unix.SocketControlMessage{Header: header, Data: data})
	return err == nil && credential.Pid == 0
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

// IdentifyProcess returns a PID descriptor's current receiver-relative identity. A descriptor of
// another type fails with ErrNotProcess, and one whose process has exited fails with ErrProcessGone.
func IdentifyProcess(process *os.File) (ProcessIdentity, error) {
	var identity ProcessIdentity
	err := withFD(process, func(fd int) error {
		var err error
		identity, err = identifyDescriptor(fd)
		return err
	})
	if err != nil {
		return ProcessIdentity{}, err
	}
	return identity, nil
}

// ReportedChild checks a Slot or Prepare message against the kernel. Its descriptor must name a live
// direct child of the kernel-identified sender, and the child's PID in the sender's own PID namespace
// must equal the PID the sender reported. It returns the child's receiver-relative identity. The
// sender's namespace depth and the child's parent come from this process's /proc; the descriptor is
// checked again after those reads.
func ReportedChild(message Message) (ProcessIdentity, error) {
	if !carriesProcess(message.Kind) || message.Process == nil || message.Sender.PID <= 0 || !validPacket(message.Kind, message.Value) {
		return ProcessIdentity{}, ErrInvalidMessage
	}
	var identity ProcessIdentity
	err := withFD(message.Process, func(fd int) error {
		var err error
		if identity, err = identifyDescriptor(fd); err != nil {
			return err
		}
		sender, err := namespacePIDs(message.Sender.PID)
		if err != nil {
			return fmt.Errorf("report sender %d: %w", message.Sender.PID, err)
		}
		depth := len(sender) - 1
		if depth >= len(identity.NamespacePIDs) || int64(identity.NamespacePIDs[depth]) != message.Value {
			return fmt.Errorf("%w: namespace PIDs %v against reported PID %d at sender depth %d: %w",
				ErrWrongProcess, identity.NamespacePIDs, message.Value, depth, ErrInvalidMessage)
		}
		parent, err := parentPID(identity.PID)
		if err != nil {
			return fmt.Errorf("reported process %d: %w", identity.PID, err)
		}
		if parent != message.Sender.PID {
			return fmt.Errorf("%w: process %d has parent %d, not the sender %d: %w",
				ErrWrongProcess, identity.PID, parent, message.Sender.PID, ErrInvalidMessage)
		}
		return requireLiveDescriptor(fd)
	})
	if err != nil {
		return ProcessIdentity{}, err
	}
	return identity, nil
}

// identifyDescriptor checks the descriptor type first, then reads the identity between two zero-time
// readiness checks. A PID descriptor polls readable once its process exits, so a process still live
// after the read is the one the read described.
func identifyDescriptor(fd int) (ProcessIdentity, error) {
	if _, ok, err := pidDescriptorFacts(fd); err != nil || !ok {
		return ProcessIdentity{}, notProcess(err)
	}
	if err := requireLiveDescriptor(fd); err != nil {
		return ProcessIdentity{}, err
	}
	facts, ok, err := pidDescriptorFacts(fd)
	if err != nil || !ok {
		return ProcessIdentity{}, notProcess(err)
	}
	identity, err := facts.identity()
	if err != nil {
		return ProcessIdentity{}, err
	}
	if err := requireLiveDescriptor(fd); err != nil {
		return ProcessIdentity{}, err
	}
	return identity, nil
}

func notProcess(err error) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: %w", ErrNotProcess, ErrInvalidMessage)
}

type descriptorFacts struct {
	pid   string
	nspid []string
}

// pidDescriptorFacts reads the Pid and NSpid fields of a descriptor's fdinfo. Only a PID descriptor
// has both fields.
func pidDescriptorFacts(fd int) (descriptorFacts, bool, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
	if err != nil {
		return descriptorFacts{}, false, err
	}
	var facts descriptorFacts
	var hasPID, hasNamespacePIDs bool
	for _, line := range strings.Split(string(raw), "\n") {
		field, value, _ := strings.Cut(line, ":")
		switch field {
		case "Pid":
			facts.pid, hasPID = strings.TrimSpace(value), true
		case "NSpid":
			facts.nspid, hasNamespacePIDs = strings.Fields(value), true
		}
	}
	return facts, hasPID && hasNamespacePIDs, nil
}

func (facts descriptorFacts) identity() (ProcessIdentity, error) {
	pid, err := strconv.Atoi(facts.pid)
	switch {
	case err != nil:
		return ProcessIdentity{}, fmt.Errorf("report descriptor PID %q: %w", facts.pid, ErrInvalidMessage)
	case pid == -1:
		return ProcessIdentity{}, fmt.Errorf("%w: reaped: %w", ErrProcessGone, ErrInvalidMessage)
	case pid <= 0:
		return ProcessIdentity{}, fmt.Errorf("report descriptor names a process outside this PID namespace: %w", ErrInvalidMessage)
	}
	identity := ProcessIdentity{PID: pid}
	for _, text := range facts.nspid {
		value, err := strconv.Atoi(text)
		if err != nil || value <= 0 {
			return ProcessIdentity{}, fmt.Errorf("report descriptor namespace PIDs %q: %w", facts.nspid, ErrInvalidMessage)
		}
		identity.NamespacePIDs = append(identity.NamespacePIDs, value)
	}
	if len(identity.NamespacePIDs) == 0 || identity.NamespacePIDs[0] != pid {
		return ProcessIdentity{}, fmt.Errorf("report descriptor namespace PIDs %q do not start at %d: %w", facts.nspid, pid, ErrInvalidMessage)
	}
	return identity, nil
}

// namespacePIDs reads a live process's PIDs, from this process's PID namespace inward, through a PID
// descriptor of its own. It uses the same descriptor facts as IdentifyProcess, so it needs no
// per-process /proc status field.
func namespacePIDs(pid int) ([]int, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return nil, fmt.Errorf("open process %d: %w", pid, err)
	}
	defer unix.Close(fd)
	identity, err := identifyDescriptor(fd)
	if err != nil {
		return nil, err
	}
	if identity.PID != pid {
		return nil, fmt.Errorf("process %d descriptor names PID %d: %w", pid, identity.PID, ErrInvalidMessage)
	}
	return identity.NamespacePIDs, nil
}

// parentPID reads a process's parent from this process's /proc.
func parentPID(pid int) (int, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	end := bytes.LastIndexByte(raw, ')')
	if end < 0 {
		return 0, fmt.Errorf("process %d status: %w", pid, ErrInvalidMessage)
	}
	fields := strings.Fields(string(raw[end+1:]))
	if len(fields) < 2 {
		return 0, fmt.Errorf("process %d status: %w", pid, ErrInvalidMessage)
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, fmt.Errorf("process %d parent %q: %w", pid, fields[1], ErrInvalidMessage)
	}
	return parent, nil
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
			return fmt.Errorf("%w: %w", ErrProcessGone, ErrInvalidMessage)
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
