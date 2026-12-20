package main

// relay_socket_control_writes_test.go holds what the relay socket rows read of a socket's control
// writes: the recorder of each close and ping it writes, and the wait for one queued behind a held
// write.

import (
	"encoding/binary"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/internal/testwait"
)

// awaitControlWriteWaiting returns once a goroutine of the process waits in gorilla/websocket's
// WriteControl for its connection's write lock (blocked in its select), bounded only by the test
// binary's deadline: a close or a ping is then queued for that lock, so it is handed the lock the
// moment the write holding it lets go (a send on a channel a receiver waits on passes to that
// receiver). The wait comes only while the lock is held, so the row holds the socket's writer
// inside a write (heldWrites) before the close or the ping comes. The row's socket must be the
// only one of the process with a control frame to write.
func awaitControlWriteWaiting(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		for n == len(buf) {
			buf = make([]byte, 2*len(buf))
			n = runtime.Stack(buf, true)
		}
		for _, goroutine := range strings.Split(string(buf[:n]), "\n\n") {
			header, _, _ := strings.Cut(goroutine, "\n")
			if strings.Contains(header, "[select") && strings.Contains(goroutine, "gorilla/websocket.(*Conn).WriteControl(") {
				return header, true
			}
		}
		return "no goroutine waits in WriteControl", false
	})
}

// controlWrites records the closes relaySocket.end writes and the pings relaySocket.ping writes
// through relaySockets.writeControl (withControlWrites), not serve's direct attach-failure close.
// A row reads each recorded call as it is made: for each call it sends on calls what the call asks
// and the real time it was made, then passes the call on to gorilla, then sends the call's error on
// that call's own err. calls holds more calls than a row's socket makes, so no control write waits
// for the row to read it.
type controlWrites struct{ calls chan controlWrite }

// controlWrite is one control write a socket made.
type controlWrite struct {
	// kind is its message type, websocket.CloseMessage or websocket.PingMessage, and code a
	// close's code, 0 for a ping.
	kind, code int
	// origin is the real time the call was made, and deadline the deadline it was given.
	origin, deadline time.Time
	// err receives the call's error once gorilla has returned it.
	err chan error
}

func newControlWrites() *controlWrites { return &controlWrites{calls: make(chan controlWrite, 8)} }

// write is relaySockets.writeControl's: it records the call, makes it through gorilla, and
// records its error.
func (rec *controlWrites) write(conn *websocket.Conn, kind int, data []byte, deadline time.Time) error {
	call := controlWrite{kind: kind, origin: time.Now(), deadline: deadline, err: make(chan error, 1)}
	if kind == websocket.CloseMessage && len(data) >= 2 {
		call.code = int(binary.BigEndian.Uint16(data))
	}
	rec.calls <- call
	err := conn.WriteControl(kind, data, deadline)
	call.err <- err
	return err
}
