package main

import (
	"bufio"
	"encoding/json"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
)

const (
	heldExitsStopGrace  = 3 * time.Second
	heldExitsEntryEvery = 50 * time.Millisecond
	heldExitsStopBudget = stopBudget - stopHTTPGrace + heldExitsStopGrace
	heldExitsStepsLeft  = 6 * time.Second
	heldExitsLate       = time.Second
	heldExitsHoldLimit  = 500 * time.Millisecond
)

func heldExitsBinary(t *testing.T) string {
	t.Helper()
	return listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{
		"main.stopHTTPGraceBuild=" + heldExitsStopGrace.String(),
		"main.censusProcessRecordIntervalBuild=" + heldExitsEntryEvery.String(),
		"main.eventMarkIntervalBuild=" + heldExitsEntryEvery.String(),
	}})
}

// Each exit of a listener whose event Log's writer takes nothing, with lines and records queued,
// ends by its bound.
//
// A signal and a Serve error after /v1 serves come to the ordered stop (shutdownListener), which
// drains every NATS connection and only then writes the queue, until the stop's budget has passed
// since the stop began. A request held in flight across the signal holds the stop's first part for
// the whole of it, so the stop's own steps end at least heldExitsStopGrace after the signal and at
// least heldExitsStepsLeft before the budget ends: a write for a bound of its own from there exits
// before the budget ends, and one for a whole budget exits after it. The census records' exit hook
// holds the exit at the start of that write while the test reads the NATS server's connections, a
// hold that ends inside the budget and so moves no deadline.
//
// A reconnect that finds the store converted exits through exitListener, which writes none of the
// queue and exits at once after the listener's own line of the error: once in the start, which waits
// for its first read of the private projects with its main client's and its role lane's connections
// open while its session consumers' connection is cut, and once after /v1 serves.
//
// The event Log's writer is held from the Log's start (listenertest.EventLogWriterHold), so every
// line and record of the run waits in its queue. Each end comes only once the queue is seen to hold
// an event line and a census record of the listener's own.
func TestEachExitWithItsEventLogHeldEndsByItsBound(t *testing.T) {
	t.Parallel()
	binary := heldExitsBinary(t)

	t.Run("a signal", func(t *testing.T) {
		t.Parallel()
		srv, uri := testnats.Start(t)
		l := startHeldExitsListener(t, binary, uri, "held-exits-signal", true)
		holdRequest(t, l)
		awaitLineAndRecordHeld(t, l)
		l.Control.ArmCensusHook(t, listenertest.CensusHookExit)
		signalled := l.Terminate(t)
		requireOrderedStop(t, l, srv, "its SIGTERM", signalled)
	})

	t.Run("a Serve error after /v1 serves", func(t *testing.T) {
		t.Parallel()
		srv, uri := testnats.Start(t)
		l := startHeldExitsListener(t, binary, uri, "held-exits-serve-error", true)
		holdRequest(t, l)
		awaitLineAndRecordHeld(t, l)
		l.Control.ArmCensusHook(t, listenertest.CensusHookExit)
		failed := time.Now()
		l.Control.CloseV1Socket(t)
		requireOrderedStop(t, l, srv, "its Serve error", failed)
	})

	t.Run("a start-up error once its NATS connections are open", func(t *testing.T) {
		t.Parallel()
		srv, uri := testnats.Start(t)
		admin := createSelectionBucket(t, uri, "")
		relay := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.STREAM.INFO.KV_"+bus.PrivateProjectsBucket)
		relay.Arm(1)
		l := startHeldExitsListener(t, binary, relay.URL(), "held-exits-start-up", false)
		testwait.Until(t, "the start to wait for its first read of the private projects", func() (int, bool) { return relay.Sent(), relay.Sent() > 0 })
		open := listenerConnections(t, srv)
		if !slices.Contains(open, "envoy-role-lane") || !slices.ContainsFunc(open, func(name string) bool { return strings.HasPrefix(name, "envoy-listener ") }) {
			t.Fatalf("UNKNOWN: the start waits with the connections %v open, want its main client's and its role lane's", open)
		}
		awaitLineAndRecordHeld(t, l)
		markTheCutoverDone(t, admin)
		connz, err := srv.Connz()
		if err != nil {
			t.Fatalf("list the NATS server's connections: %v", err)
		}
		consumers := slices.IndexFunc(connz.Conns, func(conn *natsserver.ConnInfo) bool { return conn.Name == "envoy-session-consumers" })
		if consumers < 0 {
			t.Fatalf("UNKNOWN: the start waits with the connections %v open, want its session consumers' among them", open)
		}
		srv.CloseConnection(t, connz.Conns[consumers].Cid)
		requireExitListenerEnd(t, l, "its start's reconnect to a converted store")
		if strings.Contains(l.Output.String(), "envoy-listener /v1 open") {
			t.Fatal("UNKNOWN: /v1 served before the exit, so no start-up error ended the listener")
		}
	})

	t.Run("a reconnect that finds the store converted after /v1 serves", func(t *testing.T) {
		t.Parallel()
		srv, uri := testnats.Start(t)
		admin := createSelectionBucket(t, uri, "")
		l := startHeldExitsListener(t, binary, uri, "held-exits-converted", true)
		awaitLineAndRecordHeld(t, l)
		markTheCutoverDone(t, admin)
		srv.Stop(t)
		srv.Start(t)
		requireExitListenerEnd(t, l, "its reconnect to a converted store")
	})
}

func startHeldExitsListener(t *testing.T, binary, uri, machine string, serves bool) *listenertest.Listener {
	t.Helper()
	l := listenertest.Start(t, listenertest.Options{Binary: binary, NATSURL: uri, MachineID: machine, Token: listenerTestToken,
		Observe: true, Holds: []string{listenertest.EventLogWriterHold}})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener %s:\n%s", machine, l.Output.String())
		}
	})
	if serves {
		(&listenerProcess{Process: l.Process, port: l.Port}).waitHealthy(t)
	}
	return l
}

func awaitLineAndRecordHeld(t *testing.T, l *listenertest.Listener) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	held := testwait.Until(t, "an event line and a census record to wait in the event Log's held queue", func() (map[string]int, bool) {
		held, _ := l.Control.HeldEventLog(t, reading)
		line := slices.ContainsFunc(slices.Collect(maps.Keys(held)), func(message string) bool {
			return strings.HasPrefix(message, "envoy.") && message != "envoy.mark"
		})
		return held, line && held[censusRecordMessage] > 0
	})
	t.Logf("before the end the event Log's held queue has %v", held)
}

func holdRequest(t *testing.T, l *listenertest.Listener) {
	t.Helper()
	conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(l.Port))
	if err != nil {
		t.Fatalf("dial the listener to hold a request: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	head := "POST /v1/interests/subscribe HTTP/1.1\r\nHost: 127.0.0.1\r\nAuthorization: Bearer " + listenerTestToken +
		"\r\nContent-Type: application/json\r\nContent-Length: 1024\r\nExpect: 100-continue\r\n\r\n"
	if _, err := conn.Write([]byte(head)); err != nil {
		t.Fatalf("send the held request: %v", err)
	}
	giveUp, _ := testwait.GiveUpAt(t)
	_ = conn.SetReadDeadline(giveUp)
	status, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.HasPrefix(status, "HTTP/1.1 100 ") {
		t.Fatalf("UNKNOWN: the held request was answered %q (%v), want 100 Continue from a handler reading its body", status, err)
	}
}

func createSelectionBucket(t *testing.T, uri, cutover string) *natsgo.Conn {
	t.Helper()
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, bustest.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Cutover: cutover, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket at cutover %q: %v", cutover, err)
	}
	return admin
}

func convertedStoreAt(t *testing.T, output string) time.Time {
	t.Helper()
	for line := range strings.Lines(output) {
		var record struct {
			Time  time.Time `json:"time"`
			Level string    `json:"level"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Level == "ERROR" && strings.Contains(line, consumernames.ModeEnvVar) {
			return record.Time
		}
	}
	t.Fatalf("the listener logged no ERROR naming %s, the converted store its consumer naming found", consumernames.ModeEnvVar)
	return time.Time{}
}

func listenerConnections(t *testing.T, srv *testnats.Server) []string {
	t.Helper()
	connz, err := srv.Connz()
	if err != nil {
		t.Fatalf("list the NATS server's connections: %v", err)
	}
	var names []string
	for _, conn := range connz.Conns {
		if strings.HasPrefix(conn.Name, "envoy-") {
			names = append(names, conn.Name)
		}
	}
	return names
}

func awaitHeldExit(t *testing.T, l *listenertest.Listener, cause string) (exited time.Time, output string) {
	t.Helper()
	testwait.Receive(t, "the listener's exit after "+cause, l.Exited)
	exited = time.Now()
	output = l.Output.String()
	if code := l.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("the listener exited %d after %s, want 1", code, cause)
	}
	if lines, records := listenerEventLines(t, output), censusRecordsOf(t, output); len(lines) != 0 || len(records) != 0 {
		t.Fatalf("UNKNOWN: the listener wrote the event lines %v and the census records %v, so its event Log's writer was not held", lines, records)
	}
	return exited, output
}

func requireOrderedStop(t *testing.T, l *listenertest.Listener, srv *testnats.Server, cause string, from time.Time) {
	t.Helper()
	exitHeld := `"hook":"` + listenertest.CensusHookExit + `","step":"held"`
	testwait.Next(t, "the listener's stop after "+cause+" to hold before the event Log's last write", l.Output.Stream(), func(line string) bool {
		return strings.Contains(line, `"msg":"`+listenertest.CensusHookLine+`"`) && strings.Contains(line, exitHeld)
	})
	held := time.Now()
	ctx := testwait.Context(t)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	var open []string
	for {
		open = listenerConnections(t, srv)
		if len(open) == 0 || time.Since(held) >= heldExitsHoldLimit {
			break
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("the test's deadline came while the stop's exit was held after %s", cause)
		}
	}
	l.Control.ReleaseCensusHook(t, listenertest.CensusHookExit)
	heldFor := time.Since(held)
	if len(open) != 0 {
		t.Fatalf("at the start of the event Log's last write after %s the NATS server still listed the listener's connections %v, want none", cause, open)
	}
	if heldFor > heldExitsHoldLimit {
		t.Fatalf("UNKNOWN: the test held the stop's exit %s, past the %s it may", heldFor, heldExitsHoldLimit)
	}
	if stepped := held.Sub(from); stepped < heldExitsStopGrace || stepped > heldExitsStopBudget-heldExitsStepsLeft {
		t.Fatalf("UNKNOWN: the stop's steps after %s ended %s after it, want from %s to %s", cause, stepped, heldExitsStopGrace, heldExitsStopBudget-heldExitsStepsLeft)
	}
	exited, _ := awaitHeldExit(t, l, cause)
	requireWindow(t, cause, exited.Sub(from), heldExitsStopBudget, heldExitsStopBudget+heldExitsLate)
}

func requireExitListenerEnd(t *testing.T, l *listenertest.Listener, cause string) {
	t.Helper()
	exited, output := awaitHeldExit(t, l, cause)
	requireWindow(t, cause, exited.Sub(convertedStoreAt(t, output)), 0, heldExitsLate)
}

func requireWindow(t *testing.T, cause string, took, least, most time.Duration) {
	t.Helper()
	if took < least || took > most {
		t.Fatalf("the listener exited %s after %s, want from %s to %s", took, cause, least, most)
	}
	t.Logf("the listener exited %s after %s, from %s to %s", took, cause, least, most)
}
