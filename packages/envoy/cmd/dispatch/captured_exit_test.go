package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func connectPrivateProjects(t *testing.T, url string) *envoybus.PrivateProjects {
	t.Helper()
	bucket, err := envoybus.ConnectPrivateProjects("test-private-projects", []string{url}, func(string) (string, bool) { return "", false }, natscred.Credential{})
	if err != nil {
		t.Fatalf("connect the private-projects client: %v", err)
	}
	t.Cleanup(bucket.Close)
	testwait.Eventually(t, "the private-projects client to connect", bucket.Connected)
	return bucket
}

func connectOutbox(t *testing.T, url string) *bus.ReplyPath {
	t.Helper()
	path, err := bus.DialReplyPath([]string{url}, bus.SharedInbox(), func(time.Duration) {})
	if err != nil {
		t.Fatalf("connect the outbox's reply path: %v", err)
	}
	t.Cleanup(path.Close)
	testwait.Eventually(t, "the outbox's reply path to confirm its inbox", path.Connected)
	return path
}

func connectRoleServiceClient(t *testing.T, url string) *envoybus.RoleService {
	t.Helper()
	caller, err := dispatchenvoy.NewRoleCaller("captured-exit")
	if err != nil {
		t.Fatalf("name the role service's caller: %v", err)
	}
	client, err := connectRoleService(caller, []string{url}, func(string) (string, bool) { return "", false }, natscred.Credential{})
	if err != nil {
		t.Fatalf("connect the role service's client: %v", err)
	}
	t.Cleanup(client.Close)
	if err := client.AwaitReplies(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the role service's replies: %v", err)
	}
	return client
}

func TestAnExitCloseAfterTheCaptureRunsNoSecondClose(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	for _, client := range []struct {
		name   string
		exiter func(t *testing.T, clk clock.Clock) (closeCaptured, closeDeferred func())
	}{
		{name: "publisher", exiter: func(t *testing.T, clk clock.Clock) (func(), func()) {
			exit := &publisherExit{clk: clk, client: connectDispatchPublisher(t, url, url)}
			return exit.closeCaptured, exit.close
		}},
		{name: "private-projects", exiter: func(t *testing.T, clk clock.Clock) (func(), func()) {
			exit := &clientExit{clk: clk, name: "private-projects", client: connectPrivateProjects(t, url)}
			return exit.closeCaptured, exit.close
		}},
		{name: "outbox", exiter: func(t *testing.T, clk clock.Clock) (func(), func()) {
			exit := &clientExit{clk: clk, name: "outbox", client: connectOutbox(t, url)}
			return exit.closeCaptured, exit.close
		}},
		{name: "role-service", exiter: func(t *testing.T, clk clock.Clock) (func(), func()) {
			exit := &clientExit{clk: clk, name: "role-service", client: connectRoleServiceClient(t, url)}
			return exit.closeCaptured, exit.close
		}},
	} {
		t.Run(client.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			closeCaptured, closeDeferred := client.exiter(t, fake)
			testwait.Returns(t, "the normal-idle captured close", closeCaptured)
			observers := fake.Arms()
			testwait.Returns(t, "the deferred close after the capture", closeDeferred)
			if more := fake.Arms() - observers; more != 0 {
				t.Fatalf("the deferred close after the capture armed %d more close observer(s), want none", more)
			}
		})
	}
}

func TestNormalIdleOrdersItsFinalizersAndCapturesBeforeTheBackgroundWait(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	publisher := connectDispatchPublisher(t, url, url)
	bucket := connectPrivateProjects(t, url)
	outbox := connectOutbox(t, url)
	held := make(chan struct{})
	releaseTail := sync.OnceFunc(func() { close(held) })
	if !bus.GoOnConnection(context.Background(), publisher.Connection(), func(context.Context) { <-held }) {
		t.Fatal("control: the publisher's connection refused a transport tail before capture")
	}
	t.Cleanup(releaseTail)
	var mu sync.Mutex
	var order []string
	record := func(step string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, step)
	}
	recorded := func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(order, ", ")
	}
	outboxStopped, writerStopped, producerHeld, ciEnded := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	releaseOutbox := sync.OnceFunc(func() { record("outbox"); close(outboxStopped) })
	releaseProducer := sync.OnceFunc(func() { close(producerHeld) })
	releaseWriter := sync.OnceFunc(func() { record("writer"); close(writerStopped) })
	bodyHeld := make(chan struct{})
	releaseBody := sync.OnceFunc(func() { close(bodyHeld) })
	privateHeld, privateEntered := make(chan struct{}), make(chan struct{})
	releasePrivate := sync.OnceFunc(func() { close(privateHeld) })
	privateExit := &clientExit{clk: clock.Real(), name: "private-projects", client: bucket}
	var receiptsBeforeCapture, backgroundAfterClose, backgroundAfterPrivate, backgroundAfterOutbox atomic.Bool
	state := &startupState{
		outboxStopped:          outboxStopped,
		publisherExit:          &publisherExit{clk: clock.Real(), client: publisher},
		outboxExit:             &clientExit{clk: clock.Real(), name: "outbox", client: outbox},
		privateProjectsStopped: writerStopped,
		privateProjectsCaptured: func() {
			record("private")
			close(privateEntered)
			<-privateHeld
			privateExit.closeCaptured()
		},
		stopCIPolling:  func() { record("ci"); close(ciEnded) },
		stopGitHubRate: func() { record("rate") },
		closeReceipts: func() {
			record("receipts")
			receiptsBeforeCapture.Store(!publisher.Connection().IsClosed())
		},
		background: api.Background{Wait: func() {
			record("background")
			backgroundAfterClose.Store(publisher.Connection().IsClosed())
			backgroundAfterPrivate.Store(!bucket.Connected())
			backgroundAfterOutbox.Store(!outbox.Status().Up)
		}},
	}
	if !state.publisherProducers.Go(func() {
		<-producerHeld
		record("producer")
	}) {
		releaseTail()
		t.Fatal("control: the publisher producers refused a producer before shutdown")
	}
	if !state.nonGitHubBodies.Go(func() {
		<-bodyHeld
		record("bodies")
	}) {
		releaseTail()
		t.Fatal("control: the non-GitHub body owner refused a body before shutdown")
	}
	continuation := state.normalIdleContinuation()
	ids, done := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(done)
		ids <- goroutinetest.ID()
		continuation.normalIdle()
		continuation.finishBackground()
	}()
	t.Cleanup(func() {
		releaseOutbox()
		releaseProducer()
		releaseWriter()
		releaseBody()
		releasePrivate()
		releaseTail()
		testwait.ReceiveInCleanup(t, "the composed normal-idle continuation at cleanup", done)
	})
	id := testwait.Receive(t, "the normal-idle continuation to start", ids)
	parkedIn := func(not string, frames ...string) func() (string, bool) {
		return func() (string, bool) {
			trace, live := goroutinetest.Trace(id)
			header, _, _ := strings.Cut(trace, "\n")
			parked := live && !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
			if not != "" && strings.Contains(trace, not) {
				parked = false
			}
			for _, frame := range frames {
				parked = parked && strings.Contains(trace, frame)
			}
			return trace, parked
		}
	}
	testwait.Receive(t, "the CI finalizer to end while an unrelated producer is still held", ciEnded)
	testwait.Until(t, "the continuation to wait for the outbox's actual return", parkedIn("duty.(*Work).Wait(", ".normalIdleContinuation.func1("))
	releaseOutbox()
	testwait.Until(t, "the continuation to wait for the held producer", parkedIn("", "duty.(*Work).Wait(", ".normalIdleContinuation.func1("))
	if got := recorded(); strings.Contains(got, "rate") {
		t.Fatalf("steps so far: %s; the rate finalizer ran before the held producer returned", got)
	}
	releaseProducer()
	testwait.Returns(t, "the held producer's actual return", state.publisherProducers.Wait)
	testwait.Until(t, "the continuation to park after the held producer returned", func() (string, bool) {
		trace, live := goroutinetest.Trace(id)
		header, _, _ := strings.Cut(trace, "\n")
		return trace, live && strings.Contains(header, "[chan receive") && strings.Contains(trace, ".normalIdleContinuation.func1(")
	})
	if got, want := recorded(), "ci, outbox, producer, rate, receipts"; got != want {
		t.Fatalf("steps so far: %s, want %s; the rate finalizer and the receipt checkpoint must not wait for the private-projects writer or the held non-GitHub body", got, want)
	}
	if !bucket.Connected() || !outbox.Status().Up || publisher.Connection().IsClosed() {
		t.Fatalf("while the private-projects writer ran, the private-projects client was connected %t, the outbox's reply path up %t and the publisher's connection closed %t; want all three still open",
			bucket.Connected(), outbox.Status().Up, publisher.Connection().IsClosed())
	}
	releaseWriter()
	testwait.Until(t, "the continuation to wait for the held non-GitHub body after the writer returned", func() (string, bool) {
		select {
		case <-privateEntered:
			t.Fatalf("steps so far: %s; the private-projects capture began while a non-GitHub body was still held", recorded())
		default:
		}
		return parkedIn("", "duty.(*Work).Wait(", ".normalIdleContinuation.func1(")()
	})
	if publisher.Connection().IsClosed() {
		t.Fatal("the publisher's capture began while a non-GitHub body was still held")
	}
	releaseBody()
	testwait.Receive(t, "the continuation to begin the held private-projects capture", privateEntered)
	if got, want := recorded(), "ci, outbox, producer, rate, receipts, writer, bodies, private"; got != want {
		t.Fatalf("steps so far: %s, want %s; both captures must start only after the private-projects writer and every non-GitHub body returned", got, want)
	}
	if !bucket.Connected() {
		t.Fatal("the private-projects client disconnected while its capture was held")
	}
	creator := fmt.Sprintf(" in goroutine %d\n", id)
	publisherCapture := testwait.Until(t, "the publisher's capture to run concurrently with the held private-projects capture and wait for its transport tail", func() (uint64, bool) {
		for _, candidate := range goroutinetest.Running(".(*publisherExit).closeCaptured.") {
			trace, live := goroutinetest.Trace(candidate)
			header, _, _ := strings.Cut(trace, "\n")
			parked := live && !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
			if parked && strings.Contains(trace, ".(*transportTails).join(") && strings.Contains(trace, creator) {
				return candidate, true
			}
		}
		return 0, false
	})
	if !publisher.Connection().IsClosed() {
		t.Fatal("the publisher's capture joined its tails before its actual Close returned")
	}
	if !receiptsBeforeCapture.Load() {
		t.Fatalf("steps so far: %s; the receipt checkpoint was not joined before the publisher's capture", recorded())
	}
	select {
	case <-done:
		t.Fatal("the composed continuation returned while both captures were still running")
	default:
	}
	releaseTail()
	testwait.Eventually(t, "the publisher's capture to return after its transport tail returned", func() bool {
		return !goroutinetest.Live(publisherCapture)
	})
	testwait.Until(t, "the normal-idle continuation to keep waiting for the held private-projects capture", parkedIn("", "sync.(*WaitGroup).Wait(", ".normalIdleContinuation.func1("))
	select {
	case <-done:
		t.Fatal("the composed continuation returned while the private-projects capture was still held")
	default:
	}
	releasePrivate()
	testwait.Receive(t, "the composed continuation after both captures returned", done)
	if got, want := recorded(), "ci, outbox, producer, rate, receipts, writer, bodies, private, background"; got != want {
		t.Fatalf("normal idle ran %s, want %s", got, want)
	}
	if !backgroundAfterClose.Load() {
		t.Fatal("the API background wait ran before the publisher's actual Close")
	}
	if !backgroundAfterPrivate.Load() {
		t.Fatal("the API background wait ran before the private-projects capture disconnected its client")
	}
	if !backgroundAfterOutbox.Load() {
		t.Fatal("the API background wait ran before the outbox's capture closed its reply path")
	}
}

func TestANonNormalExitClosesThePublisherAndThePrivateProjectsClientTogether(t *testing.T) {
	t.Parallel()
	publisherEntered, privateEntered, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	releaseCloses := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseCloses)
	state := &startupState{closePrivateProjects: func() {
		close(privateEntered)
		<-release
	}}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		state.closeExitClients(func() {
			close(publisherEntered)
			<-release
		})
	}()
	t.Cleanup(func() {
		releaseCloses()
		testwait.ReceiveInCleanup(t, "the exit closes at cleanup", closed)
	})
	testwait.Receive(t, "the publisher's exit close to begin", publisherEntered)
	testwait.Receive(t, "the private-projects exit close to begin while the publisher's close is still held", privateEntered)
	select {
	case <-closed:
		t.Fatal("the exit closes returned while both closes were still held")
	default:
	}
	releaseCloses()
	testwait.Receive(t, "the exit closes to return once both closes returned", closed)
}

func TestShutdownJoinsTheDeliveryResumeBeforeTheAPIConsumers(t *testing.T) {
	t.Parallel()
	resumeEntered, resumeHeld, consumersStarted := make(chan struct{}), make(chan struct{}), make(chan struct{})
	releaseResume := sync.OnceFunc(func() { close(resumeHeld) })
	t.Cleanup(releaseResume)
	var mu sync.Mutex
	var order []string
	record := func(step string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, step)
	}
	noJoin := func() {}
	state := &startupState{
		waitMaintenance: func() {
			close(resumeEntered)
			<-resumeHeld
			record("delivery_resume")
		},
		background: api.Background{WaitConsumers: func() {
			record("consumers")
			close(consumersStarted)
		}},
		waitFill:       noJoin,
		waitKeepWarm:   noJoin,
		waitCancel:     noJoin,
		waitMergeReads: noJoin,
		waitMergeBot:   noJoin,
		waitPush:       noJoin,
	}
	drained := make(chan struct{})
	close(drained)
	joined := startJoins(clock.Real(), drained, state.backgroundSteps(new(sync.WaitGroup), noJoin)).joined
	t.Cleanup(func() {
		releaseResume()
		testwait.ReceiveInCleanup(t, "the shutdown joins at cleanup", joined)
	})
	testwait.Receive(t, "the shutdown joins to enter the delivery resume's join", resumeEntered)
	select {
	case <-consumersStarted:
		t.Fatal("the API consumers' wait started before the delivery resume's body returned")
	default:
	}
	select {
	case <-joined:
		t.Fatal("the shutdown joins returned while the delivery resume's body was still held")
	default:
	}
	releaseResume()
	testwait.Receive(t, "the shutdown joins to return once the delivery resume's body returned", joined)
	mu.Lock()
	defer mu.Unlock()
	if got, want := strings.Join(order, ", "), "delivery_resume, consumers"; got != want {
		t.Fatalf("the shutdown joins ran %s, want %s", got, want)
	}
}

func TestNonNormalFinishJoinsEveryProducerBeforeTheAPIWait(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"outbox", "relay", "publisher", "private_projects", "non_github", "announcer_requests"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			held := make(chan struct{})
			release := sync.OnceFunc(func() { close(held) })
			t.Cleanup(release)
			background, sourceClosed := make(chan struct{}), make(chan struct{})
			state := &startupState{
				stopCIPolling:           func() { t.Error("non-normal finish ran the normal-only CI finalizer") },
				stopGitHubRate:          func() { t.Error("non-normal finish ran the normal-only rate finalizer") },
				closeReceipts:           func() { t.Error("non-normal finish ran the normal-only receipt finalizer") },
				privateProjectsCaptured: func() { t.Error("non-normal finish captured the private-projects transport") },
				background: api.Background{Wait: func() {
					select {
					case <-held:
					default:
						t.Error("the API wait started before the held producer returned")
					}
					close(background)
				}},
				closeAgentStream: func() { close(sourceClosed) },
			}
			work := &state.nonGitHubBodies
			switch kind {
			case "outbox":
				state.outboxStopped = held
			case "private_projects":
				state.privateProjectsStopped = held
			default:
				switch kind {
				case "relay":
					work = &state.relayWork
				case "publisher":
					work = &state.publisherProducers
				case "announcer_requests":
					work = &state.announcerRequests
				}
				if !work.Go(func() { <-held }) {
					t.Fatal("the producer owner refused work before shutdown")
				}
			}
			ids, done := make(chan uint64, 1), make(chan struct{})
			go func() {
				defer close(done)
				ids <- goroutinetest.ID()
				state.normalIdleContinuation().finishBackground()
			}()
			t.Cleanup(func() {
				release()
				testwait.ReceiveInCleanup(t, "the non-normal background finish at cleanup", done)
			})
			id := testwait.Receive(t, "the non-normal background finish to start", ids)
			testwait.Until(t, "the non-normal background finish to wait for "+kind, func() (string, bool) {
				select {
				case <-background:
					t.Fatal("the API wait started while the producer was held")
				default:
				}
				trace, live := goroutinetest.Trace(id)
				header, _, _ := strings.Cut(trace, "\n")
				return trace, live && !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable") &&
					strings.Contains(trace, ".normalIdleContinuation.func2(")
			})
			release()
			testwait.Receive(t, "the non-normal background finish after the producer returned", done)
			testwait.Receive(t, "the common API wait after the producer returned", background)
			testwait.Receive(t, "the common agent-stream cleanup after the API wait", sourceClosed)
		})
	}
}
