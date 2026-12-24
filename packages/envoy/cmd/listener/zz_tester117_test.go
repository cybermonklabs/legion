package main

import (
	"fmt"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

type tester117Listener struct{ net.Listener }

func (l tester117Listener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return conn, err
	}
	return &tester117Conn{Conn: conn}, nil
}

// tester117Conn defers each Close the relay socket's code makes until the hold has passed since
// the first of them.
type tester117Conn struct {
	net.Conn
	mu    sync.Mutex
	until time.Time
}

func (c *tester117Conn) Close() error {
	if !tester117FromRelaySocket() {
		return c.Conn.Close()
	}
	hold, err := time.ParseDuration(os.Getenv("TESTER117_HOLD"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "tester117: TESTER117_HOLD: %v\n", err)
		os.Exit(3)
	}
	c.mu.Lock()
	if c.until.IsZero() {
		c.until = time.Now().Add(hold)
	}
	until := c.until
	c.mu.Unlock()
	fmt.Fprintf(os.Stderr, "tester117: deferring the relay socket's Close of the connection from %s to %s (hold %s)\n", c.RemoteAddr(), until.Format(time.RFC3339Nano), os.Getenv("TESTER117_HOLD"))
	time.Sleep(time.Until(until))
	return c.Conn.Close()
}

// tester117FromRelaySocket reports whether a method of relaySocket is on the caller's stack. The
// test binary compiles package main under its import path, so the frame reads
// github.com/sjawhar/envoy/cmd/listener.(*relaySocket).<method>.
func tester117FromRelaySocket() bool {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if strings.Contains(frame.Function, ".(*relaySocket).") {
			return true
		}
		if !more {
			return false
		}
	}
}
