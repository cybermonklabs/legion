package main

import (
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The listener's line "listener: relay socket closed" (relaySocketClosedLine) is its own record of
// a close, logged once the close frame's write has returned (relaySocket.end): written says whether
// the frame was written, began is the moment the close began on the sockets' clock, and written_at
// is the wall-clock moment the write returned. The natslive rows of relay_socket_live_test.go read
// these fields from the listener binary's output and hold their timing promises to them
// (relayCloseLine), and an operator reads from them a close that was decided in time but written
// late, or never written. These two rows hold the fields in the socket replica's own process.

// A close whose frame is written logs written true, and began as the sockets' clock read at the
// close's start: the row's close frame write moves the rig's clock a second (closeWrites.during),
// so a began read after the write would be a second later than the moment the write began. The
// grace is an hour, so the move fires no grace. written_at is not before the moment the close read
// to build its write's deadline (write.origin). No span is asserted: each wait is bounded only by
// the test binary's deadline. Controls: began read after the close frame's write; written logged
// false; the row fails naming the field.
func TestARelaySocketsCloseLineRecordsAWrittenCloseFrame(t *testing.T) {
	t.Parallel()
	closes := newCloseWrites(func(clock *clocktest.Fake) { clock.Advance(time.Second) })
	rig := newRelaySocketRig(t, withCheckEvery(relaySocketPastTheBinary), withCloseGrace(time.Hour), withCloseWrites(closes))
	const session = "ses_edge_close_line_written"
	token := "access-token-of-a-socket-whose-close-is-written"
	rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), 2*relaySocketPastTheBinary, relaySocketProject))
	client := rig.openWithholdingItsAnswer(t, session, token)
	checks := rig.checksOf(t, client, session)
	rig.revoke(token)
	if code, text := checks.closeAt(t, checks.next, "the close at the first check after the revoke"); code != relaySocketCloseRefused || text != relaySocketReasonRefused {
		t.Fatalf("the socket closed %d %q, want %d %q", code, text, relaySocketCloseRefused, relaySocketReasonRefused)
	}
	write := closes.next(t, "the close frame's write", relaySocketCloseRefused, relaySocketReasonRefused)
	if write.err != nil {
		t.Fatalf("the close frame's write to a client that reads failed: %v", write.err)
	}
	line := awaitRelaySocketClosedLine(t, rig, session)
	if written, ok := line["written"].(bool); !ok || !written {
		t.Fatalf("the close line of a close frame that was written says written %v, want true: %v", line["written"], line)
	}
	if began := closeLineTime(t, line, "began"); !began.Equal(write.began) {
		t.Fatalf("the close line says the close began at %s, want the sockets' clock at the close's start, %s, before its frame's write moved it: %v",
			began.Format(time.RFC3339Nano), write.began.UTC().Format(time.RFC3339Nano), line)
	}
	if writtenAt := closeLineTime(t, line, "written_at"); writtenAt.Before(write.origin) {
		t.Fatalf("the close line says the close frame's write returned at %s, before the close read %s to build its deadline: %v",
			writtenAt.Format(time.RFC3339Nano), write.origin.UTC().Format(time.RFC3339Nano), line)
	}

	graceEnds := write.began.Add(time.Hour)
	rig.clock.AwaitArmedAt(t, "the close's grace, an hour past the close's start", graceEnds)
	ended := make(chan error, 1)
	go func() {
		_, err := client.conn.NetConn().Read(make([]byte, 1))
		ended <- err
	}()
	rig.clock.Set(graceEnds)
	if err := testwait.Receive(t, "the listener to drop the connection at the grace's end", ended); !errors.Is(err, io.EOF) {
		t.Fatalf("the connection at the grace's end read %v, want the listener's end of it (EOF)", err)
	}
}

// A close whose frame is never written logs written false, and a written_at not before the write's
// deadline: the socket's writer is held inside a data write at the gate (heldWrites), so the close
// frame waits for the same lock and fails at its deadline, the rig's short grace past the moment the
// close read (write.deadline), and the moment the write returned is at that deadline or after it.
// began is the sockets' clock at the close's start, which nothing moves while the write waits. No
// span is asserted: each wait is bounded only by the test binary's deadline. Controls: written
// logged true whatever the write returned; written_at read before the write; the row fails naming
// the field.
func TestARelaySocketsCloseLineRecordsAnUnwrittenCloseFrame(t *testing.T) {
	t.Parallel()
	// closeGrace is the rig's grace: the close frame's write deadline past the moment the close
	// read, short, since that write waits for the lock the held data write holds and fails at it.
	// No verdict reads how soon.
	const closeGrace = 100 * time.Millisecond
	closes := newCloseWrites(nil)
	held := &heldWrites{}
	rig := newRelaySocketRig(t, withWriteWait(relaySocketPastTheBinary), withCheckEvery(relaySocketPastTheBinary),
		withCloseGrace(closeGrace), withCloseWrites(closes), withHeldWrites(held))
	const session = "ses_edge_close_line_unwritten"
	token := "access-token-of-a-socket-whose-close-is-not-written"
	// The token outlives the second check, so no check reads it expired.
	rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), 3*relaySocketPastTheBinary, relaySocketProject))
	first := rig.clock.Now().Add(relaySocketPastTheBinary)
	conn, socket := rig.dialStalled(t, session, token)
	held.hold(t)
	flood(t, rig.owner.url, session, 1)
	held.waitHeld(t, "the socket's write of the frame to wait at the gate")

	rig.clock.AwaitArmedAt(t, "the socket's first check", first)
	rig.clock.Set(first)
	testwait.Until(t, "the first check's ping, pending behind the held data write", func() (bool, bool) {
		pinging := socket.pinging.Load()
		return pinging, pinging
	})
	rig.revoke(token)
	second := first.Add(relaySocketPastTheBinary)
	rig.clock.AwaitArmedAt(t, "the socket's second check, which reads the revoke", second)
	rig.clock.Set(second)

	write := closes.next(t, "the close frame's write, behind the held data write", relaySocketCloseRefused, relaySocketReasonRefused)
	var timedOut net.Error
	if !errors.As(write.err, &timedOut) || !timedOut.Timeout() {
		t.Fatalf("the close frame's write behind the held data write returned %v, want it to fail at its deadline", write.err)
	}
	line := awaitRelaySocketClosedLine(t, rig, session)
	if written, ok := line["written"].(bool); !ok || written {
		t.Fatalf("the close line of a close frame whose write failed (%v) says written %v, want false: %v", write.err, line["written"], line)
	}
	if began := closeLineTime(t, line, "began"); !began.Equal(write.began) {
		t.Fatalf("the close line says the close began at %s, want the sockets' clock at the close's start, %s: %v",
			began.Format(time.RFC3339Nano), write.began.UTC().Format(time.RFC3339Nano), line)
	}
	if writtenAt := closeLineTime(t, line, "written_at"); writtenAt.Before(write.deadline) {
		t.Fatalf("the close line says the close frame's write returned at %s, before its deadline %s, at which the write failed: %v",
			writtenAt.Format(time.RFC3339Nano), write.deadline.UTC().Format(time.RFC3339Nano), line)
	}

	ended := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, conn.NetConn())
		ended <- err
	}()
	if err := testwait.Receive(t, "the client's connection to end while the socket's data write waits at the gate", ended); err != nil {
		t.Fatalf("the client's connection ended with %v, want EOF", err)
	}
	held.release()
	testwait.Until(t, "the replica to give back the place of the socket whose held write failed on its closed connection", func() (int, bool) {
		holds := rig.holds(session)
		return holds, holds == 0
	})
}

// awaitRelaySocketClosedLine waits for the socket replica's close line for session, through
// testwait, and returns it.
func awaitRelaySocketClosedLine(t *testing.T, rig *relaySocketRig, session string) map[string]any {
	t.Helper()
	return testwait.Until(t, "the listener's line that the relay socket of "+session+" closed", func() (map[string]any, bool) {
		lines := edgeSessionLogLines(rig.logs.String(), "INFO", relaySocketClosedLine, session)
		if len(lines) == 0 {
			return nil, false
		}
		return lines[0], true
	})
}

// closeLineTime is the time the close line carries under key, failing the row when the line holds
// no such time.
func closeLineTime(t *testing.T, line map[string]any, key string) time.Time {
	t.Helper()
	text, _ := line[key].(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("the close line's %s is %q, which is no time: %v (%v)", key, line[key], err, line)
	}
	return at
}
