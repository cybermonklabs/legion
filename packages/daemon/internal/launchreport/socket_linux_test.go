//go:build linux

package launchreport

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestLaunchReportSocket(t *testing.T) {
	t.Run("kernel-sender-and-live-pidfd", func(t *testing.T) {
		read, write := reportSocketFixture(t)
		if err := SendSlot(write, os.Getpid()); err != nil {
			t.Fatal(err)
		}
		message, err := Receive(read, time.Now().Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if message.Process == nil {
			t.Fatal("the slot packet carries no process descriptor")
		}
		defer message.Process.Close()
		if message.Kind != Slot || message.Value != int64(os.Getpid()) ||
			message.Sender.PID != os.Getpid() || message.Sender.UID != os.Getuid() || message.Sender.GID != os.Getgid() {
			t.Fatalf("wrong kernel-identified slot: %+v", message)
		}
		identity, err := IdentifyProcess(message.Process)
		if err != nil || identity.PID != os.Getpid() || len(identity.NamespacePIDs) == 0 || identity.NamespacePIDs[0] != identity.PID {
			t.Fatalf("process descriptor identity = %+v, %v", identity, err)
		}
		flags, err := unix.FcntlInt(message.Process.Fd(), unix.F_GETFD, 0)
		if err != nil || flags&unix.FD_CLOEXEC == 0 {
			t.Fatalf("received descriptor flags = %#x, %v", flags, err)
		}
	})
	t.Run("wrong-and-reaped-descriptors", func(t *testing.T) {
		plain, err := os.Open("/dev/null")
		if err != nil {
			t.Fatal(err)
		}
		defer plain.Close()
		if _, err := IdentifyProcess(plain); err == nil {
			t.Fatal("ordinary file claims a live PID")
		}
		child := exec.Command("/bin/sh", "-c", "read answer")
		input, err := child.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = input.Close()
			if child.ProcessState == nil {
				_ = child.Wait()
			}
		}()
		read, write := reportSocketFixture(t)
		if err := SendSlot(write, child.Process.Pid); err != nil {
			t.Fatal(err)
		}
		message, err := Receive(read, time.Now().Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		defer message.Process.Close()
		if alive, err := IdentifyProcess(message.Process); err != nil || alive.PID != child.Process.Pid {
			t.Fatalf("waiting direct child: %+v %v", alive, err)
		}
		_, _ = io.WriteString(input, "ok\n")
		if err := child.Wait(); err != nil {
			t.Fatal(err)
		}
		if _, err := IdentifyProcess(message.Process); err == nil {
			t.Fatal("reaped child still claims identity")
		}
	})
	t.Run("excess-rights-are-closed", func(t *testing.T) {
		read, write := reportSocketFixture(t)
		for _, extra := range []int{1, 12} {
			pipeReader, pipeWriter, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			ends := make([]int, extra+1)
			for index := range ends {
				ends[index] = int(pipeReader.Fd())
			}
			wire := []byte{'L', 'G', 'R', 1, byte(Slot), 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0}
			if _, err := unix.SendmsgN(int(write.Fd()), wire, unix.UnixRights(ends...), nil, unix.MSG_DONTWAIT); err != nil {
				t.Fatal(err)
			}
			_ = pipeReader.Close()
			message, err := Receive(read, time.Now().Add(time.Second))
			if err == nil || message.Process != nil || message.Sender.PID != os.Getpid() {
				t.Errorf("bad rights must retain the sender and no open process descriptor: %+v, %v", message, err)
			}
			if _, err := unix.Write(int(pipeWriter.Fd()), []byte{1}); !errors.Is(err, unix.EPIPE) {
				t.Errorf("the receiver kept an extra descriptor: %v", err)
			}
			_ = pipeWriter.Close()
		}
		if err := Send(write, Commit, 0, nil); err != nil {
			t.Fatal(err)
		}
		if message, err := Receive(read, time.Now().Add(time.Second)); err != nil || message.Kind != Commit {
			t.Fatalf("receiver did not recover after refusing malformed records: %+v, %v", message, err)
		}
	})
	t.Run("full-blocking-socket", func(t *testing.T) {
		read, write := reportSocketFixture(t)
		fd := int(write.Fd())
		if err := unix.SetNonblock(fd, false); err != nil {
			t.Fatal(err)
		}
		flags, err := unix.FcntlInt(write.Fd(), unix.F_GETFL, 0)
		if err != nil || flags&unix.O_NONBLOCK != 0 {
			t.Fatalf("expected a blocking open-file description: %#x %v", flags, err)
		}
		queued := 0
		for ; queued < 16384; queued++ {
			_, err := unix.SendmsgN(fd, []byte{1}, nil, nil, unix.MSG_DONTWAIT)
			if errors.Is(err, unix.EAGAIN) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if queued == 0 || queued == 16384 {
			t.Fatalf("could not independently saturate the kernel queue: %d packets", queued)
		}
		out := make(chan error, 1)
		go func() { out <- Send(write, Commit, 0, nil) }()
		select {
		case err := <-out:
			if !errors.Is(err, unix.EAGAIN) {
				t.Fatalf("send on full queue returned %v", err)
			}
		case <-time.After(250 * time.Millisecond):
			var data [16]byte
			for range queued {
				_, _, _ = unix.Recvfrom(int(read.Fd()), data[:], unix.MSG_DONTWAIT)
			}
			select {
			case <-out:
			case <-time.After(time.Second):
				_ = read.Close()
				<-out
			}
			t.Fatal("report send blocked on a saturated descriptor")
		}
	})
	t.Run("deadline-and-eof", func(t *testing.T) {
		read, write := reportSocketFixture(t)
		if _, err := Receive(read, time.Now().Add(10*time.Millisecond)); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("empty socket deadline: %v", err)
		}
		_ = write.Close()
		if _, err := Receive(read, time.Now().Add(time.Second)); !errors.Is(err, io.EOF) {
			t.Fatalf("closed peer: %v", err)
		}
	})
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
