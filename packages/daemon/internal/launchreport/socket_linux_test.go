//go:build linux

package launchreport

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	helperModeEnv       = "LAUNCHREPORT_TEST_HELPER"
	helperHopsEnv       = "LAUNCHREPORT_TEST_HOPS"
	helperChildrenEnv   = "LAUNCHREPORT_TEST_CHILDREN"
	helperExecutableEnv = "LAUNCHREPORT_TEST_EXECUTABLE"
	replyTimeout        = 10 * time.Second
)

// TestMain runs the report sender and its held children when the test binary starts itself.
func TestMain(m *testing.M) {
	switch os.Getenv(helperModeEnv) {
	case "reporter":
		os.Exit(runReporter())
	case "hold":
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestLaunchReportSocket(t *testing.T) {
	t.Run("credentials", testReportCredentials)
	t.Run("nested-pids", testReportNestedPIDs)
	t.Run("wrong-direct-child", testReportWrongDirectChild)
	t.Run("rights", testReportRights)
	t.Run("wrong-pidfd", testReportWrongDescriptor)
	t.Run("reaped-pidfd", testReportReapedDescriptor)
	t.Run("truncation", testReportTruncation)
	t.Run("fd-cleanup", testReportDescriptorCleanup)
	t.Run("zero-length", testReportZeroLength)
	t.Run("eof", testReportEOF)
	t.Run("end-shape", testReportEndShape)
	t.Run("bounded-drain", testReportBoundedDrain)
	t.Run("full-blocking-end", testReportFullBlockingEnd)
}

// testReportCredentials takes the sender from the kernel, across a user namespace, and the kernel
// refuses credentials that name another process.
func testReportCredentials(t *testing.T) {
	read, write := reportSocketFixture(t)
	r := startReporter(t, write, reporterOptions{children: 1, userNamespace: true})
	if r.pid != r.cmd.Process.Pid {
		t.Fatalf("precondition: the reporter shares this PID namespace, but reports PID %d for %d", r.pid, r.cmd.Process.Pid)
	}
	r.must("slot 0")
	message := receiveOne(t, read)
	if message.Kind != Slot || message.Value != int64(r.children[0]) || message.Process == nil {
		t.Fatalf("slot packet = %+v; want the reporter's child %d with its descriptor", message, r.children[0])
	}
	want := Sender{PID: r.cmd.Process.Pid, UID: os.Getuid(), GID: os.Getgid()}
	if message.Sender != want {
		t.Fatalf("kernel sender = %+v; want %+v", message.Sender, want)
	}
	if err := r.do("forge"); err == nil || err.Error() != unix.EPERM.Error() {
		t.Fatalf("explicit credentials naming the parent process: %v; want the kernel's refusal", err)
	}
	expectQuiet(t, read)
	r.must(fmt.Sprintf("send %d 0 none", Commit))
	if commit := receiveOne(t, read); commit.Kind != Commit || commit.Sender != want {
		t.Fatalf("commit after the refused forgery = %+v; want sender %+v", commit, want)
	}
}

// testReportNestedPIDs checks a sender two PID namespaces below the receiver: the descriptor's PID
// at the sender's depth must equal the PID the sender reported.
func testReportNestedPIDs(t *testing.T) {
	read, write := reportSocketFixture(t)
	r := startReporter(t, write, reporterOptions{children: 1, hops: 2})
	r.must("slot 0")
	message := receiveOne(t, read)
	senderPIDs := descriptorNamespacePIDs(t, message.Sender.PID)
	if len(senderPIDs) != 3 || senderPIDs[2] != r.pid || statusParentPID(t, message.Sender.PID) != r.cmd.Process.Pid {
		t.Fatalf("precondition: sender %d has namespace PIDs %v; want three levels ending at %d under the reporter %d",
			message.Sender.PID, senderPIDs, r.pid, r.cmd.Process.Pid)
	}
	identity, err := ReportedChild(message)
	if err != nil {
		t.Fatalf("nested direct child %d: %v", r.children[0], err)
	}
	if identity.PID == r.children[0] || len(identity.NamespacePIDs) != 3 || identity.NamespacePIDs[0] != identity.PID ||
		identity.NamespacePIDs[2] != r.children[0] {
		t.Fatalf("nested identity = %+v; want three levels ending at the reported PID %d", identity, r.children[0])
	}
	r.must(fmt.Sprintf("send %d %d 0", Slot, identity.PID))
	if _, err := ReportedChild(receiveOne(t, read)); !errors.Is(err, ErrWrongProcess) || !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("a slot naming the receiver's PID %d instead of the sender's: %v", identity.PID, err)
	}
}

// testReportWrongDirectChild refuses a live descriptor for another process of the same sender.
func testReportWrongDirectChild(t *testing.T) {
	read, write := reportSocketFixture(t)
	r := startReporter(t, write, reporterOptions{children: 2})
	for index, pid := range r.children {
		r.must(fmt.Sprintf("slot %d", index))
		if identity, err := ReportedChild(receiveOne(t, read)); err != nil || identity.PID != pid {
			t.Fatalf("direct child %d: %+v, %v", pid, identity, err)
		}
	}
	for _, kind := range []Kind{Slot, Prepare} {
		r.must(fmt.Sprintf("send %d %d 1", kind, r.children[0]))
		message := receiveOne(t, read)
		if _, err := ReportedChild(message); !errors.Is(err, ErrWrongProcess) || !errors.Is(err, ErrInvalidMessage) {
			t.Fatalf("kind %d named child %d with child %d's descriptor: %v", kind, r.children[0], r.children[1], err)
		}
	}
	r.must("slot-parent")
	message := receiveOne(t, read)
	if message.Value != int64(os.Getpid()) {
		t.Fatalf("precondition: the reporter named %d, not this process %d", message.Value, os.Getpid())
	}
	if _, err := ReportedChild(message); !errors.Is(err, ErrWrongProcess) {
		t.Fatalf("a live process that is not the sender's child: %v", err)
	}
}

// testReportRights requires one descriptor for Slot and Prepare and none for Arm and Commit, at both ends.
func testReportRights(t *testing.T) {
	read, write := reportSocketFixture(t)
	pid := int64(os.Getpid())
	self := openPidfd(t, os.Getpid())
	for _, bad := range []struct {
		kind    Kind
		value   int64
		process *os.File
	}{{Commit, 0, self}, {Arm, 1, self}, {Slot, pid, nil}, {Prepare, pid, nil}} {
		if err := Send(write, bad.kind, bad.value, bad.process); !errors.Is(err, ErrInvalidMessage) {
			t.Fatalf("Send kind %d with descriptor %t: %v", bad.kind, bad.process != nil, err)
		}
	}
	expectQuiet(t, read)
	selfFD := fdOf(t, self)
	for _, bad := range []struct {
		name  string
		kind  Kind
		value int64
		count int
	}{
		{"slot without a descriptor", Slot, pid, 0},
		{"slot with two descriptors", Slot, pid, 2},
		{"prepare with three descriptors", Prepare, pid, 3},
		{"commit with a descriptor", Commit, 0, 1},
		{"arm with a descriptor", Arm, 1, 1},
	} {
		sendRaw(t, write, reportPacket(bad.kind, bad.value), repeatFD(selfFD, bad.count)...)
		message, err := Receive(read, time.Now().Add(replyTimeout))
		if message.Process != nil {
			_ = message.Process.Close()
		}
		if !errors.Is(err, ErrInvalidMessage) || message.Process != nil || message.Sender.PID != os.Getpid() {
			t.Fatalf("%s: %+v, %v; want a refusal that keeps the kernel sender", bad.name, message, err)
		}
	}
	if err := Send(write, Prepare, pid, self); err != nil {
		t.Fatal(err)
	}
	message := receiveOne(t, read)
	if message.Kind != Prepare || message.Process == nil {
		t.Fatalf("valid prepare = %+v", message)
	}
	flags, err := unix.FcntlInt(uintptr(fdOf(t, message.Process)), unix.F_GETFD, 0)
	if err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("received descriptor flags = %#x, %v; want close-on-exec", flags, err)
	}
	if identity, err := IdentifyProcess(message.Process); err != nil || identity.PID != os.Getpid() {
		t.Fatalf("received descriptor identity = %+v, %v", identity, err)
	}
	if err := Send(write, Commit, 0, nil); err != nil {
		t.Fatal(err)
	}
	if next := receiveOne(t, read); next.Kind != Commit || next.Process != nil {
		t.Fatalf("stream after the refusals = %+v", next)
	}
}

// testReportWrongDescriptor refuses descriptors that are not PID descriptors, including handles on a
// live sibling's /proc directory, as the wrong type.
func testReportWrongDescriptor(t *testing.T) {
	read, write := reportSocketFixture(t)
	r := startReporter(t, write, reporterOptions{children: 1})
	sibling := r.children[0]
	directory, err := os.Open(fmt.Sprintf("/proc/%d", sibling))
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	pathFD, err := unix.Open(fmt.Sprintf("/proc/%d", sibling), unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pathFD)
	pipeRead, _ := testPipe(t)
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	otherReceiver, _ := reportSocketFixture(t)
	for _, wrong := range []struct {
		name string
		fd   int
	}{
		{"process directory", fdOf(t, directory)},
		{"process path", pathFD},
		{"pipe", fdOf(t, pipeRead)},
		{"null device", fdOf(t, null)},
		{"report socket", fdOf(t, otherReceiver)},
	} {
		sendRaw(t, write, reportPacket(Slot, int64(sibling)), wrong.fd)
		message := receiveOne(t, read)
		if _, err := IdentifyProcess(message.Process); !errors.Is(err, ErrNotProcess) || !errors.Is(err, ErrInvalidMessage) {
			t.Fatalf("%s identified as a process: %v", wrong.name, err)
		}
		if _, err := ReportedChild(message); !errors.Is(err, ErrNotProcess) {
			t.Fatalf("%s accepted as the reported child: %v", wrong.name, err)
		}
	}
	r.must("slot 0")
	if identity, err := ReportedChild(receiveOne(t, read)); err != nil || identity.PID != sibling {
		t.Fatalf("the live sibling's own descriptor: %+v, %v", identity, err)
	}
}

// testReportReapedDescriptor refuses descriptors for exited and reaped processes while a sibling stays live.
func testReportReapedDescriptor(t *testing.T) {
	read, write := reportSocketFixture(t)
	r := startReporter(t, write, reporterOptions{children: 3})
	messages := make([]Message, len(r.children))
	for index := range messages {
		r.must(fmt.Sprintf("slot %d", index))
		messages[index] = receiveOne(t, read)
		if identity, err := ReportedChild(messages[index]); err != nil || identity.PID != r.children[index] {
			t.Fatalf("live child %d: %+v, %v", r.children[index], identity, err)
		}
	}
	requireSibling := func(stage string) {
		t.Helper()
		if identity, err := ReportedChild(messages[2]); err != nil || identity.PID != r.children[2] {
			t.Fatalf("%s: the live sibling %d = %+v, %v", stage, r.children[2], identity, err)
		}
	}
	requireGone := func(stage string, message Message) {
		t.Helper()
		if _, err := IdentifyProcess(message.Process); !errors.Is(err, ErrProcessGone) || !errors.Is(err, ErrInvalidMessage) {
			t.Fatalf("%s: identity = %v; want the process gone", stage, err)
		}
		if _, err := ReportedChild(message); !errors.Is(err, ErrProcessGone) {
			t.Fatalf("%s: reported child = %v; want the process gone", stage, err)
		}
	}
	r.must("exit 0")
	if pid := descriptorPID(t, messages[0].Process); pid != r.children[0] {
		t.Fatalf("precondition: an exited, unreaped child keeps PID %d in its descriptor; fdinfo shows %d", r.children[0], pid)
	}
	requireGone("exited", messages[0])
	requireSibling("after the exit")
	r.must("reap 0")
	if pid := descriptorPID(t, messages[0].Process); pid != -1 {
		t.Fatalf("precondition: a reaped child's descriptor shows PID -1; fdinfo shows %d", pid)
	}
	requireGone("reaped", messages[0])
	requireSibling("after the reap")
	r.must("slot 1")
	r.must("reap 1")
	requireGone("reaped while queued", receiveOne(t, read))
	requireSibling("after the queued reap")
}

// testReportTruncation refuses records cut by the kernel and keeps the next record intact.
func testReportTruncation(t *testing.T) {
	read, write := reportSocketFixture(t)
	pid := int64(os.Getpid())
	selfFD := fdOf(t, openPidfd(t, os.Getpid()))
	for _, bad := range []struct {
		name        string
		data        []byte
		descriptors []int
	}{
		{"oversized record", append(reportPacket(Commit, 0), reportPacket(Commit, 0)...), nil},
		{"oversized record with a descriptor", append(reportPacket(Slot, pid), make([]byte, 16)...), []int{selfFD}},
		{"short record", reportPacket(Commit, 0)[:8], nil},
		{"truncated control data", reportPacket(Slot, pid), repeatFD(selfFD, 8)},
	} {
		sendRaw(t, write, bad.data, bad.descriptors...)
		message, err := Receive(read, time.Now().Add(replyTimeout))
		if message.Process != nil {
			_ = message.Process.Close()
		}
		if !errors.Is(err, ErrInvalidMessage) || message.Process != nil || message.Sender.PID != os.Getpid() {
			t.Fatalf("%s: %+v, %v; want a refusal", bad.name, message, err)
		}
		if err := Send(write, Arm, 7, nil); err != nil {
			t.Fatal(err)
		}
		if next := receiveOne(t, read); next.Kind != Arm || next.Value != 7 {
			t.Fatalf("%s: the next record = %+v", bad.name, next)
		}
	}
}

// testReportDescriptorCleanup closes every received descriptor on each refusal and keeps none itself.
func testReportDescriptorCleanup(t *testing.T) {
	read, write := reportSocketFixture(t)
	pid := int64(os.Getpid())
	wrongProtocol := reportPacket(Slot, pid)
	wrongProtocol[3] = 2
	padding := reportPacket(Slot, pid)
	padding[5] = 1
	for _, bad := range []struct {
		name  string
		data  []byte
		count int
	}{
		{"wrong protocol", wrongProtocol, 1},
		{"nonzero padding", padding, 1},
		{"unknown kind", reportPacket(Kind(9), pid), 1},
		{"invalid value", reportPacket(Slot, 0), 1},
		{"commit with a descriptor", reportPacket(Commit, 0), 1},
		{"excess descriptors", reportPacket(Slot, pid), 2},
		{"oversized record", append(reportPacket(Slot, pid), 0), 1},
		{"truncated control data", reportPacket(Slot, pid), 12},
	} {
		pipeRead, pipeWrite := testPipe(t)
		sendRaw(t, write, bad.data, repeatFD(fdOf(t, pipeRead), bad.count)...)
		_ = pipeRead.Close()
		message, err := Receive(read, time.Now().Add(replyTimeout))
		if err == nil || message.Process != nil {
			if message.Process != nil {
				_ = message.Process.Close()
			}
			t.Fatalf("%s: accepted %+v, %v", bad.name, message, err)
		}
		if _, err := pipeWrite.Write([]byte{1}); !errors.Is(err, syscall.EPIPE) {
			t.Fatalf("%s: a received descriptor stayed open: write = %v", bad.name, err)
		}
	}
	for _, endpoint := range []struct {
		name string
		kind int
	}{{"pipe", -1}, {"stream socket", unix.SOCK_STREAM}} {
		var ends [2]int
		var err error
		if endpoint.kind < 0 {
			err = unix.Pipe2(ends[:], unix.O_CLOEXEC)
		} else {
			ends, err = unix.Socketpair(unix.AF_UNIX, endpoint.kind|unix.SOCK_CLOEXEC, 0)
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := WireSlot(ends[0]); !errors.Is(err, ErrInvalidMessage) {
			t.Fatalf("WireSlot accepted a %s: %v", endpoint.name, err)
		}
		_, err = unix.SendmsgN(ends[1], []byte{1}, nil, nil, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
		if endpoint.kind < 0 {
			_, err = unix.Write(ends[1], []byte{1})
		}
		_ = unix.Close(ends[1])
		if !errors.Is(err, unix.EPIPE) {
			t.Fatalf("WireSlot kept the refused %s open: write = %v", endpoint.name, err)
		}
	}
	before := openDescriptors(t)
	for range 8 {
		if err := SendSlot(write, os.Getpid()); err != nil {
			t.Fatal(err)
		}
		message, err := Receive(read, time.Now().Add(replyTimeout))
		if err != nil || message.Process == nil {
			t.Fatalf("valid slot: %+v, %v", message, err)
		}
		_ = message.Process.Close()
	}
	if after := openDescriptors(t); after != before {
		t.Fatalf("open descriptors went from %d to %d across sent and received slots", before, after)
	}
}

// testReportZeroLength refuses a zero-length record from a live sender, with the kernel's sender: it is
// not the end of the stream. gVisor queues no zero-length record, so there it has none to refuse.
func testReportZeroLength(t *testing.T) {
	read, write := reportSocketFixture(t)
	sendRaw(t, write, nil)
	if !queued(t, read) {
		t.Skip("this kernel queued no zero-length record (gVisor queues none), so there is none to refuse")
	}
	message, err := Receive(read, time.Now().Add(replyTimeout))
	if errors.Is(err, io.EOF) || !errors.Is(err, ErrInvalidMessage) || message.Sender.PID != os.Getpid() {
		t.Fatalf("zero-length record = %+v, %v; want a refusal with the kernel sender", message, err)
	}
	expectQuiet(t, read)
}

// testReportEOF ends the stream after its queued records, once every sender copy is closed.
func testReportEOF(t *testing.T) {
	read, write := reportSocketFixture(t)
	r := startReporter(t, write, reporterOptions{})
	r.must(fmt.Sprintf("send %d 0 none", Commit))
	_ = write.Close()
	if message := receiveOne(t, read); message.Kind != Commit || message.Sender.PID != r.cmd.Process.Pid {
		t.Fatalf("queued record before the end = %+v", message)
	}
	expectQuiet(t, read)
	r.stop()
	for attempt := range 2 {
		if message, err := Receive(read, time.Now().Add(replyTimeout)); !errors.Is(err, io.EOF) {
			t.Fatalf("receive %d after every sender closed = %+v, %v; want EOF", attempt, message, err)
		}
	}
}

// testReportEndShape reads the end of the stream from what each kernel attaches to its empty read: no
// control message on Linux, and credentials of PID 0 with the overflow user and group on gVisor. An
// empty read that names a sender, or that comes while a sender may still write, is not the end.
func testReportEndShape(t *testing.T) {
	noProcess := unix.UnixCredentials(&unix.Ucred{Pid: 0, Uid: 65534, Gid: 65534})
	sender := unix.UnixCredentials(&unix.Ucred{Pid: int32(os.Getpid()), Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())})
	for _, row := range []struct {
		name    string
		control []byte
		end     bool
	}{
		{"no control message", nil, true},
		{"credentials of no process", noProcess, true},
		{"the sender's credentials", sender, false},
		{"credentials of no process and a descriptor", append(append([]byte{}, noProcess...), unix.UnixRights(0)...), false},
		{"a descriptor alone", unix.UnixRights(0), false},
		{"a short control message", noProcess[:8], false},
	} {
		if got := namesNoSender(row.control); got != row.end {
			t.Errorf("%s: names no sender = %t, want %t", row.name, got, row.end)
		}
	}
	read, write := reportSocketFixture(t)
	if sendersShut(fdOf(t, read)) {
		t.Fatal("the stream reads as shut while its sender is open")
	}
	_ = write.Close()
	if !sendersShut(fdOf(t, read)) {
		t.Fatal("the stream reads as open after its one sender closed")
	}
}

// queued reports whether the receiving end holds a record, without reading it or waiting.
func queued(t *testing.T, receiver *os.File) bool {
	t.Helper()
	poll := []unix.PollFd{{Fd: int32(fdOf(t, receiver)), Events: unix.POLLIN}}
	n, err := unix.Poll(poll, 0)
	if err != nil {
		t.Fatal(err)
	}
	return n == 1 && poll[0].Revents&unix.POLLIN != 0
}

// testReportBoundedDrain drains a mixed queue in order and then stops at its bound on an empty, open stream.
func testReportBoundedDrain(t *testing.T) {
	read, write := reportSocketFixture(t)
	r := startReporter(t, write, reporterOptions{children: 2})
	now, err := MonotonicNow()
	if err != nil {
		t.Fatal(err)
	}
	malformed := reportPacket(Prepare, int64(os.Getpid()))
	malformed[0] = 'X'
	r.must("slot 0")
	r.must(fmt.Sprintf("send %d %d none", Arm, now))
	sendRaw(t, write, malformed)
	r.must(fmt.Sprintf("send %d %d 1", Prepare, r.children[1]))
	r.must(fmt.Sprintf("send %d 0 none", Commit))
	reporter := r.cmd.Process.Pid
	expected := []struct {
		kind   Kind
		sender int
		child  int
	}{{Slot, reporter, r.children[0]}, {Arm, reporter, 0}, {0, os.Getpid(), 0}, {Prepare, reporter, r.children[1]}, {Commit, reporter, 0}}
	bound := time.Now().Add(replyTimeout)
	for index, want := range expected {
		message, err := Receive(read, bound)
		if message.Process != nil {
			t.Cleanup(func() { _ = message.Process.Close() })
		}
		if message.Sender.PID != want.sender {
			t.Fatalf("record %d sender = %+v; want %d", index, message.Sender, want.sender)
		}
		if want.kind == 0 {
			if !errors.Is(err, ErrInvalidMessage) {
				t.Fatalf("record %d = %+v, %v; want the malformed record refused", index, message, err)
			}
			continue
		}
		if err != nil || message.Kind != want.kind {
			t.Fatalf("record %d = %+v, %v; want kind %d", index, message, err, want.kind)
		}
		if want.child != 0 {
			if identity, err := ReportedChild(message); err != nil || identity.PID != want.child {
				t.Fatalf("record %d child = %+v, %v; want %d", index, identity, err, want.child)
			}
		}
	}
	const wait = 100 * time.Millisecond
	started := time.Now()
	result := make(chan error, 1)
	go func() {
		message, err := Receive(read, started.Add(wait))
		if message.Process != nil {
			_ = message.Process.Close()
		}
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("receive on an empty, open stream = %v; want its deadline", err)
		}
		t.Logf("empty open stream ended at its %v bound after %v", wait, time.Since(started))
	case <-time.After(wait + 5*time.Second):
		_ = write.Close()
		r.stop()
		select {
		case err := <-result:
			t.Fatalf("receive on an empty, open stream blocked past its %v bound; it returned only after the stream ended: %v", wait, err)
		case <-time.After(replyTimeout):
			t.Fatalf("receive stayed blocked after the stream ended")
		}
	}
	r.must(fmt.Sprintf("send %d 0 none", Commit))
	if message := receiveOne(t, read); message.Kind != Commit || message.Sender.PID != reporter {
		t.Fatalf("record after the bounded wait = %+v", message)
	}
}

// testReportFullBlockingEnd gives Send a blocking descriptor on a full queue. Send must not wait.
func testReportFullBlockingEnd(t *testing.T) {
	read, write := reportSocketFixture(t)
	if err := withFD(write, func(fd int) error { return unix.SetNonblock(fd, false) }); err != nil {
		t.Fatal(err)
	}
	if flags := statusFlags(t, write); flags&unix.O_NONBLOCK != 0 {
		t.Fatalf("the row's sending end is still nonblocking: %#x", flags)
	}
	if flags := statusFlags(t, read); flags&unix.O_NONBLOCK == 0 {
		t.Fatalf("the receiving end lost O_NONBLOCK: %#x", flags)
	}
	queued := 0
	for saturated := false; !saturated; {
		err := withFD(write, func(fd int) error {
			_, err := unix.SendmsgN(fd, []byte{0}, nil, nil, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
			return err
		})
		switch {
		case errors.Is(err, unix.EAGAIN):
			saturated = true
		case err != nil:
			t.Fatal(err)
		default:
			queued++
		}
		if queued > 1<<20 {
			t.Fatal("the kernel never reported a full queue")
		}
	}
	if queued == 0 {
		t.Fatal("the kernel refused the first filler record")
	}
	const observe = 500 * time.Millisecond
	result := make(chan error, 1)
	go func() { result <- Send(write, Commit, 0, nil) }()
	var sendErr error
	blocked := false
	select {
	case sendErr = <-result:
	case <-time.After(observe):
		blocked = true
	}
	drained := drainRaw(t, read)
	if blocked {
		select {
		case sendErr = <-result:
		case <-time.After(replyTimeout):
			_ = read.Close()
			<-result
			t.Fatal("the report send stayed blocked after the queue drained")
		}
		drained += drainRaw(t, read)
	}
	if err := Send(write, Commit, 0, nil); err != nil {
		t.Fatalf("send after the drain: %v", err)
	}
	if message := receiveOne(t, read); message.Kind != Commit || message.Sender.PID != os.Getpid() {
		t.Fatalf("record after the drain = %+v", message)
	}
	if blocked {
		t.Fatalf("report send blocked on a full queue behind a blocking descriptor for %v; it finished only after the drain (%v; %d of %d filler records drained)",
			observe, sendErr, drained, queued)
	}
	if !errors.Is(sendErr, unix.EAGAIN) {
		t.Fatalf("send on a full queue = %v; want EAGAIN", sendErr)
	}
	if drained != queued {
		t.Fatalf("the refused send left a record: drained %d, queued %d", drained, queued)
	}
	t.Logf("kernel queue saturated after %d raw records; send returned %v", queued, sendErr)
}

type reporterOptions struct {
	children      int
	hops          int  // PID namespaces between this test and the sending reporter
	userNamespace bool // start the first reporter in a new user namespace
}

// reporter is a child test process that sends reports on an inherited endpoint, one command at a time.
type reporter struct {
	t        *testing.T
	cmd      *exec.Cmd
	commands io.WriteCloser
	replies  chan string
	stderr   *lockedBuffer
	pid      int   // the sending reporter's PID in its own namespace
	children []int // its held children's PIDs in that namespace
	stopOnce sync.Once
}

func startReporter(t *testing.T, sender *os.File, options reporterOptions) *reporter {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable)
	cmd.Env = append(os.Environ(),
		helperModeEnv+"=reporter",
		helperHopsEnv+"="+strconv.Itoa(max(options.hops-1, 0)),
		helperChildrenEnv+"="+strconv.Itoa(options.children),
		helperExecutableEnv+"="+executable)
	cmd.ExtraFiles = []*os.File{sender}
	if options.userNamespace || options.hops > 0 {
		attr := &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		}
		if options.hops > 0 {
			attr.Cloneflags |= syscall.CLONE_NEWPID
		}
		cmd.SysProcAttr = attr
	}
	commands, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	replies, replyWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &lockedBuffer{}
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = replyWriter, stderr, 5*time.Second
	err = cmd.Start()
	_ = replyWriter.Close()
	if err != nil {
		_ = replies.Close()
		t.Fatalf("start reporter: %v", err)
	}
	r := &reporter{t: t, cmd: cmd, commands: commands, replies: make(chan string, 16), stderr: stderr}
	go func() {
		defer close(r.replies)
		defer replies.Close()
		lines := bufio.NewScanner(replies)
		for lines.Scan() {
			r.replies <- lines.Text()
		}
	}()
	t.Cleanup(r.stop)
	ready := strings.Fields(r.reply("start"))
	if len(ready) != options.children+2 || ready[0] != "ready" {
		t.Fatalf("reporter ready line %q", ready)
	}
	for index, text := range ready[1:] {
		pid, err := strconv.Atoi(text)
		if err != nil || pid <= 0 {
			t.Fatalf("reporter ready line %q", ready)
		}
		if index == 0 {
			r.pid = pid
		} else {
			r.children = append(r.children, pid)
		}
	}
	return r
}

func (r *reporter) reply(command string) string {
	r.t.Helper()
	select {
	case line, ok := <-r.replies:
		if !ok {
			r.t.Fatalf("reporter ended before answering %q; stderr: %s", command, r.stderr)
		}
		return line
	case <-time.After(replyTimeout):
		r.t.Fatalf("reporter did not answer %q within %v; stderr: %s", command, replyTimeout, r.stderr)
	}
	return ""
}

func (r *reporter) do(command string) error {
	r.t.Helper()
	if _, err := io.WriteString(r.commands, command+"\n"); err != nil {
		r.t.Fatalf("reporter command %q: %v; stderr: %s", command, err, r.stderr)
	}
	line := r.reply(command)
	if line == "ok" {
		return nil
	}
	text, ok := strings.CutPrefix(line, "err ")
	if !ok {
		r.t.Fatalf("reporter answered %q with %q", command, line)
	}
	return errors.New(text)
}

func (r *reporter) must(command string) {
	r.t.Helper()
	if err := r.do(command); err != nil {
		r.t.Fatalf("reporter %q: %v", command, err)
	}
}

func (r *reporter) stop() {
	r.stopOnce.Do(func() {
		_ = r.commands.Close()
		done := make(chan error, 1)
		go func() { done <- r.cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				r.t.Errorf("reporter exit: %v; stderr: %s", err, r.stderr)
			}
		case <-time.After(replyTimeout):
			_ = r.cmd.Process.Kill()
			<-done
			r.t.Errorf("reporter did not exit; stderr: %s", r.stderr)
		}
	})
}

// runReporter sends reports on inherited descriptor 3 as its commands on standard input direct. With
// hops left, it starts the next reporter in a new PID namespace and waits for it instead.
func runReporter() int {
	executable := os.Getenv(helperExecutableEnv)
	if hops, _ := strconv.Atoi(os.Getenv(helperHopsEnv)); hops > 0 {
		next := exec.Command(executable)
		next.Env = append(os.Environ(), helperHopsEnv+"="+strconv.Itoa(hops-1))
		next.Stdin, next.Stdout, next.Stderr = os.Stdin, os.Stdout, os.Stderr
		next.ExtraFiles = []*os.File{os.NewFile(3, "launch-report-sender")}
		next.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWPID}
		if err := next.Run(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "nested reporter: %v\n", err)
			return 1
		}
		return 0
	}
	endpoint, err := WireSlot(3)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "reporter endpoint: %v\n", err)
		return 1
	}
	defer endpoint.Close()
	count, _ := strconv.Atoi(os.Getenv(helperChildrenEnv))
	var children []*heldChild
	defer func() {
		for _, child := range children {
			_ = child.reap()
		}
	}()
	ready := []string{"ready", strconv.Itoa(os.Getpid())}
	for range count {
		child, err := startHeldChild(executable)
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "held child: %v\n", err)
			return 1
		}
		children = append(children, child)
		ready = append(ready, strconv.Itoa(child.cmd.Process.Pid))
	}
	fmt.Println(strings.Join(ready, " "))
	commands := bufio.NewScanner(os.Stdin)
	for commands.Scan() {
		if err := runReporterCommand(endpoint, children, strings.Fields(commands.Text())); err != nil {
			fmt.Printf("err %v\n", err)
		} else {
			fmt.Println("ok")
		}
	}
	return 0
}

func runReporterCommand(endpoint *os.File, children []*heldChild, args []string) error {
	child := func(text string) (*heldChild, error) {
		index, err := strconv.Atoi(text)
		if err != nil || index < 0 || index >= len(children) {
			return nil, fmt.Errorf("no held child %q", text)
		}
		return children[index], nil
	}
	switch {
	case len(args) == 2 && args[0] == "slot":
		held, err := child(args[1])
		if err != nil {
			return err
		}
		return SendSlot(endpoint, held.cmd.Process.Pid)
	case len(args) == 1 && args[0] == "slot-parent":
		return SendSlot(endpoint, os.Getppid())
	case len(args) == 4 && args[0] == "send":
		kind, kindErr := strconv.Atoi(args[1])
		value, valueErr := strconv.ParseInt(args[2], 10, 64)
		if err := errors.Join(kindErr, valueErr); err != nil {
			return err
		}
		var process *os.File
		if args[3] != "none" {
			held, err := child(args[3])
			if err != nil {
				return err
			}
			process = held.process
		}
		return Send(endpoint, Kind(kind), value, process)
	case len(args) == 1 && args[0] == "forge":
		credentials := unix.Ucred{Pid: int32(os.Getppid()), Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())}
		return withFD(endpoint, func(fd int) error {
			_, err := unix.SendmsgN(fd, reportPacket(Commit, 0), unix.UnixCredentials(&credentials), nil, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
			return err
		})
	case len(args) == 2 && args[0] == "exit":
		held, err := child(args[1])
		if err != nil {
			return err
		}
		return held.exit()
	case len(args) == 2 && args[0] == "reap":
		held, err := child(args[1])
		if err != nil {
			return err
		}
		return held.reap()
	}
	return fmt.Errorf("unknown reporter command %q", args)
}

// heldChild waits on standard input until its reporter releases it.
type heldChild struct {
	cmd     *exec.Cmd
	release io.WriteCloser
	process *os.File // PID descriptor opened while the child was live
	reaped  bool
}

func startHeldChild(executable string) (*heldChild, error) {
	cmd := exec.Command(executable)
	cmd.Env = append(os.Environ(), helperModeEnv+"=hold")
	cmd.Stderr = os.Stderr
	release, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	fd, err := unix.PidfdOpen(cmd.Process.Pid, 0)
	if err != nil {
		_ = release.Close()
		_ = cmd.Wait()
		return nil, err
	}
	return &heldChild{cmd: cmd, release: release, process: os.NewFile(uintptr(fd), "held-child")}, nil
}

// exit releases the child and waits until its descriptor reports the exit, without reaping it.
func (c *heldChild) exit() error {
	_ = c.release.Close()
	return withFD(c.process, func(fd int) error {
		deadline := time.Now().Add(replyTimeout)
		for time.Now().Before(deadline) {
			n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 100)
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if err != nil || n > 0 {
				return err
			}
		}
		return errors.New("held child did not exit")
	})
}

func (c *heldChild) reap() error {
	if c.reaped {
		return nil
	}
	c.reaped = true
	_ = c.release.Close()
	_ = c.process.Close()
	return c.cmd.Wait()
}

type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func reportSocketFixture(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	read, write, err := Socketpair()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = read.Close(); _ = write.Close() })
	return read, write
}

func receiveOne(t *testing.T, receiver *os.File) Message {
	t.Helper()
	message, err := Receive(receiver, time.Now().Add(replyTimeout))
	if message.Process != nil {
		t.Cleanup(func() { _ = message.Process.Close() })
	}
	if err != nil {
		t.Fatalf("receive: %+v, %v", message, err)
	}
	return message
}

// reportPacket builds a wire record independently of Send.
func reportPacket(kind Kind, value int64) []byte {
	packet := make([]byte, 16)
	copy(packet, "LGR\x01")
	packet[4] = byte(kind)
	binary.LittleEndian.PutUint64(packet[8:], uint64(value))
	return packet
}

// sendRaw writes one record on the sending end without Send's checks.
func sendRaw(t *testing.T, sender *os.File, data []byte, descriptors ...int) {
	t.Helper()
	var control []byte
	if len(descriptors) > 0 {
		control = unix.UnixRights(descriptors...)
	}
	err := withFD(sender, func(fd int) error {
		_, err := unix.SendmsgN(fd, data, control, nil, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
		return err
	})
	if err != nil {
		t.Fatalf("raw send: %v", err)
	}
}

// expectQuiet requires an empty, open stream without consuming anything.
func expectQuiet(t *testing.T, receiver *os.File) {
	t.Helper()
	var data [32]byte
	err := withFD(receiver, func(fd int) error {
		_, _, _, _, err := unix.Recvmsg(fd, data[:], nil, unix.MSG_PEEK|unix.MSG_DONTWAIT)
		return err
	})
	if !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("expected an empty, open stream; peek = %v", err)
	}
}

// drainRaw consumes every queued record without Receive and counts them.
func drainRaw(t *testing.T, receiver *os.File) int {
	t.Helper()
	for count := 0; ; count++ {
		var data [64]byte
		var control [256]byte
		var size, controlSize int
		err := withFD(receiver, func(fd int) error {
			var err error
			size, controlSize, _, _, err = unix.Recvmsg(fd, data[:], control[:], unix.MSG_DONTWAIT|unix.MSG_CMSG_CLOEXEC)
			return err
		})
		if errors.Is(err, unix.EAGAIN) {
			return count
		}
		if err != nil {
			t.Fatalf("drain: %v", err)
		}
		if size == 0 && namesNoSender(control[:controlSize]) {
			t.Fatal("drain reached the end of the stream")
		}
	}
}

func openPidfd(t *testing.T, pid int) *os.File {
	t.Helper()
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(fd), "pidfd")
	t.Cleanup(func() { _ = file.Close() })
	return file
}

func testPipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = read.Close(); _ = write.Close() })
	return read, write
}

// fdOf returns a file's descriptor without changing its blocking mode, as File.Fd would.
func fdOf(t *testing.T, file *os.File) int {
	t.Helper()
	descriptor := -1
	if err := withFD(file, func(fd int) error { descriptor = fd; return nil }); err != nil {
		t.Fatal(err)
	}
	return descriptor
}

func repeatFD(fd, count int) []int {
	descriptors := make([]int, count)
	for index := range descriptors {
		descriptors[index] = fd
	}
	return descriptors
}

func statusFlags(t *testing.T, file *os.File) int {
	t.Helper()
	var flags int
	err := withFD(file, func(fd int) error {
		var err error
		flags, err = unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return flags
}

func openDescriptors(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

// descriptorPID reads the Pid field of a descriptor's fdinfo.
func descriptorPID(t *testing.T, file *os.File) int {
	t.Helper()
	text := procField(t, fmt.Sprintf("/proc/self/fdinfo/%d", fdOf(t, file)), "Pid")
	pid, err := strconv.Atoi(text)
	if err != nil {
		t.Fatalf("descriptor Pid %q: %v", text, err)
	}
	return pid
}

func statusParentPID(t *testing.T, pid int) int {
	t.Helper()
	text := procField(t, fmt.Sprintf("/proc/%d/status", pid), "PPid")
	parent, err := strconv.Atoi(text)
	if err != nil {
		t.Fatalf("process %d PPid %q: %v", pid, text, err)
	}
	return parent
}

// descriptorNamespacePIDs reads a live process's PIDs, from this process's PID namespace inward, from
// the NSpid field of a PID descriptor's fdinfo: gVisor's /proc/<pid>/status has no NSpid field.
func descriptorNamespacePIDs(t *testing.T, pid int) []int {
	t.Helper()
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatalf("open process %d: %v", pid, err)
	}
	defer unix.Close(fd)
	var pids []int
	for _, text := range strings.Fields(procField(t, fmt.Sprintf("/proc/self/fdinfo/%d", fd), "NSpid")) {
		nested, err := strconv.Atoi(text)
		if err != nil {
			t.Fatalf("process %d NSpid %q: %v", pid, text, err)
		}
		pids = append(pids, nested)
	}
	return pids
}

func procField(t *testing.T, path, field string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if value, ok := strings.CutPrefix(line, field+":"); ok {
			return strings.TrimSpace(value)
		}
	}
	t.Fatalf("%s has no %s field", path, field)
	return ""
}
