package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestShutdownJoinsDetachedWorkARequestStartsWhileHTTPDrains(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documentService := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	var detached duty.Work
	entered, finish := make(chan struct{}), make(chan struct{})
	started, release := make(chan struct{}), make(chan struct{})
	worked := make(chan error, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-finish
		if !detached.Go(func() {
			close(started)
			<-release
			_, err := database.Pool.Exec(context.Background(), "select 1")
			worked <- err
		}) {
			worked <- errors.New("the detached work was refused")
			close(started)
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the request in flight: %v", err)
	}
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listener) }()
	go func() {
		if response, err := http.Post("http://"+listener.Addr().String()+"/", "text/plain", nil); err == nil {
			_ = response.Body.Close()
		}
	}()
	testwait.Receive(t, "the request to start", entered)

	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(shutdownPlan{
			progress: stopProgressOn(t, clock.Real()),
			server:   server, documents: documentService, pool: database.Pool, background: []stopStep{{"api", detached.Wait}},
			stopAdmission: detached.Stop, running: noneRunning, deregister: func() {}, httpDrain: httpDrainBeforeDocuments, probes: shutdownProbes(0),
		}, time.Now().Add(stopGrace-shutdownExitReserve))
	}()
	_ = testwait.Until(t, "HTTP's drain to close the listener with the request still in flight", func() (error, bool) {
		conn, err := net.Dial("tcp", listener.Addr().String())
		if err == nil {
			_ = conn.Close()
		}
		return err, err != nil
	})
	if detached.Stopped() {
		t.Fatal("shutdown stopped detached admission while HTTP still drained, before its drain bound")
	}
	close(finish)
	testwait.Receive(t, "the request to start its detached work", started)
	testwait.Until(t, "shutdown to stop detached admission once HTTP drained", func() (string, bool) {
		select {
		case <-done:
			t.Fatal("shutdown returned while the detached work a request started as HTTP drained still ran")
		default:
		}
		return "detached admission still open", detached.Stopped()
	})
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err != nil {
		t.Fatalf("the pool closed while the detached work still ran: %v", err)
	}
	select {
	case <-done:
		t.Fatal("shutdown returned while the detached work still ran")
	default:
	}
	close(release)
	if err := testwait.Receive(t, "the detached work's statement", worked); err != nil {
		t.Fatalf("the detached work's statement failed: %v", err)
	}
	testwait.Receive(t, "shutdown to return once the detached work returned", done)
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err == nil {
		t.Fatal("shutdown left the pool open")
	}
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestShutdownPassesAHeldStepAtTheExitDeadline(t *testing.T) {
	for _, row := range []struct {
		name    string
		request bool
	}{{"with no request in flight", false}, {"once the request in flight is answered", true}} {
		t.Run(row.name, func(t *testing.T) { shutdownPassesAHeldStep(t, row.request) })
	}
}

func shutdownPassesAHeldStep(t *testing.T, requestInFlight bool) {
	database := storetest.Open(t)
	documentService := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	arrived, answer := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(arrived)
		<-answer
	}))
	defer server.Close()
	answerRequest := sync.OnceFunc(func() { close(answer) })
	defer answerRequest()
	answered := make(chan error, 1)
	if requestInFlight {
		go func() {
			response, err := server.Client().Get(server.URL)
			if err == nil {
				err = response.Body.Close()
			}
			answered <- err
		}()
		testwait.Receive(t, "the request to reach its handler", arrived)
	}
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	entered, release, stepped := make(chan error, 1), make(chan struct{}), make(chan struct{})
	defer func() {
		close(release)
		<-stepped
	}()
	mergeBot := stopStep{"merge_bot", func() {
		defer close(stepped)
		connection, err := database.Pool.Acquire(context.Background())
		entered <- err
		<-release
		if err == nil {
			connection.Release()
		}
	}}
	began := time.Date(2026, time.December, 30, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(began)
	exitDeadline := began.Add(stopGrace - shutdownExitReserve)
	passAt := exitDeadline.Add(drainPollInterval)
	deregistered := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(shutdownPlan{
			progress: stopProgressOn(t, fake),
			server:   server.Config, documents: documentService, pool: database.Pool, background: []stopStep{{"api", func() {}}, mergeBot},
			stopAdmission: func() {}, running: func() map[string]int { return map[string]int{"detached": 2} },
			deregister: func() { deregistered = true }, httpDrain: httpDrainBeforeDocuments, probes: shutdownProbes(0),
		}, exitDeadline)
	}()
	if requestInFlight {
		fake.AwaitArmedAt(t, "shutdown's HTTP drain bound", began.Add(httpDrainBeforeDocuments))
		fake.Advance(httpDrainBeforeDocuments)
	}
	if err := testwait.Receive(t, "the merge bot's step to hold a connection", entered); err != nil {
		t.Fatalf("take the merge bot's connection: %v", err)
	}
	fake.Set(passAt.Add(-time.Nanosecond))
	if _, returned := testwait.Within(done, 2*drainPollInterval); returned {
		t.Fatal("shutdown passed the held step before the API's own join had one poll after the exit deadline to end")
	}
	if line := logged.Lines(joinsPastDeadlineWarning); line != "" {
		t.Fatalf("shutdown warned of the held step before it passed it: %s", line)
	}
	fake.Set(passAt)
	if requestInFlight {
		logtest.AwaitLogged(t, &logged, "the warning one poll after the exit deadline", joinsPastDeadlineWarning)
		if _, returned := testwait.Within(done, 2*drainPollInterval); returned {
			t.Fatal("shutdown returned while a request was in flight")
		}
		answerRequest()
		if err := testwait.Receive(t, "the request's answer", answered); err != nil {
			t.Errorf("the request in flight at the exit deadline got no answer: %v", err)
		}
	}
	testwait.Receive(t, "shutdown to return one poll after the exit deadline with the step still held", done)
	line := logged.Lines(joinsPastDeadlineWarning)
	var warning struct {
		Level       string   `json:"level"`
		WaitingFor  []string `json:"waiting_for"`
		Detached    int      `json:"detached"`
		Connections int      `json:"connections_in_use"`
	}
	if strings.Count(line, joinsPastDeadlineWarning) != 1 || json.Unmarshal([]byte(line), &warning) != nil || warning.Level != "WARN" ||
		!slices.Equal(warning.WaitingFor, []string{"merge_bot"}) || warning.Detached != 2 || warning.Connections != 1 {
		t.Errorf("shutdown logged %q, want one WARN naming the held merge_bot step, two detached works and its one connection:\n%s", line, logged.String())
	}
	if !deregistered {
		t.Error("shutdown passed the held step without deregistering the process")
	}
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err != nil {
		t.Errorf("shutdown closed the pool the held step still uses: %v", err)
	}
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestShutdownPassesAHeldIdleExitAfterTheReserveForNATS(t *testing.T) {
	database := storetest.Open(t)
	documentService := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer func() {
		close(release)
		<-finished
	}()
	began := time.Date(2026, time.December, 30, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(began)
	exitDeadline := began.Add(stopGrace - shutdownExitReserve)
	deregistered := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(shutdownPlan{
			progress: stopProgressOn(t, fake),
			server:   server.Config, documents: documentService, pool: database.Pool,
			stopAdmission: func() {}, running: noneRunning, deregister: func() { deregistered = true },
			httpDrain: httpDrainBeforeDocuments, probes: shutdownProbes(0),
			continuation: shutdownContinuation{finishBackground: func() {
				defer close(finished)
				close(entered)
				<-release
			}},
		}, exitDeadline)
	}()
	testwait.Receive(t, "the idle exit to begin", entered)
	by := exitDeadline.Add(2 * natsExitCloseBound)
	fake.AwaitArmedAt(t, "shutdown's wait for the idle exit", by)
	fake.Set(by.Add(-time.Nanosecond))
	if _, returned := testwait.Within(done, 2*drainPollInterval); returned {
		t.Fatal("shutdown passed the held idle exit before its bound")
	}
	fake.Set(by)
	testwait.Receive(t, "shutdown to return with the idle exit still held", done)
	if line := logged.Lines(exitUnfinishedWarning); strings.Count(line, `"level":"WARN"`) != 1 || !strings.Contains(line, `"waiting_for":["`+natsExit+`"]`) {
		t.Errorf("shutdown logged %q, want one WARN naming the held idle exit:\n%s", line, logged.String())
	}
	if !deregistered {
		t.Error("shutdown passed the held idle exit without deregistering the process")
	}
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err != nil {
		t.Errorf("shutdown closed the pool the held idle exit can still use: %v", err)
	}
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestShutdownEndsWithAWarningWhileDetachedWorkIsHeldInAStatementOnASilentDatabase(t *testing.T) {
	pool, documentService := silentDatabase(t)
	var detached duty.Work
	detached.Go(func() { _, _ = pool.Exec(context.Background(), "select 1") })
	waitForAConnectionInUse(t, pool, "the detached work's statement taking the shared connection")

	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	shutdownOnASilentDatabase(t, shutdownPlan{
		server: &http.Server{Handler: http.NotFoundHandler()}, documents: documentService, pool: pool, background: []stopStep{{"api", detached.Wait}},
		intakes: &intakeJoin{steps: []stopStep{{"delivery_intakes", func() {}}}}, stopAdmission: detached.Stop,
		running: func() map[string]int { return map[string]int{"detached": detached.Running()} }, deregister: func() {},
	}, "the detached work still held", false)
	if !strings.Contains(logged.String(), `"msg":"dispatch: exit with database connections still in use once the database stopped answering"`) {
		t.Errorf("the shutdown did not say it exits because the database stopped answering:\n%s", logged.String())
	}
	line := logged.Lines(stillJoiningWarning)
	var warning struct {
		Level      string   `json:"level"`
		WaitingFor []string `json:"waiting_for"`
		Detached   int      `json:"detached"`
	}
	if strings.Count(line, stillJoiningWarning) != 1 || json.Unmarshal([]byte(line), &warning) != nil || warning.Level != "WARN" ||
		!slices.Equal(warning.WaitingFor, []string{"api"}) || warning.Detached != 1 {
		t.Fatalf("shutdown logged %q, want one WARN waiting for the API's joins alone, the one step that started and is held, with one detached work:\n%s", line, logged.String())
	}
	t.Logf("shutdown logged: %s", line)
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestAfterTheDatabaseFallsSilentTheIntakeStopOnExitLeavesTheHeldIntakeToShutdown(t *testing.T) {
	pool, documentService := silentDatabase(t)
	release := make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(release) }))
	intakes := &intakeJoin{steps: []stopStep{{"delivery_intakes", sync.OnceFunc(func() { <-release })}}}

	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	shutdownOnASilentDatabase(t, shutdownPlan{
		server: &http.Server{Handler: http.NotFoundHandler()}, documents: documentService, pool: pool, background: []stopStep{{"api", func() {}}}, intakes: intakes,
		stopAdmission: func() {}, running: noneRunning, deregister: func() {},
	}, "the intake still held", false)
	line := logged.Lines(stillJoiningWarning)
	var warning struct {
		Level      string   `json:"level"`
		WaitingFor []string `json:"waiting_for"`
	}
	if strings.Count(line, stillJoiningWarning) != 1 || json.Unmarshal([]byte(line), &warning) != nil || warning.Level != "WARN" ||
		!slices.Equal(warning.WaitingFor, []string{"delivery_intakes"}) {
		t.Fatalf("shutdown logged %q, want one WARN naming the held delivery intakes alone:\n%s", line, logged.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stopIntakesOnExit(cancel, intakes)
	}()
	testwait.Receive(t, "the intake stop on exit to return without waiting again for the intake the shutdown gave up on", stopped)
	if ctx.Err() == nil {
		t.Fatal("the intake stop on exit returned with the process context still live")
	}
}
