package main

import (
	"context"
	"encoding/binary"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/gorilla/websocket"
)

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

type controlWrites struct {
	calls  chan controlWrite
	giveUp context.Context
}

type controlWrite struct {
	kind, code       int
	origin, deadline time.Time
	err              chan error
}

func newControlWrites(giveUp context.Context) *controlWrites {
	return &controlWrites{calls: make(chan controlWrite, 8), giveUp: giveUp}
}

func (rec *controlWrites) write(conn *websocket.Conn, kind int, data []byte, deadline time.Time) error {
	if testwait.PastGiveUp(rec.giveUp) {
		return conn.WriteControl(kind, data, deadline)
	}
	call := controlWrite{kind: kind, origin: time.Now(), deadline: deadline, err: make(chan error, 1)}
	if kind == websocket.CloseMessage && len(data) >= 2 {
		call.code = int(binary.BigEndian.Uint16(data))
	}
	rec.calls <- call
	err := conn.WriteControl(kind, data, deadline)
	call.err <- err
	return err
}
