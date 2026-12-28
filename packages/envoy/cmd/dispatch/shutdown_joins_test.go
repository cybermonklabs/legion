package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestShutdownJoinsDetachedWorkARequestStartsAfterTheBackgroundWait(t *testing.T) {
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

	backgroundJoined, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		shutdown(clock.Real(), shutdownPlan{
			server: server, documents: documentService, pool: database.Pool,
			background: []shutdownStep{{"api", func() {
				detached.Wait()
				close(backgroundJoined)
			}}},
			closeAfterDrain: detached.Close, running: noneRunning, deregister: func() {}, httpDrain: quickHTTPDrain, probes: shutdownProbes(0),
		}, time.Time{})
	}()
	testwait.Receive(t, "the background wait to return with the request still in flight", backgroundJoined)
	close(finish)
	testwait.Receive(t, "the request to start its detached work", started)
	testwait.Until(t, "shutdown to stop detached admission once HTTP drained", func() (string, bool) {
		select {
		case <-done:
			t.Fatal("shutdown returned while the detached work a request started after the background wait still ran")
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
func TestShutdownEndsWithAWarningWhileDetachedWorkIsHeldInAStatementOnASilentDatabase(t *testing.T) {
	pool, relay := relayedPool(t)
	if _, err := pool.Exec(context.Background(), "select 1"); err != nil {
		t.Fatalf("open a shared connection through the relay: %v", err)
	}
	documentService := docs.New(docs.Deps{Store: &store.Store{Pool: pool}, Events: events.NewBroker()})
	relay.freeze()
	var detached duty.Work
	detached.Go(func() { _, _ = pool.Exec(context.Background(), "select 1") })
	waitForAConnectionInUse(t, pool, "the detached work's statement taking the shared connection")

	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	began := time.Date(2026, time.December, 28, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(began)
	exitDeadline := began.Add(stopGrace - shutdownExitReserve)
	probes := shutdownProbes(0)
	probes.clock = fake
	server := &http.Server{Handler: http.NotFoundHandler()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(fake, shutdownPlan{
			server: server, documents: documentService, pool: pool, background: []shutdownStep{{"api", detached.Wait}},
			intakes: &intakeJoin{steps: []shutdownStep{{"delivery_intakes", func() {}}}}, closeAfterDrain: detached.Close,
			running: func() map[string]int { return map[string]int{"detached": detached.Running()} }, deregister: func() {},
			httpDrain: httpDrainBeforeDocuments, probes: probes,
		}, exitDeadline)
	}()
	step := func(what string, at time.Time) {
		t.Helper()
		if awaitArmedUnlessReturned(t, fake, done, fmt.Sprintf("the shutdown to arm %s, %v after it began, on the fake clock", what, at.Sub(began)), at) {
			t.Fatalf("the shutdown returned %v after it began, before it armed %s", fake.Now().Sub(began), what)
		}
		fake.Set(at)
	}
	at := began
	for probe := 1; probe <= silentProbes; probe++ {
		if probe > 1 {
			at = at.Add(probes.pause)
			step(fmt.Sprintf("the pause after probe %d", probe-1), at)
		}
		at = at.Add(probes.probeTimeout)
		step(fmt.Sprintf("probe %d's bound", probe), at)
	}
	testwait.Receive(t, fmt.Sprintf("the shutdown's return once probe %d failed with the detached work still held", silentProbes), done)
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
	pool, relay := relayedPool(t)
	if _, err := pool.Exec(context.Background(), "select 1"); err != nil {
		t.Fatalf("open a shared connection through the relay: %v", err)
	}
	documentService := docs.New(docs.Deps{Store: &store.Store{Pool: pool}, Events: events.NewBroker()})
	relay.freeze()
	release := make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(release) }))
	intakes := &intakeJoin{steps: []shutdownStep{{"delivery_intakes", sync.OnceFunc(func() { <-release })}}}

	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	began := time.Date(2026, time.December, 28, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(began)
	exitDeadline := began.Add(stopGrace - shutdownExitReserve)
	probes := shutdownProbes(0)
	probes.clock = fake
	server := &http.Server{Handler: http.NotFoundHandler()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(fake, shutdownPlan{
			server: server, documents: documentService, pool: pool, background: []shutdownStep{{"api", func() {}}}, intakes: intakes,
			closeAfterDrain: func() {}, running: noneRunning, deregister: func() {}, httpDrain: httpDrainBeforeDocuments, probes: probes,
		}, exitDeadline)
	}()
	step := func(what string, at time.Time) {
		t.Helper()
		if awaitArmedUnlessReturned(t, fake, done, fmt.Sprintf("the shutdown to arm %s, %v after it began, on the fake clock", what, at.Sub(began)), at) {
			t.Fatalf("the shutdown returned %v after it began, before it armed %s", fake.Now().Sub(began), what)
		}
		fake.Set(at)
	}
	at := began
	for probe := 1; probe <= silentProbes; probe++ {
		if probe > 1 {
			at = at.Add(probes.pause)
			step(fmt.Sprintf("the pause after probe %d", probe-1), at)
		}
		at = at.Add(probes.probeTimeout)
		step(fmt.Sprintf("probe %d's bound", probe), at)
	}
	testwait.Receive(t, fmt.Sprintf("the shutdown's return once probe %d failed with the intake still held", silentProbes), done)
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
