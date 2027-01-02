// Package seam reads the test seams of an envoy command built with the testhooks tag: a fake
// process ancestry, a fake outcome of the session predicate, a bound on each socket call,
// refused dials of the listener and a log of the times at which the command starts each dial. Each is named by a variable that the command reads through its
// own lookup, so a production build reads none.
package seam

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
)

// AncestryVar names a fake ancestry: omp, claude, codex, timer, outlived, terminal, unreadable or
// nested, a walk that ends at a nested PID namespace with no host (R7 case 5). Empty means the
// process's own ancestry.
const AncestryVar = "ENVOY_TEST_ANCESTRY"

// SocketTimeoutVar holds a Go duration that bounds each socket call; empty or unreadable means
// the production bound.
const SocketTimeoutVar = "ENVOY_TEST_SOCKET_TIMEOUT"

// DetectionVar names a fake outcome of the session predicate: unknown-identity is UnknownIdentity.
// Empty means agentsession.Detect.
const DetectionVar = "ENVOY_TEST_DETECTION"

// ListenerRefusedDialsVar holds N, a whole number: the first N dials of the listener transport
// are refused. Empty, unreadable or below 1 means none.
const ListenerRefusedDialsVar = "ENVOY_TEST_LISTENER_REFUSED_DIALS"

// DialLogVar names a file to which the command appends one line for each dial it starts of the
// agent socket or of the listener, before the dial: "socket" or "listener", a space, and the
// time as Unix nanoseconds. Empty means no log.
const DialLogVar = "ENVOY_TEST_DIAL_LOG"

var ancestries = map[string][]agentsession.Process{
	"omp":      agentsessiontest.UnderOhMyPi,
	"claude":   agentsessiontest.UnderClaudeCode,
	"codex":    agentsessiontest.UnderCodex,
	"timer":    agentsessiontest.Timer,
	"outlived": agentsessiontest.Outlived,
	"terminal": agentsessiontest.Terminal,
}

// Ancestry is the ancestry that AncestryVar names through lookup, or the process's own.
func Ancestry(lookup func(string) (string, bool)) agentsession.Ancestry {
	name, _ := lookup(AncestryVar)
	if name == "" {
		return agentsession.ProcessAncestry
	}
	switch name {
	case "unreadable":
		return func() ([]agentsession.Process, error) { return nil, agentsessiontest.ErrUnreadable }
	case "nested":
		return func() ([]agentsession.Process, error) {
			return slices.Clone(agentsessiontest.InNestedNamespace), agentsessiontest.ErrNestedNamespace
		}
	}
	processes, ok := ancestries[name]
	return func() ([]agentsession.Process, error) {
		if !ok {
			return nil, fmt.Errorf("%s names no fake ancestry %q", AncestryVar, name)
		}
		return slices.Clone(processes), nil
	}
}

// SocketTimeout is the bound that SocketTimeoutVar holds through lookup, or 0.
func SocketTimeout(lookup func(string) (string, bool)) time.Duration {
	value, _ := lookup(SocketTimeoutVar)
	bound, err := time.ParseDuration(value)
	if err != nil {
		return 0
	}
	return bound
}

// ListenerTransport is the listener transport that ListenerRefusedDialsVar and DialLogVar name
// through lookup, or nil for http.DefaultTransport when neither does. Each of its first N dials
// connects to the listener, so a fake listener counts the connection and its time, closes it
// before any byte goes out, and fails as a refused connection (ECONNREFUSED) does; each later dial
// is a plain one. It is a fault of the
// client, since a real TCP fake cannot refuse one dial and take the next on one address: the
// kernel completes each handshake that a listening socket is there for before the fake can refuse
// it, and with no listening socket it refuses every dial.
func ListenerTransport(lookup func(string) (string, bool)) http.RoundTripper {
	value, _ := lookup(ListenerRefusedDialsVar)
	refused, err := strconv.Atoi(value)
	if err != nil {
		refused = 0
	}
	logged := dialLog(lookup, "listener")
	if refused < 1 && logged == nil {
		return nil
	}
	var dials atomic.Int64
	var dialer net.Dialer
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if logged != nil {
			logged()
		}
		conn, err := dialer.DialContext(ctx, network, address)
		if err != nil || dials.Add(1) > int64(refused) {
			return conn, err
		}
		_ = conn.Close()
		return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
	}
	return transport
}

// SocketDialed is the agent socket's dial hook that DialLogVar names through lookup, or nil: each
// call appends a "socket" line to the log.
func SocketDialed(lookup func(string) (string, bool)) func() {
	return dialLog(lookup, "socket")
}

func dialLog(lookup func(string) (string, bool), kind string) func() {
	path, _ := lookup(DialLogVar)
	if path == "" {
		return nil
	}
	return func() {
		line := kind + " " + strconv.FormatInt(time.Now().UnixNano(), 10) + "\n"
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return
		}
		_, _ = file.WriteString(line)
		_ = file.Close()
	}
}

// Detect is the session predicate that DetectionVar names through lookup, or nil for
// agentsession.Detect.
func Detect(lookup func(string) (string, bool)) func(agentsession.Lookup, agentsession.Ancestry) agentsession.Detection {
	if name, _ := lookup(DetectionVar); name != "unknown-identity" {
		return nil
	}
	return UnknownIdentity
}

// UnknownIdentity is agentsession.Detect's outcome made an agent session whose identity cannot be
// read: Agent and UnknownIdentity true, no session and no reply address. With a socket it is
// Detect's outcome, since the socket names the session.
func UnknownIdentity(lookup agentsession.Lookup, ancestry agentsession.Ancestry) agentsession.Detection {
	d := agentsession.Detect(lookup, ancestry)
	if d.Socket != "" {
		return d
	}
	d.Agent, d.UnknownIdentity, d.Session, d.ReplyAddress = true, true, "", ""
	d.Reason += "; the identity of this agent session cannot be read"
	return d
}
