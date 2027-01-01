package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue/queuetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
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
	rig := newKeptRig(t, setupPublishTestClient(t))
	parts := rig.parts(newRoleForwarder(rig.cfg), newRoleKeepGuards(), func() {})
	settings := intakeSettings{ci: ciAddress, other: workAddress, failed: failedAddress, ciInHand: 1, otherInHand: 1}
	err := parts.startIntakeReader(signalCtx, settings, routes, &webhook.WebhookConfig{}, metrics.New(), rig.cfg.logger.Slog())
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
	parts.stopPushes = func() {
		select {
		case <-parts.intakeDone:
		default:
			t.Error("the drain ended the work on pushes while the intake reader still held a delivery")
		}
	}
	atJoin := make(chan struct{})
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		stopListener(rig.cfg.logger, parts, listenerLoops{
			receiver:          &durableReceiver{},
			beforeKVLoopsWait: func() { close(atJoin) },
		})
	}()
	t.Cleanup(func() {
		cancelSignal()
		release()
		testwait.ReceiveInCleanup(t, "the listener drain to return", drained)
	})
	testwait.Receive(t, "the drain to begin joining background loops", atJoin)
	if signalCtx.Err() != nil || request.Err() == nil {
		t.Fatalf("at the drain's join: signal context error %v, request context error %v; want only the request canceled", signalCtx.Err(), request.Err())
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

func TestListenerUsesConfiguredPubSubCIHandlerLimit(t *testing.T) {
	const inHand = 128
	confirming := make(chan struct{}, 1)
	allowConfirmation := make(chan struct{})
	fixture := queuetest.NewPubSub(t, func(ctx context.Context, operation, resource string) error {
		if operation == "Acknowledge" && strings.HasSuffix(resource, "/ci-pull") {
			select {
			case confirming <- struct{}{}:
			default:
			}
			select {
			case <-allowConfirmation:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	for _, setting := range fixture.Env() {
		key, value, _ := strings.Cut(setting, "=")
		t.Setenv(key, value)
	}
	_, ciAddress := fixture.Addresses(t, "ci")
	_, otherAddress := fixture.Addresses(t, "other")
	failedAddress, _ := fixture.Addresses(t, "failed")
	t.Setenv(intakeReadCI, "PUBSUB://"+strings.TrimPrefix(ciAddress, "pubsub://"))
	t.Setenv(intakeReadOther, otherAddress)
	t.Setenv(intakeFailed, failedAddress)
	t.Setenv(intakeInHandCI, strconv.Itoa(inHand))
	t.Setenv(intakeFailureLimit, "90m")
	settings, err := readIntakeSettings(os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	work, _ := fixture.Queue(t, "ci")
	stamp := time.Now()
	for i := range inHand + 1 {
		putIntakeReplay(t, work, intakeGitHub("check_run", "capacity-"+strconv.Itoa(i), `{}`, stamp))
	}

	entered := make(chan string, inHand+1)
	finish := make(chan struct{}, 1)
	routes := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		entered <- req.Header.Get("X-GitHub-Delivery")
		select {
		case <-finish:
			w.WriteHeader(http.StatusOK)
		case <-req.Context().Done():
		}
	})
	parts := new(listenerParts)
	if err := parts.startIntakeReader(testwait.Context(t), settings, routes, &webhook.WebhookConfig{}, metrics.New(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		parts.stopIntake()
		testwait.ReceiveInCleanup(t, "the capacity reader to shut down", parts.intakeDone)
	})
	for range inHand {
		testwait.Receive(t, "a CI delivery to enter a held handler", entered)
	}
	finish <- struct{}{}
	testwait.Receive(t, "the first provider confirmation to start", confirming)
	if id, ok := testwait.Within(entered, 200*time.Millisecond); ok {
		t.Fatalf("delivery %s entered while %d deliveries were still in hand", id, inHand)
	}
	close(allowConfirmation)
	testwait.Receive(t, "the next CI delivery after the first confirmation", entered)
}
