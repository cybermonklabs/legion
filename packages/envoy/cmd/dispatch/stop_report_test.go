package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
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
	clock     *clocktest.Fake
	database  *store.Store
	plan      shutdownPlan
	after     func()
	heldSince time.Time
	logged    logtest.Buffer
	done      chan struct{}
}

func newHeldStop(t *testing.T) *heldStop {
	t.Helper()
	stop := &heldStop{
		clock: clocktest.New(stopBegan), database: storetest.Open(t), after: func() {},
		heldSince: stopBegan.Add(httpDrainBeforeDocuments + 3*time.Second), done: make(chan struct{}),
	}
	stop.plan = shutdownPlan{
		progress: stopProgressOn(t, stop.clock), server: &http.Server{}, pool: stop.database.Pool,
		documents:     docs.New(docs.Deps{Store: stop.database, Events: events.NewBroker()}),
		background:    []stopStep{{"the job that ends", func() { stop.clock.Set(stop.heldSince) }}},
		stopAdmission: func() {}, running: noneRunning, deregister: func() {},
		httpDrain: httpDrainBeforeDocuments, probes: shutdownProbes(0),
	}
	logtest.SetDefault(t, slog.NewJSONHandler(&stop.logged, nil))
	return stop
}

func (s *heldStop) exitDeadline() time.Time { return stopBegan.Add(stopGrace - shutdownExitReserve) }

func (s *heldStop) start() {
	go func() {
		defer close(s.done)
		shutdown(s.plan, s.exitDeadline())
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
	if s.clock.Now().Before(s.exitDeadline()) {
		s.clock.Set(s.exitDeadline())
	}
	if said := s.logged.Lines(line); said != "" {
		t.Errorf("the stop reports before %v after its exit deadline, when its own limits end: %s", stopReportAfter, said)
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

func (s *heldStop) passHeldStep(t *testing.T, name string) {
	t.Helper()
	s.clock.Set(s.exitDeadline().Add(drainPollInterval))
	logtest.AwaitLogged(t, &s.logged, "the stop to give the held step up", joinsPastDeadlineWarning)
	var said struct {
		WaitingFor []string `json:"waiting_for"`
	}
	if err := json.Unmarshal([]byte(s.logged.Lines(joinsPastDeadlineWarning)), &said); err != nil || !slices.Equal(said.WaitingFor, []string{name}) {
		t.Fatalf("the stop gave up %q (%v), want %q alone:\n%s", said.WaitingFor, err, name, s.logged.String())
	}
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestAStopPastItsExitDeadlineNamesTheStepThatHoldsIt(t *testing.T) {
	for _, row := range []struct {
		name, waitsFor, inUse string
		hold                  func(t *testing.T, stop *heldStop) (awaitHeld, letGo func())
	}{
		{name: "a registry entry that does not go", waitsFor: "registry entry", inUse: "registry=1", hold: holdRegistryEntry},
		{name: "a wait after the shutdown", waitsFor: "the held last job", hold: func(t *testing.T, stop *heldStop) (awaitHeld, letGo func()) {
			wait, awaitHeld, letGo := heldWait(t)
			stop.after = func() { stop.plan.progress.wait("the held last job", wait) }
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
	stop.plan.progress.registration = registration
	stop.plan.deregister = func() {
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

type neverClosed struct{ released <-chan struct{} }

func (c neverClosed) Close() { <-c.released }

func (c neverClosed) CaptureClose() (closeIt, release, joinTransport func()) {
	return c.Close, func() {}, func() {}
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestAConnectionThatNeverClosesIsNamedAndTheProcessStillEndsBeforeTheKill(t *testing.T) {
	const held = "NATS connection of private-projects"
	stop := newHeldStop(t)
	released := make(chan struct{})
	defer close(released)
	exit := &clientExit{clk: stop.clock, name: "private-projects", client: neverClosed{released}}
	state := &startupState{privateProjectsCaptured: exit.closeCaptured, closePrivateProjects: exit.close}
	stop.plan.continuation = state.normalIdleContinuation()
	lastWaits := make(chan struct{})
	stop.after = func() {
		close(lastWaits)
		stop.plan.progress.wait("NATS connections", func() { state.closeExitClients(func() {}) })
	}
	stop.start()
	closeBound := stop.heldSince.Add(natsExitCloseBound)
	stop.clock.AwaitArmedAt(t, "the bound of the connection's close", closeBound)
	stop.clock.Set(closeBound)
	logtest.AwaitLogged(t, &stop.logged, "the close to pass its bound", "dispatch: NATS close timed out at exit")
	stop.requireReport(t, held, "")
	passed := stop.exitDeadline().Add(2 * natsExitCloseBound)
	stop.clock.AwaitArmedAt(t, "the bound of the connections' work", passed)
	stop.clock.Set(passed)
	testwait.Receive(t, "the shutdown to go on past the held connection", lastWaits)
	if line := stop.logged.Lines(exitUnfinishedWarning); !strings.Contains(line, `"waiting_for":["`+held+`"]`) {
		t.Errorf("the shutdown logged %q, want a WARN that names %q", line, held)
	}
	last := stop.exitDeadline().Add(lastWaitAfterExit)
	stop.clock.AwaitArmedAt(t, "the last wait for the held connection", last)
	stop.clock.Set(last)
	testwait.Receive(t, "the process to end with the connection still held", stop.done)
	if kill := stopBegan.Add(stopGrace); !stop.clock.Now().Before(kill) {
		t.Errorf("the process ended at %s, want it gone before the kill at %s", stop.clock.Now(), kill)
	}
}

func (s *heldStop) holdRequest(t *testing.T) (letGo func()) {
	t.Helper()
	answer, awaitRequest, letGo := heldWait(t)
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { answer() }))
	t.Cleanup(server.Close)
	t.Cleanup(letGo)
	s.plan.server = server.Config
	go func() {
		if response, err := server.Client().Get(server.URL); err == nil {
			_ = response.Body.Close()
		}
	}()
	awaitRequest()
	return letGo
}

func (s *heldStop) passHTTPDrain(t *testing.T) {
	t.Helper()
	s.clock.AwaitArmedAt(t, "the wait for the requests in flight", stopBegan.Add(httpDrainBeforeDocuments))
	s.clock.Advance(httpDrainBeforeDocuments)
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestAStopGivesAJobUpAtItsExitDeadlineAndThenNamesOnlyWhatItStillWaitsFor(t *testing.T) {
	const givenUp = "the held job"
	start := func(t *testing.T, stop *heldStop, request bool) (endJob, awaitNextJob func()) {
		t.Helper()
		held, awaitHeld, endJob := heldWait(t)
		next, awaitNextJob, endNextJob := heldWait(t)
		t.Cleanup(endNextJob)
		t.Cleanup(endJob)
		stop.plan.background = []stopStep{{givenUp, held}, {"the job after it", next}}
		stop.start()
		if request {
			stop.passHTTPDrain(t)
		}
		awaitHeld()
		stop.passHeldStep(t, givenUp)
		return endJob, awaitNextJob
	}
	t.Run("a job that does not end", func(t *testing.T) {
		stop := newHeldStop(t)
		start(t, stop, false)
		testwait.Receive(t, "the stop to go on past the job", stop.done)
	})
	t.Run("then the registry entry", func(t *testing.T) {
		stop := newHeldStop(t)
		awaitHeld, letGo := holdRegistryEntry(t, stop)
		defer letGo()
		endJob, awaitNextJob := start(t, stop, false)
		awaitHeld()
		endJob()
		awaitNextJob()
		stop.heldSince = stop.exitDeadline().Add(drainPollInterval)
		stop.requireReport(t, "registry entry", "registry=1")
		letGo()
		testwait.Receive(t, "the stop to end once nothing holds it", stop.done)
	})
	t.Run("then a request in flight", func(t *testing.T) {
		stop := newHeldStop(t)
		letGo := stop.holdRequest(t)
		endJob, awaitNextJob := start(t, stop, true)
		endJob()
		awaitNextJob()
		stop.heldSince = stopBegan.Add(httpDrainBeforeDocuments)
		stop.requireReport(t, "requests in flight", "")
		letGo()
		testwait.Receive(t, "the stop to end once nothing holds it", stop.done)
	})
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestAStopPastItsExitDeadlineSaysWhatIsStillOpen(t *testing.T) {
	const pastTheReport = time.Hour
	for _, row := range []struct {
		waitsFor, inUse                     string
		request, connection, givenBack, job bool
	}{
		{waitsFor: "connections in use", inUse: "requests=1", connection: true},
		{waitsFor: "requests in flight", request: true},
		{waitsFor: "requests in flight, connections in use", inUse: "requests=1", request: true, connection: true},
		{waitsFor: "the held job, requests in flight", request: true, job: true},
		{waitsFor: "the next look at requests and connections", connection: true, givenBack: true},
	} {
		t.Run(row.waitsFor, func(t *testing.T) {
			stop := newHeldStop(t)
			stop.plan.probes.clock, stop.plan.probes.pause = stop.clock, pastTheReport
			first, _, endFirst := heldWait(t)
			held, awaitJob, endJob := heldWait(t)
			defer endJob()
			defer endFirst()
			stop.plan.background = nil
			if row.job {
				stop.plan.background = []stopStep{{"the job that ends", first}, {"the held job", held}}
			}
			answerRequest, giveBack := func() {}, func() {}
			if row.connection {
				held, err := stop.database.Pool.Acquire(t.Context())
				if err != nil {
					t.Fatalf("take a connection: %v", err)
				}
				giveBack = sync.OnceFunc(held.Release)
			}
			defer giveBack()
			if row.request {
				answerRequest = stop.holdRequest(t)
			}
			stop.start()
			looked := stopBegan
			if row.request {
				stop.passHTTPDrain(t)
				looked = looked.Add(httpDrainBeforeDocuments)
			}
			stop.clock.AwaitArmedAt(t, "the pause after the look at what is still open", looked.Add(pastTheReport))
			if row.job {
				stop.clock.Set(stop.heldSince)
				endFirst()
				awaitJob()
			} else {
				stop.heldSince = looked
			}
			if row.givenBack {
				giveBack()
				testwait.Eventually(t, "the connection to be back in its pool", func() bool { return stop.database.Pool.Use().InUse == 0 })
			}
			stop.requireReport(t, row.waitsFor, row.inUse)
			endJob()
			answerRequest()
			giveBack()
			testwait.Eventually(t, "the stop to end once nothing holds it", func() bool {
				stop.clock.Advance(pastTheReport)
				return stop.ended()
			})
		})
	}
}
