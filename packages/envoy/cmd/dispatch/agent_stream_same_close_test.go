package main

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // It swaps the default logger and reads cleanup goroutine stacks.
func TestDispatchAgentStreamCleanupJoinsTheObservedRawClose(t *testing.T) {
	_, url := testnats.Start(t)
	end, _ := testwait.GiveUpAt(t)
	dialer := &agentStreamSameCloseDialer{Dialer: net.Dialer{Deadline: end}}
	conn := testnats.Connect(t, url, natsgo.SetCustomDialer(dialer))
	t.Cleanup(conn.Close)
	raw := dialer.conn
	thaw := sync.OnceFunc(func() { close(raw.release) })
	t.Cleanup(thaw)
	source := agentstream.NewNATS(conn)
	raw.hold.Store(true)

	var logged logtest.Recorder
	logtest.SetDefault(t, &logged)
	fake := clocktest.New(time.Time{})
	closeSource := closeAgentStreamOnExit(fake, source)
	cleanup := startAgentStreamCleanupPath(t, func() {
		closeSource()
		select {
		case <-raw.returned:
		default:
			t.Error("agent-stream cleanup returned before the observed raw Close returned")
		}
	})
	t.Cleanup(func() {
		thaw()
		testwait.ReceiveInCleanup(t, "the agent-stream cleanup after releasing raw Close", cleanup.returned)
	})
	rawClose := testwait.Receive(t, "the observed raw Close to enter its fixture gate", raw.entered)
	t.Cleanup(func() {
		thaw()
		testwait.ReceiveInCleanup(t, "the original raw Close to return after fixture release", raw.returned)
	})
	testwait.Until(t, "the observer's original raw Close to block after the NATS mutex unlock", func() (string, bool) {
		trace, live := goroutinetest.Trace(rawClose)
		header, _, _ := strings.Cut(trace, "\n")
		return trace, live && strings.Contains(header, "[chan receive") &&
			strings.Contains(trace, "(*agentStreamSameCloseConn).Close(") &&
			strings.Contains(trace, "(*NATS).CloseTransport(") &&
			strings.Contains(trace, ".closeNATSOnExit.func1(") &&
			strings.Contains(trace, fmt.Sprintf(" in goroutine %d\n", cleanup.id))
	})
	if !conn.IsClosed() || conn.Status() != natsgo.CLOSED {
		t.Fatalf("NATS status while its original raw Close is held = %v, want CLOSED", conn.Status())
	}
	testwait.Returns(t, "an idempotent NATS Close while the original raw Close is held", conn.Close)

	due := fake.Now().Add(2 * time.Second)
	fake.AwaitArmedAt(t, "the original two-second agent-stream Close observer", due)
	fake.Set(due.Add(-time.Nanosecond))
	if records := logged.Records(); len(records) != 0 {
		t.Fatalf("agent-stream Close logged before its two-second observation bound: %v", records)
	}
	fake.Set(due)
	testwait.Until(t, "the original agent-stream Close timeout warning", func() (string, bool) {
		records := logged.Records()
		if len(records) > 1 {
			t.Fatalf("one agent-stream Close produced multiple diagnostics: %v", records)
		}
		return fmt.Sprintf("Close diagnostics: %v", records), len(records) == 1
	})
	warning := oneShutdownWarning(t, &logged)
	if records := logged.Records(); records[0].Message != "dispatch: NATS close timed out at exit" ||
		warning["client"].String() != "agent-stream" || warning["bound"].Duration() != 2*time.Second {
		t.Fatalf("Close warning = %v, attributes %v, want the agent-stream two-second timeout warning", records, warning)
	}
	testwait.Until(t, "cleanup to join the same raw Close after its observer expired", func() (string, bool) {
		select {
		case <-cleanup.returned:
			t.Fatal("agent-stream cleanup returned while the original raw Close was still held")
		default:
		}
		select {
		case <-raw.returned:
			t.Fatal("the original raw Close returned before fixture release")
		default:
		}
		trace, live := goroutinetest.Trace(cleanup.id)
		if !live {
			t.Fatalf("agent-stream cleanup ended while the original raw Close was still held:\n%s", trace)
		}
		header, _, _ := strings.Cut(trace, "\n")
		once := strings.Index(trace, "sync.(*Once).doSlow(")
		transport := strings.Index(trace, "(*NATS).CloseTransport(")
		original, originalLive := goroutinetest.Trace(rawClose)
		originalHeader, _, _ := strings.Cut(original, "\n")
		blocked := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		return fmt.Sprintf("cleanup:\n%s\noriginal raw Close:\n%s", trace, original),
			blocked && once >= 0 && transport > once && !strings.Contains(trace, ".closeNATSOnExit(") &&
				originalLive && strings.Contains(originalHeader, "[chan receive") &&
				strings.Contains(original, "(*agentStreamSameCloseConn).Close(") &&
				strings.Contains(original, ".closeNATSOnExit.func1(")
	})

	thaw()
	testwait.Receive(t, "the same raw Close to return after fixture release", raw.returned)
	testwait.Receive(t, "agent-stream cleanup to join the observed raw Close", cleanup.returned)
	testwait.Until(t, "the original observed Close invocation to finish", func() (string, bool) {
		trace, live := goroutinetest.Trace(rawClose)
		return trace, !live
	})
	testwait.Returns(t, "repeated agent-stream cleanup to remain joined", closeSource)
	if records := logged.Records(); len(records) != 1 {
		t.Fatalf("repeated cleanup produced diagnostics %v, want only the original warning", records)
	}
	if fake.Arms() != 1 || len(fake.Armed()) != 0 {
		t.Fatalf("Close observers: arms=%d pending=%v, want one completed observation", fake.Arms(), fake.Armed())
	}
}

type agentStreamSameCloseDialer struct {
	net.Dialer
	conn *agentStreamSameCloseConn
}

func (d *agentStreamSameCloseDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := d.Dialer.Dial(network, address)
	if err != nil {
		return nil, err
	}
	d.conn = &agentStreamSameCloseConn{
		Conn:     conn,
		entered:  make(chan uint64, 1),
		release:  make(chan struct{}),
		returned: make(chan struct{}),
	}
	return d.conn, nil
}

type agentStreamSameCloseConn struct {
	net.Conn
	hold     atomic.Bool
	entered  chan uint64
	release  chan struct{}
	returned chan struct{}
}

func (c *agentStreamSameCloseConn) Close() error {
	if !c.hold.CompareAndSwap(true, false) {
		return c.Conn.Close()
	}
	c.entered <- goroutinetest.ID()
	<-c.release
	defer close(c.returned)
	return c.Conn.Close()
}
