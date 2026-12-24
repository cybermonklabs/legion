package main

import (
	"bufio"
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The build TestEachExitWithItsEventLogHeldEndsByItsBound runs: the observation build, whose
// control server holds the event Log's writer and the ordered stop's exit and closes the socket /v1
// is served on, heldExitsStopGrace for the stop's first part (stopHTTPGraceBuild), and a process
// record and a mark every heldExitsEntryEvery, so lines and records wait in the Log's queue at each
// exit.
const (
	heldExitsStopGrace  = 3 * time.Second
	heldExitsEntryEvery = 50 * time.Millisecond
	// heldExitsStopBudget is the build's whole stop, stopBudget with heldExitsStopGrace for its
	// first part.
	heldExitsStopBudget = stopBudget - stopHTTPGrace + heldExitsStopGrace
	// heldExitsStepsLeft is the least the stop's own steps leave of the budget: a write for a bound
	// of eventline.Stop's 5 s from their end exits before the budget ends.
	heldExitsStepsLeft = 6 * time.Second
	// heldExitsLate is how long after its bound an exit may come.
	heldExitsLate = time.Second
	// heldExitsHoldLimit is how long the test holds the ordered stop's exit to read the NATS
	// server's connections.
	heldExitsHoldLimit = 500 * time.Millisecond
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
// A fixed-mode start that finds the store converted, once its connections are open and before /v1
// serves, and a reconnect that finds it converted after /v1 serves exit through exitListener, which
// writes none of the queue and exits at once after the listener's own line of the error.
//
// The event Log's writer is held from the Log's start (listenertest.EventLogWriterHold), so every
// line and record of the run waits in its queue.
func TestEachExitWithItsEventLogHeldEndsByItsBound(t *testing.T) {
	t.Parallel()
	binary := heldExitsBinary(t)

	t.Run("a signal", func(t *testing.T) {
		t.Parallel()
		srv, uri := testnats.Start(t)
		l := startHeldExitsListener(t, binary, uri, "held-exits-signal", true)
		holdRequest(t, l)
		l.Control.ArmCensusHook(t, listenertest.CensusHookExit)
		signalled := l.Terminate(t)
		requireOrderedStop(t, l, srv, "its SIGTERM", signalled)
	})

	t.Run("a Serve error after /v1 serves", func(t *testing.T) {
		t.Parallel()
		srv, uri := testnats.Start(t)
		l := startHeldExitsListener(t, binary, uri, "held-exits-serve-error", true)
		holdRequest(t, l)
		l.Control.ArmCensusHook(t, listenertest.CensusHookExit)
		failed := time.Now()
		l.Control.CloseV1Socket(t)
		requireOrderedStop(t, l, srv, "its Serve error", failed)
	})

	t.Run("a start-up error once its NATS connections are open", func(t *testing.T) {
		t.Parallel()
		_, uri := testnats.Start(t)
		createSelectionBucket(t, uri, consumernames.CutoverDone)
		l := startHeldExitsListener(t, binary, uri, "held-exits-start-up", false)
		requireExitListenerEnd(t, l, "its start on a converted store")
	})

	t.Run("a reconnect that finds the store converted after /v1 serves", func(t *testing.T) {
		t.Parallel()
		srv, uri := testnats.Start(t)
		admin := createSelectionBucket(t, uri, "")
		l := startHeldExitsListener(t, binary, uri, "held-exits-converted", true)
		markTheCutoverDone(t, admin)
		srv.Stop(t)
		srv.Start(t)
		requireExitListenerEnd(t, l, "its reconnect to a converted store")
	})
}

// startHeldExitsListener starts a listener of binary as machine on the server at uri, its event
// Log's writer held from the Log's start, and, where serves, waits for it to serve /v1.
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

// holdRequest sends l a registration's head, which asks to be told to send its body
// (Expect: 100-continue), and waits for l's 100 Continue, which net/http sends once the handler
// reads the body; the test never sends it, so the request stays in flight in its handler on a
// connection the test's end closes.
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

// createSelectionBucket creates the selection bucket on the server at uri with its sentinel's
// cutover marker cutover, and answers the connection it made it on, which the test's end closes.
func createSelectionBucket(t *testing.T, uri, cutover string) *natsgo.Conn {
	t.Helper()
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Cutover: cutover, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket at cutover %q: %v", cutover, err)
	}
	return admin
}

// convertedStoreAt is when the listener logged the converted store its consumer naming found,
// which ends it: its ERROR line naming consumernames.ModeEnvVar (bus.ErrConvertedStore).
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

// listenerConnections are the names of the listener's connections srv lists: every one the
// listener opens is named envoy-<what it is for>.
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

// awaitHeldExit waits for l's exit after cause and fails t unless l exited 1 with nothing its event
// Log took written.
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

// requireOrderedStop fails t unless l's ordered stop after cause, begun at from with a request held
// in flight and the census records' exit hook armed, ends its own steps at least heldExitsStopGrace
// after from and at least heldExitsStepsLeft before its budget ends, holds at the start of the
// event Log's last write with none of l's connections listed by srv, and exits within
// heldExitsLate after heldExitsStopBudget from from and no sooner.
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

// requireExitListenerEnd fails t unless l's exit through exitListener after cause comes within
// heldExitsLate of the listener's own line of the error.
func requireExitListenerEnd(t *testing.T, l *listenertest.Listener, cause string) {
	t.Helper()
	exited, output := awaitHeldExit(t, l, cause)
	requireWindow(t, cause, exited.Sub(convertedStoreAt(t, output)), 0, heldExitsLate)
}

// requireWindow fails t unless took, an exit's time after cause, is from least to most.
func requireWindow(t *testing.T, cause string, took, least, most time.Duration) {
	t.Helper()
	if took < least || took > most {
		t.Fatalf("the listener exited %s after %s, want from %s to %s", took, cause, least, most)
	}
	t.Logf("the listener exited %s after %s, from %s to %s", took, cause, least, most)
}
