package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listener/dispatchendpoints"
	"github.com/sjawhar/envoy/internal/listener/dispatchendpointstest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/programcalls"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

type stopRig struct {
	client  *bus.Client
	server  *httptest.Server
	entered chan struct{}
	release func()
	clock   *clocktest.Fake
	logs    logtest.Buffer
	answer  chan string
}

func newStopRig(t *testing.T, serve func(r *http.Request) error) *stopRig {
	t.Helper()
	client, err := bus.Connect([]string{testnats.URL(t)}, parttest.ClientOptions(t)...)
	if err != nil {
		t.Fatalf("connect the listener's bus: %v", err)
	}
	t.Cleanup(client.Close)
	released, release := parttest.NewRelease(t)
	rig := &stopRig{client: client, entered: make(chan struct{}), release: release, clock: clocktest.New(time.Unix(0, 0)), answer: make(chan string, 1)}
	rig.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(rig.entered)
		<-released
		if err := serve(r); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, "served")
	}))
	t.Cleanup(rig.server.Close)
	t.Cleanup(release)
	go func() {
		response, err := rig.server.Client().Get(rig.server.URL)
		if err != nil {
			rig.answer <- err.Error()
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			rig.answer <- err.Error()
			return
		}
		rig.answer <- string(body)
	}()
	testwait.Receive(t, "the request to reach its route", rig.entered)
	return rig
}

func (r *stopRig) stop(parts listenerParts) <-chan struct{} {
	parts.server, parts.client, parts.clock = r.server.Config, r.client, r.clock
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stopListener(logging.NewWithWriter("stop-order", &r.logs), parts)
	}()
	return stopped
}

func (r *stopRig) awaitNoNewConnections(t *testing.T) {
	t.Helper()
	address := r.server.Listener.Addr().String()
	testwait.Eventually(t, "the stopping listener to take no new connection", func() bool {
		conn, err := net.Dial("tcp", address)
		if err == nil {
			_ = conn.Close()
		}
		return err != nil
	})
}

func TestAStopAnswersTheRequestUnderWayAndThenEndsEachPartAfterItsUsers(t *testing.T) {
	t.Parallel()
	programs, stopPrograms := context.WithCancel(context.Background())
	intake, stopIntake := context.WithCancel(context.Background())
	pushes, stopPushes := context.WithCancel(context.Background())
	t.Cleanup(func() { stopPrograms(); stopIntake(); stopPushes() })
	var served atomic.Bool
	rig := newStopRig(t, func(r *http.Request) error {
		served.Store(true)
		return programs.Err()
	})

	intakeDone, intakeRead := make(chan struct{}), make(chan struct{})
	go func() {
		<-intake.Done()
		<-intakeRead
		close(intakeDone)
	}()
	loop := make(chan struct{})
	go func() {
		defer close(loop)
		<-pushes.Done()
		for range 200 {
			if err := rig.client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
				t.Errorf("the background loop lost the bus before it ended: %v", err)
				return
			}
		}
	}()
	rig.client.AddDrainHook(func(context.Context) {
		select {
		case <-loop:
		default:
			t.Error("the stop drained the bus client before the background loop ended")
		}
	})
	stopped := rig.stop(listenerParts{
		stopIntake: stopIntake, intakeDone: intakeDone,
		stopPrograms: func() {
			if !served.Load() {
				t.Error("the stop ended the program calls while a request was still under way")
			}
			stopPrograms()
		},
		stopPushes: func() {
			select {
			case <-intakeDone:
			default:
				t.Error("the stop ended the merge-state pushes before the intake reader ended")
			}
			stopPushes()
		},
		loops: []<-chan struct{}{loop},
	})

	testwait.Receive(t, "the stop to ask the intake reader to end", intake.Done())
	rig.awaitNoNewConnections(t)
	if programs.Err() != nil {
		t.Fatal("the stop ended the program calls with the request under way")
	}
	rig.release()
	if answer := testwait.Receive(t, "the answer to the request under way", rig.answer); answer != "served" {
		t.Fatalf("the request under way at the stop answered %q, want it served", answer)
	}
	testwait.Receive(t, "the program calls to end once the request was answered", programs.Done())
	close(intakeRead)
	testwait.Receive(t, "the stop to end", stopped)
	if !rig.client.Conn.IsClosed() {
		t.Fatal("the bus connection outlived the stop")
	}
	if logged := rig.logs.String(); strings.Contains(logged, `"level":"WARN"`) || !strings.Contains(logged, `"msg":"envoy-listener shutdown complete"`) {
		t.Fatalf("an ordered stop logged:\n%s\nwant its completion and no warning", logged)
	}
}

func TestAStopAnswersARequestOfDispatchBeforeItEndsTheProgramCalls(t *testing.T) {
	t.Parallel()
	programs, stopPrograms := context.WithCancel(context.Background())
	t.Cleanup(stopPrograms)
	rig := newStopRig(t, func(*http.Request) error { return nil })
	entered, released := make(chan struct{}), make(chan struct{})
	endpoints, err := dispatchendpoints.New(dispatchendpointstest.Answerer(func(ctx context.Context, endpoint string, request []byte) (string, any, *programcalls.DispatchRefusal) {
		close(entered)
		<-released
		if err := programs.Err(); err != nil {
			return "", nil, &programcalls.DispatchRefusal{Reason: listenerwire.DispatchUnavailableFailed, Err: err}
		}
		return dispatchendpointstest.NoRoles(ctx, endpoint, request)
	}), rig.client, clock.Real(), dispatchendpointstest.Machine, dispatchendpoints.NewSeries(metrics.New()), logging.NewWithWriter(dispatchendpointstest.Machine, io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	endpoints.Start()
	testwait.Eventually(t, "the server to hold each endpoint's subscription", endpoints.Serves)
	conn := testnats.Connect(t, testnats.URL(t), nats.CustomInboxPrefix(natsgrant.DispatchEndpointsReplyPrefix(dispatchendpointstest.Machine)))
	t.Cleanup(conn.Close)
	answers, err := conn.SubscribeSync(natsgrant.DispatchEndpointsReplyPrefix(dispatchendpointstest.Machine) + ".stop")
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.PublishRequest(dispatchendpointstest.Subject(t, native.DispatchEndpointSessionsRoles), answers.Subject, dispatchendpointstest.Body(t, nil)); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "Dispatch's request to reach its duty", entered)

	rig.release()
	stopped := rig.stop(listenerParts{endpoints: endpoints, stopPrograms: stopPrograms})
	testwait.Eventually(t, "the stop to take no further request of Dispatch", func() bool { return !endpoints.Serves() })
	if programs.Err() != nil {
		t.Fatal("the stop ended the program calls with a request of Dispatch under way")
	}
	close(released)
	answer, err := answers.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := dispatchendpointstest.ReadAnswer(t, answer); got.Outcome != listenerwire.DispatchOutcomeRoles {
		t.Fatalf("the request of Dispatch under way at the stop was answered %+v, want it served", got)
	}
	testwait.Receive(t, "the stop to end", stopped)
	if programs.Err() == nil {
		t.Fatal("the stop left the program calls open")
	}
}

func TestAStopWaitsNoLongerThanItsHTTPGraceForWorkThatDoesNotEnd(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t, func(*http.Request) error { return nil })
	programs, stopPrograms := context.WithCancel(context.Background())
	t.Cleanup(stopPrograms)
	stopped := rig.stop(listenerParts{
		stopPrograms: stopPrograms,
		intakeDone:   make(chan struct{}),
		monitorDone:  make(chan struct{}),
		loops:        []<-chan struct{}{make(chan struct{})},
	})
	rig.awaitNoNewConnections(t)
	graceEnds := rig.clock.AwaitArmed(t, "the stop's HTTP grace", 1)[0]
	if grace := graceEnds.Sub(time.Unix(0, 0)); grace != stopHTTPGrace {
		t.Fatalf("the stop waits %s for its work, want %s", grace, stopHTTPGrace)
	}
	rig.clock.Set(graceEnds.Add(-time.Nanosecond))
	select {
	case <-stopped:
		t.Fatal("the stop ended before its grace did, with a request under way")
	case <-programs.Done():
		t.Fatal("the stop ended the program calls before its grace did, with a request under way")
	default:
	}
	rig.clock.Set(graceEnds)
	testwait.Receive(t, "the stop to end at its grace", stopped)
	for _, line := range []string{
		"http shutdown error",
		"self-health monitor still running at shutdown",
		"intake reader still running at shutdown",
		"a background loop still running at shutdown",
		"envoy-listener shutdown complete",
	} {
		if len(parttest.Lines(rig.logs.String(), line, nil)) != 1 {
			t.Errorf("the stop did not log %q once:\n%s", line, rig.logs.String())
		}
	}
	if programs.Err() == nil || !rig.client.Conn.IsClosed() {
		t.Error("the stop that ran out of its grace left the program calls or the bus connection open")
	}
}

func TestAShutdownWaitReadsWorkThatEndedAsEndedWhenItsContextHasEndedToo(t *testing.T) {
	t.Parallel()
	ended, end := context.WithCancel(context.Background())
	end()
	done := make(chan struct{})
	if closedWithin(ended, done) {
		t.Fatal("work still running read as ended")
	}
	close(done)
	for attempt := range 1000 {
		if !closedWithin(ended, done) {
			t.Fatalf("attempt %d: ended work read as still running once the context had ended", attempt)
		}
	}
}
