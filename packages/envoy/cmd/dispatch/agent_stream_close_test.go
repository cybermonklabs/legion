package main

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

//nolint:paralleltest // HoldStalledWrite inspects every goroutine's stack, and the test swaps the default logger.
func TestDispatchAgentStreamCloseReportsTimeoutAndJoins(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	conn, err := dialAgentStream("dispatch-agent-stream", []string{hold.URL()}, bootEnvironment(nil).lookup, natscred.Credential{},
		envoybustest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatalf("dial Dispatch's agent-stream connection: %v", err)
	}
	t.Cleanup(conn.Close)
	t.Cleanup(hold.Release)
	testwait.Eventually(t, "Dispatch's agent-stream connection to connect", conn.IsConnected)
	source := agentstream.NewNATS(conn)
	thaw := hold.HoldStalledWrite(t, conn)
	defer thaw()

	var logged logtest.Recorder
	logtest.SetDefault(t, &logged)
	fake := clocktest.New(time.Time{})
	closeSource := closeAgentStreamOnExit(fake, source)
	cleanup := startAgentStreamCleanupPath(t, closeSource)
	returned := cleanup.returned
	due := fake.Now().Add(natsExitCloseBound)
	fake.AwaitArmedAt(t, "the agent-stream close observer", due)
	fake.Set(due.Add(-time.Nanosecond))
	if records := logged.Records(); len(records) != 0 {
		t.Fatalf("agent-stream close logged %v before its bound", records)
	}
	fake.Set(due)
	testwait.Until(t, "the agent-stream close timeout warning", func() (string, bool) {
		records := logged.Records()
		return fmt.Sprintf("close diagnostics: %v", records), len(records) == 1
	})
	testwait.Until(t, "the observed cleanup to remain blocked on its actual transport return", func() (string, bool) {
		select {
		case <-returned:
			t.Fatal("agent-stream close returned at its observation bound while the source still held its transport")
		default:
		}
		trace, live := goroutinetest.Trace(cleanup.id)
		header, _, _ := strings.Cut(trace, "\n")
		blocked := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		return trace, live && blocked && strings.Contains(trace, "sync.(*Once).doSlow(") &&
			strings.Contains(trace, "(*NATS).CloseTransport(") && !strings.Contains(trace, ".closeNATSOnExit(")
	})
	warning := oneShutdownWarning(t, &logged)
	if warning["client"].String() != "agent-stream" || warning["bound"].Duration() != natsExitCloseBound {
		t.Fatalf("close warning attributes = %v, want client=agent-stream and bound=%s", warning, natsExitCloseBound)
	}

	source.ArmExit(time.Now())
	testwait.Receive(t, "the agent-stream close to join after the terminal release", returned)
	if !conn.IsClosed() {
		t.Fatalf("agent-stream transport is %v after the joined close, want CLOSED", conn.Status())
	}
	closeSource()
	if records := logged.Records(); len(records) != 1 {
		t.Fatalf("a second agent-stream close produced diagnostics %v, want only the first close warning", records)
	}
	if arms := fake.Arms(); arms != 1 {
		t.Fatalf("repeated agent-stream cleanup armed %d observers, want exactly one", arms)
	}
}

//nolint:paralleltest // it swaps the process-wide default logger.
func TestDispatchAgentStreamCloseJoinsDeliveryWithoutTransportTimeout(t *testing.T) {
	_, url := testnats.Start(t)
	conn, err := dialAgentStream("dispatch-agent-stream", []string{url}, bootEnvironment(nil).lookup, natscred.Credential{},
		envoybustest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatalf("dial agent-stream: %v", err)
	}
	t.Cleanup(conn.Close)
	testwait.Eventually(t, "the agent-stream transport to connect", conn.IsConnected)
	source := agentstream.NewNATS(conn)
	entered, release := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
	const session = "ses_close_delivery"
	stop, err := source.Subscribe(session, func(frame agentstream.Frame) {
		if string(frame) != "held-frame" {
			t.Errorf("delivered frame = %q, want held-frame", frame)
		}
		close(entered)
		<-release
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer stop()
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush live subscription: %v", err)
	}
	publisher := testnats.Connect(t, url)
	t.Cleanup(publisher.Close)
	if err := publisher.Publish(contracts.AgentStreamFramesSubject(session), []byte("held-frame")); err != nil {
		t.Fatalf("publish frame: %v", err)
	}
	testwait.Receive(t, "the source delivery to start", entered)
	var logged logtest.Recorder
	logtest.SetDefault(t, &logged)
	fake := clocktest.New(time.Time{})
	closeSource := closeAgentStreamOnExit(fake, source)
	first := startAgentStreamCleanupPath(t, closeSource)
	testwait.Eventually(t, "the raw agent-stream transport to close", conn.IsClosed)
	testwait.Until(t, "the completed transport observer to stop", func() (string, bool) {
		return fmt.Sprintf("arms=%d pending=%v", fake.Arms(), fake.Armed()), fake.Arms() == 1 && len(fake.Armed()) == 0
	})
	second := startAgentStreamCleanupPath(t, closeSource)
	for index, cleanup := range []agentStreamCleanupPathCall{first, second} {
		frame := "/agentstream.(*admittedWork).wait("
		if index != 0 {
			frame = "sync.(*Once).doSlow("
		}
		testwait.Until(t, "the cleanup caller to block before source delivery returns", func() (string, bool) {
			select {
			case <-cleanup.returned:
				t.Fatal("agent-stream cleanup returned while source delivery was still held")
			default:
			}
			trace, live := goroutinetest.Trace(cleanup.id)
			header, _, _ := strings.Cut(trace, "\n")
			blocked := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
			return trace, live && blocked && strings.Contains(trace, frame)
		})
	}
	if records := logged.Records(); len(records) != 0 {
		t.Fatalf("completed transport with held source work logged a timeout: %v", records)
	}
	finish()
	testwait.Receive(t, "the first cleanup to join delivery", first.returned)
	testwait.Receive(t, "the repeated cleanup to join delivery", second.returned)
	if fake.Arms() != 1 {
		t.Fatalf("concurrent source cleanup armed %d observers, want one", fake.Arms())
	}
}

//nolint:paralleltest // HoldStalledWrite inspects every goroutine's stack, and the test swaps the default logger.
func TestDispatchAgentStreamTerminalReleaseBeforeObserverIsNotTimeout(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	conn, err := dialAgentStream("dispatch-agent-stream", []string{hold.URL()}, bootEnvironment(nil).lookup, natscred.Credential{},
		envoybustest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatalf("dial agent-stream: %v", err)
	}
	t.Cleanup(conn.Close)
	t.Cleanup(hold.Release)
	testwait.Eventually(t, "the agent-stream transport to connect", conn.IsConnected)
	source := agentstream.NewNATS(conn)
	thaw := hold.HoldStalledWrite(t, conn)
	defer thaw()
	var logged logtest.Recorder
	logtest.SetDefault(t, &logged)
	fake := clocktest.New(time.Time{})
	closeSource := closeAgentStreamOnExit(fake, source)
	returned := make(chan struct{})
	go func() {
		closeSource()
		close(returned)
	}()
	fake.AwaitArmedAt(t, "the original transport Close observer", fake.Now().Add(natsExitCloseBound))
	source.ArmExit(time.Now())
	testwait.Receive(t, "Close to join after the earlier terminal deadline", returned)
	if records := logged.Records(); len(records) != 0 {
		t.Fatalf("terminal release before observer expiry logged a Close timeout: %v", records)
	}
	if fake.Arms() != 1 || len(fake.Armed()) != 0 {
		t.Fatalf("Close observers: arms=%d pending=%v, want one completed observation", fake.Arms(), fake.Armed())
	}
}

//nolint:paralleltest // it swaps the process-wide default logger.
func TestDispatchAgentStreamCloseFlushesHealthyTransportOnce(t *testing.T) {
	_, url := testnats.Start(t)
	responder := testnats.Connect(t, url)
	const session = "ses_close_flush"
	requests, err := responder.SubscribeSync(contracts.AgentStreamControlSubject(session))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := responder.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush request subscription: %v", err)
	}
	conn, err := dialAgentStream("dispatch-agent-stream", []string{url}, bootEnvironment(nil).lookup, natscred.Credential{},
		envoybustest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatalf("dial agent-stream: %v", err)
	}
	t.Cleanup(conn.Close)
	testwait.Eventually(t, "the agent-stream transport to connect", conn.IsConnected)
	source := agentstream.NewNATS(conn)
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush setup traffic: %v", err)
	}
	isolatePublisherCloseBuffer(t, conn)
	if err := source.Watch(session); err != nil {
		t.Fatalf("queue a healthy watch: %v", err)
	}
	var logged logtest.Recorder
	logtest.SetDefault(t, &logged)
	fake := clocktest.New(time.Time{})
	closeSource := closeAgentStreamOnExit(fake, source)
	closeSource()
	closeSource()
	request, err := requests.NextMsgWithContext(testwait.Context(t))
	if err != nil || string(request.Data) != `{"v":1,"type":"watch"}` {
		t.Fatalf("flushed watch = %v, %v", request, err)
	}
	if !conn.IsClosed() || conn.Status() != natsgo.CLOSED {
		t.Fatalf("transport status after cleanup = %v, want CLOSED", conn.Status())
	}
	if records := logged.Records(); len(records) != 0 {
		t.Fatalf("healthy source cleanup logged a timeout: %v", records)
	}
	if fake.Arms() != 1 || len(fake.Armed()) != 0 {
		t.Fatalf("healthy cleanup observers: arms=%d pending=%v, want one completed observation", fake.Arms(), fake.Armed())
	}
}
