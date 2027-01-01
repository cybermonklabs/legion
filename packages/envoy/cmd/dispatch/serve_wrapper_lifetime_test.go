package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestServeUntilStoppedJoinsTheServingWrapperAfterItsErrorWasPublished(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
	server := &http.Server{}
	serving := startServing(ctx, func() {
		cancel()
		close(entered)
		<-release
	}, server, listener)
	testwait.Receive(t, "the serving wrapper to publish its error and enter cancellation", entered)
	calling, returned := make(chan uint64, 1), make(chan error, 1)
	background, finished := make(chan struct{}), make(chan struct{})
	go func() {
		calling <- goroutinetest.ID()
		_, err := serveUntilStopped(ctx, cancel, serving, nil, func(time.Time) {}, shutdownPlan{
			progress: stopProgressOn(t, clock.Real()),
			server:   server, documents: service, pool: database.Pool,
			background: []stopStep{{"background", func() { close(background) }}}, stopAdmission: func() {},
			running: noneRunning, deregister: func() {}, httpDrain: httpDrainBeforeDocuments, probes: shutdownProbes(0),
			continuation: shutdownContinuation{
				normalIdle:       func() { t.Error("normal-only continuation ran despite the serving wrapper's error") },
				finishBackground: func() { close(finished) },
			},
		})
		returned <- err
	}()
	caller := testwait.Receive(t, "the shutdown caller to start", calling)
	testwait.Receive(t, "shutdown to finish its background phase", background)
	testwait.Until(t, "shutdown to join the serving wrapper after publishing its error", func() (string, bool) {
		select {
		case got := <-returned:
			t.Fatalf("shutdown returned %v while the serving wrapper still ran its cancellation", got)
		default:
		}
		trace, live := goroutinetest.Trace(caller)
		return trace, live && strings.Contains(trace, "[chan receive]") && strings.Contains(trace, ".serveUntilStopped.func1(")
	})
	finish()
	if got := testwait.Receive(t, "shutdown to return the serving error after its wrapper returned", returned); !errors.Is(got, net.ErrClosed) {
		t.Fatalf("shutdown returned %v, want the serving error %v", got, net.ErrClosed)
	}
	select {
	case <-finished:
	default:
		t.Error("shutdown returned without the common background finish after the serving wrapper's error")
	}
}

//nolint:paralleltest // it replaces the process-wide default logger (logtest.SetDefault).
func TestServeUntilStoppedWaitsForTheServingWrapperToPublishItsLateError(t *testing.T) {
	for _, row := range []struct {
		name string
		loss error
	}{
		{name: "cancelled"},
		{name: "registration_lost", loss: errors.New("initial lost-registration cause")},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			service := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			if err := listener.Close(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			finish := sync.OnceFunc(func() { close(release) })
			defer finish()
			logtest.SetDefault(t, &heldServeErrorLog{entered: entered, release: release})
			server := &http.Server{}
			serving := startServing(ctx, cancel, server, listener)
			testwait.Receive(t, "the serving wrapper to hold its Serve error in its error log before publishing it", entered)
			var lost chan error
			if row.loss == nil {
				cancel()
			} else {
				lost = make(chan error, 1)
				lost <- row.loss
			}
			calling, returned := make(chan uint64, 1), make(chan error, 1)
			background, finished := make(chan struct{}), make(chan struct{})
			go func() {
				calling <- goroutinetest.ID()
				_, err := serveUntilStopped(ctx, cancel, serving, lost, func(time.Time) {}, shutdownPlan{
					progress: stopProgressOn(t, clock.Real()),
					server:   server, documents: service, pool: database.Pool,
					background: []stopStep{{"background", func() { close(background) }}}, stopAdmission: func() {},
					running: noneRunning, deregister: func() {}, httpDrain: httpDrainBeforeDocuments, probes: shutdownProbes(0),
					continuation: shutdownContinuation{
						normalIdle:       func() { t.Error("normal-only continuation ran despite the serving wrapper's late error") },
						finishBackground: func() { close(finished) },
					},
				})
				returned <- err
			}()
			caller := testwait.Receive(t, "the shutdown caller to start", calling)
			testwait.Receive(t, "shutdown to finish its background phase", background)
			testwait.Until(t, "shutdown to wait for the serving wrapper's unpublished error", func() (string, bool) {
				select {
				case got := <-returned:
					t.Fatalf("shutdown returned %v while the serving wrapper still owed its Serve error", got)
				default:
				}
				trace, live := goroutinetest.Trace(caller)
				return trace, live && strings.Contains(trace, "[chan receive]") && strings.Contains(trace, ".serveUntilStopped.func1(")
			})
			finish()
			if got := testwait.Receive(t, "shutdown to return the late serving error after its wrapper returned", returned); !errors.Is(got, net.ErrClosed) {
				t.Fatalf("shutdown returned %v, want the late serving error %v", got, net.ErrClosed)
			}
			select {
			case <-finished:
			default:
				t.Error("shutdown returned without the common background finish after the serving wrapper's late error")
			}
		})
	}
}

func TestServeUntilStoppedRetainsTheInitiallySelectedRegistrationLoss(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := errors.New("first lost-registration cause")
	later := errors.New("later lost-registration cause")
	lost := make(chan error, 2)
	lost <- first
	selected, release := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
	server := &http.Server{}
	serving := startServing(ctx, cancel, server, listener)
	returned, finished := make(chan error, 1), make(chan struct{})
	go func() {
		_, err := serveUntilStopped(ctx, cancel, serving, lost, func(time.Time) {
			close(selected)
			<-release
		}, shutdownPlan{
			progress: stopProgressOn(t, clock.Real()),
			server:   server, documents: service, pool: database.Pool,
			stopAdmission: func() {}, running: noneRunning, deregister: func() {}, httpDrain: httpDrainBeforeDocuments,
			probes: shutdownProbes(0),
			continuation: shutdownContinuation{
				normalIdle:       func() { t.Error("normal-only continuation ran despite the initially selected registration loss") },
				finishBackground: func() { close(finished) },
			},
		})
		returned <- err
	}()
	testwait.Receive(t, "shutdown to select the first registration loss before arming exit", selected)
	lost <- later
	finish()
	if got := testwait.Receive(t, "shutdown to return the initially selected registration loss", returned); !errors.Is(got, first) {
		t.Fatalf("shutdown returned %v, want the initially selected cause %v, not the later cause %v", got, first, later)
	}
	select {
	case <-finished:
	default:
		t.Error("shutdown returned without the common background finish after the initially selected registration loss")
	}
}

type heldServeErrorLog struct {
	logtest.Recorder
	entered chan<- struct{}
	release <-chan struct{}
}

func (h *heldServeErrorLog) Handle(ctx context.Context, record slog.Record) error {
	if record.Level == slog.LevelError && record.Message == "dispatch: serve" {
		close(h.entered)
		<-h.release
	}
	return h.Recorder.Handle(ctx, record)
}
