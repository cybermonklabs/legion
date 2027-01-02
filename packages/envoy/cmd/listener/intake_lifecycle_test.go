package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/queue/queuetest"
	"github.com/sjawhar/envoy/internal/listener/intakerun"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

func TestListenerDrainGivesBackIntakeWhenSignalContextIsLive(t *testing.T) {
	stamp := time.Now()
	var failedAddress, workAddress string
	var failedWrites atomic.Int32
	deleted := make(chan struct{}, 2)
	fixture := queuetest.NewSQS(t, func() time.Time { return stamp }, func(_ context.Context, operation, resource string) error {
		if operation == "SendMessage" && resource == failedAddress {
			failedWrites.Add(1)
		}
		if operation == "DeleteMessage" && resource == workAddress {
			deleted <- struct{}{}
		}
		return nil
	})
	for _, setting := range fixture.Env() {
		key, value, _ := strings.Cut(setting, "=")
		t.Setenv(key, value)
	}
	_, ciAddress := fixture.Addresses(t, "ci")
	_, workAddress = fixture.Addresses(t, "other")
	failedAddress, _ = fixture.Addresses(t, "failed")
	work, workReader := fixture.Queue(t, "other")
	_, failedReader := fixture.Queue(t, "failed")
	ctx := testwait.Context(t)
	signalCtx, cancelSignal := context.WithCancel(ctx)
	t.Cleanup(cancelSignal)

	const controlID, lateID = "422-while-serving", "422-during-drain"
	started := make(chan context.Context, 1)
	answer := make(chan struct{})
	release := sync.OnceFunc(func() { close(answer) })
	routes := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("X-GitHub-Delivery") == lateID {
			started <- req.Context()
			<-answer
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
	})
	logger := logging.NewWithWriter("test-machine", io.Discard)
	parts := listenerParts{server: &http.Server{ReadHeaderTimeout: time.Second}, client: parttest.Client(t)}
	env := map[string]string{
		"ENVOY_INTAKE_READ_CI": ciAddress, "ENVOY_INTAKE_READ_OTHER": workAddress, "ENVOY_INTAKE_FAILED": failedAddress,
		"ENVOY_INTAKE_IN_HAND_CI": "1", "ENVOY_INTAKE_IN_HAND_OTHER": "1",
	}
	settings, err := intakerun.ReadSettings(func(name string) (string, bool) {
		value, set := env[name]
		return value, set
	})
	if err != nil {
		t.Fatal(err)
	}
	parts.stopIntake, parts.intakeDone, err = intakerun.Start(signalCtx, settings, routes, &webhook.WebhookConfig{}, metrics.New(), logger.Slog())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancelSignal()
		release()
		testwait.ReceiveInCleanup(t, "the intake reader to return", parts.intakeDone)
	})
	put := func(id string) {
		t.Helper()
		item := delivery.Stored{
			Route: delivery.GitHub, Received: stamp, Body: []byte(`{}`),
			Header: http.Header{"X-Github-Event": {"push"}, "X-Github-Delivery": {id}},
		}
		if err := work.Put(ctx, item.Message()); err != nil {
			t.Fatal(err)
		}
	}
	put(controlID)
	testwait.Receive(t, "the listener to confirm the ordinary 422", deleted)
	setAside, err := failedReader.Take(ctx, 1)
	if err != nil || len(setAside) != 1 || setAside[0].Message().Attributes[delivery.AttrID] != controlID ||
		setAside[0].Message().Attributes[delivery.AttrFailure] != "http_422" || failedWrites.Load() != 1 {
		t.Fatalf("ordinary 422 made %d failed-queue writes, read %d deliveries, error %v", failedWrites.Load(), len(setAside), err)
	}

	put(lateID)
	request := testwait.Receive(t, "the late delivery to reach the listener handler", started)
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		stopListener(logger, parts)
	}()
	t.Cleanup(func() {
		cancelSignal()
		release()
		testwait.ReceiveInCleanup(t, "the listener drain to return", drained)
	})
	testwait.Receive(t, "the drain to cancel the late delivery's request", request.Done())
	if signalCtx.Err() != nil {
		t.Fatalf("the drain ended the signal context too: %v", signalCtx.Err())
	}
	release()
	testwait.Receive(t, "the listener to drain after the late 422", drained)
	if failedWrites.Load() != 1 || len(deleted) != 0 {
		t.Fatalf("the late 422 made %d extra failed-queue writes and %d confirmations", failedWrites.Load()-1, len(deleted))
	}
	returned, err := workReader.Take(ctx, 1)
	if err != nil || len(returned) != 1 || returned[0].Message().Attributes[delivery.AttrID] != lateID {
		t.Fatalf("read back %d work deliveries after the drain, error %v; want %s immediately visible", len(returned), err, lateID)
	}
}
