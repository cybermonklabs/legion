package tunnelconn

import (
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestIdleClosesAConnectionOnlyOnceNoByteCrossedItForTheLimit(t *testing.T) {
	t.Parallel()
	start := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	near, far := net.Pipe()
	t.Cleanup(func() { _ = near.Close(); _ = far.Close() })
	bounded := Idle(near, time.Minute, fake)

	fake.Advance(30 * time.Second)
	sent := make(chan error, 1)
	go func() {
		_, err := bounded.Write([]byte("x"))
		sent <- err
	}()
	one := make([]byte, 1)
	if _, err := io.ReadFull(far, one); err != nil {
		t.Fatalf("the byte written at 30 s did not cross: %v", err)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	fake.Advance(31 * time.Second)
	fake.AwaitArmedAt(t, "the window pushed out by the byte at 30 s", start.Add(90*time.Second))
	if err := far.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var timeout net.Error
	if _, err := far.Read(one); !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("61 s after the start and 31 s after the last byte, the connection answered %v, want it open", err)
	}

	if err := far.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	fake.Advance(29 * time.Second)
	if _, err := far.Read(one); !errors.Is(err, io.EOF) {
		t.Fatalf("a minute after the last byte, the far end read %v, want io.EOF: the limit closes the connection", err)
	}
}

func TestIdleOfZeroAnswersTheConnectionItself(t *testing.T) {
	t.Parallel()
	near, far := net.Pipe()
	t.Cleanup(func() { _ = near.Close(); _ = far.Close() })
	fake := clocktest.New(time.Now())
	if got := Idle(near, 0, fake); got != near {
		t.Fatalf("Idle with no limit answered %T, want the connection unchanged", got)
	}
	if n := fake.Arms(); n != 0 {
		t.Fatalf("Idle with no limit armed %d timers, want none", n)
	}
}

func TestAListenerHandsEachConnectionToAcceptUntilItCloses(t *testing.T) {
	t.Parallel()
	l := NewListener()
	near, far := net.Pipe()
	t.Cleanup(func() { _ = near.Close(); _ = far.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			t.Error(err)
		}
		accepted <- c
	}()
	if !l.Hand(near) {
		t.Fatal("an open listener refused a hand-over")
	}
	if got := <-accepted; got != near {
		t.Fatalf("Accept answered %v, want the connection handed", got)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("a second Close answered %v, want nil", err)
	}
	if l.Hand(far) {
		t.Fatal("a closed listener took a hand-over; its caller must own and close the connection")
	}
	if _, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Accept on a closed listener answered %v, want net.ErrClosed", err)
	}
}
