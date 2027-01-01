package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func stopProgressOn(t *testing.T, c clock.Clock) *stopProgress {
	t.Helper()
	progress := &stopProgress{clock: c}
	t.Cleanup(progress.end)
	return progress
}

var stopBegan = time.Date(2026, time.November, 17, 9, 0, 0, 0, time.UTC)

type heldStop struct {
	clock      *clocktest.Fake
	database   *store.Store
	documents  *docs.Service
	progress   *stopProgress
	server     *http.Server
	probes     silenceBounds
	waits      []stopStep
	deregister func()
	after      func()
	heldSince  time.Time
	logged     logtest.Buffer
	done       chan struct{}
}

func newHeldStop(t *testing.T) *heldStop {
	t.Helper()
	database := storetest.Open(t)
	return newHeldStopOf(t, database, docs.New(docs.Deps{Store: database, Events: events.NewBroker()}))
}

func newHeldStopOf(t *testing.T, database *store.Store, documents *docs.Service) *heldStop {
	t.Helper()
	stop := &heldStop{
		clock: clocktest.New(stopBegan), database: database, documents: documents, server: &http.Server{}, probes: shutdownProbes(0),
		deregister: func() {}, after: func() {}, heldSince: stopBegan.Add(httpDrainBeforeDocuments + 3*time.Second), done: make(chan struct{}),
	}
	stop.progress = stopProgressOn(t, stop.clock)
	stop.waits = []stopStep{{"the job that ends", func() { stop.clock.Set(stop.heldSince) }}}
	logtest.SetDefault(t, slog.NewJSONHandler(&stop.logged, nil))
	return stop
}

func (s *heldStop) exitDeadline() time.Time { return stopBegan.Add(stopGrace - shutdownExitReserve) }

func (s *heldStop) start() {
	go func() {
		defer close(s.done)
		shutdown(s.progress, s.server, s.documents, s.database.Pool, s.waits, s.deregister, nil, httpDrainBeforeDocuments, s.exitDeadline(), s.probes)
		s.after()
	}()
}

func (s *heldStop) ended() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *heldStop) requireReport(t *testing.T, waitsFor, inUse string) {
	t.Helper()
	const line = "dispatch: the stop still waits after its exit deadline"
	s.clock.Set(s.exitDeadline())
	if said := s.logged.Lines(line); said != "" {
		t.Errorf("the stop reports at its exit deadline, when its own limits end: %s", said)
	}
	reported := s.exitDeadline().Add(stopReportAfter)
	s.clock.Set(reported)
	logtest.AwaitLogged(t, &s.logged, "the stop to say what holds it", line)
	var said struct {
		WaitsFor string `json:"waits_for"`
		Waited   string `json:"waited"`
		InUse    string `json:"connections_in_use"`
	}
	if err := json.Unmarshal([]byte(s.logged.Lines(line)), &said); err != nil {
		t.Fatalf("read the stop's report: %v\n%s", err, s.logged.String())
	}
	if waited := reported.Sub(s.heldSince).String(); said.WaitsFor != waitsFor || said.InUse != inUse || said.Waited != waited {
		t.Errorf("the stop says it waits for %q since %s with the connections %q in use, want %q, %s and %q", said.WaitsFor, said.Waited, said.InUse, waitsFor, waited, inUse)
	}
	if s.ended() {
		t.Error("the stop ended with its report, before what held it let go")
	}
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestAStopPastItsExitDeadlineNamesTheStepThatHoldsIt(t *testing.T) {
	for _, row := range []struct {
		name, waitsFor, inUse string
		hold                  func(t *testing.T, stop *heldStop) (awaitHeld, letGo func())
	}{
		{name: "a job that does not end", waitsFor: "the held job", hold: func(t *testing.T, stop *heldStop) (awaitHeld, letGo func()) {
			wait, awaitHeld, letGo := heldWait(t)
			stop.waits = append(stop.waits, stopStep{"the held job", wait})
			return awaitHeld, letGo
		}},
		{name: "a registry entry that does not go", waitsFor: "registry entry", inUse: "registry=1", hold: holdRegistryEntry},
		{name: "a wait after the shutdown", waitsFor: "the held last job", hold: func(t *testing.T, stop *heldStop) (awaitHeld, letGo func()) {
			wait, awaitHeld, letGo := heldWait(t)
			stop.after = func() { stop.progress.wait("the held last job", wait) }
			return awaitHeld, letGo
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			stop := newHeldStop(t)
			awaitHeld, letGo := row.hold(t, stop)
			defer letGo()
			stop.start()
			awaitHeld()
			stop.requireReport(t, row.waitsFor, row.inUse)
			letGo()
			testwait.Receive(t, "the stop to end once nothing holds it", stop.done)
		})
	}
}

func heldWait(t *testing.T) (wait, awaitHeld, letGo func()) {
	entered, release := make(chan struct{}), make(chan struct{})
	wait = func() {
		close(entered)
		<-release
	}
	awaitHeld = func() {
		t.Helper()
		testwait.Receive(t, "the stop to come to what holds it", entered)
	}
	return wait, awaitHeld, sync.OnceFunc(func() { close(release) })
}

func holdRegistryEntry(t *testing.T, stop *heldStop) (awaitHeld, letGo func()) {
	t.Helper()
	registration, err := processes.Register(t.Context(), stop.database.Pool, processes.Instance{
		Commit: "held-entry", SigningKeys: []string{"held-entry-key"}, Clock: clocktest.New(stopBegan),
	}, nil)
	if err != nil {
		t.Fatalf("register the process: %v", err)
	}
	locker, err := pgx.Connect(t.Context(), stop.database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("connect to lock the registry entry: %v", err)
	}
	t.Cleanup(func() { _ = locker.Close(context.Background()) })
	entry, err := locker.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the lock on the registry entry: %v", err)
	}
	locked := make(chan struct{})
	stop.progress.registration = registration
	stop.deregister = func() {
		if _, err := entry.Exec(context.Background(), `select from server_processes where instance = $1::uuid for update`, registration.ID); err != nil {
			t.Errorf("lock the registry entry: %v", err)
		}
		close(locked)
		if err := registration.Deregister(context.Background()); err != nil {
			t.Errorf("deregister the process: %v", err)
		}
	}
	awaitHeld = func() {
		t.Helper()
		testwait.Receive(t, "the stop to come to its registry entry", locked)
		storetest.WaitForLockWaiters(t, entry, 1)
	}
	return awaitHeld, sync.OnceFunc(func() { _ = entry.Rollback(context.Background()) })
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestAStopPastItsExitDeadlineSaysWhatIsStillOpen(t *testing.T) {
	const pastTheReport = time.Hour
	for _, row := range []struct {
		waitsFor, inUse                string
		request, connection, givenBack bool
	}{
		{waitsFor: "connections in use", inUse: "requests=1", connection: true},
		{waitsFor: "requests in flight", request: true},
		{waitsFor: "requests in flight, connections in use", inUse: "requests=1", request: true, connection: true},
		{waitsFor: "the next look at requests, document edits and connections", connection: true, givenBack: true},
	} {
		t.Run(row.waitsFor, func(t *testing.T) {
			stop := newHeldStop(t)
			stop.probes.clock, stop.probes.pause = stop.clock, pastTheReport
			answer, awaitRequest, letGo := heldWait(t)
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { answer() }))
			defer server.Close()
			defer letGo()
			stop.server = server.Config
			giveBack := func() {}
			if row.connection {
				held, err := stop.database.Pool.Acquire(t.Context())
				if err != nil {
					t.Fatalf("take a connection: %v", err)
				}
				giveBack = sync.OnceFunc(held.Release)
			}
			defer giveBack()
			if row.request {
				go func() {
					if response, err := server.Client().Get(server.URL); err == nil {
						_ = response.Body.Close()
					}
				}()
				awaitRequest()
			}
			stop.start()
			if row.request {
				stop.clock.AwaitArmedAt(t, "the wait for the requests in flight", stopBegan.Add(httpDrainBeforeDocuments))
				stop.clock.Advance(httpDrainBeforeDocuments)
			}
			stop.clock.AwaitArmedAt(t, "the pause after the look at what is still open", stop.heldSince.Add(pastTheReport))
			if row.givenBack {
				giveBack()
				testwait.Eventually(t, "the connection to be back in its pool", func() bool { return stop.database.Pool.Use().InUse == 0 })
			}
			stop.requireReport(t, row.waitsFor, row.inUse)
			letGo()
			giveBack()
			testwait.Eventually(t, "the stop to end once nothing holds it", func() bool {
				stop.clock.Advance(pastTheReport)
				return stop.ended()
			})
		})
	}
}
