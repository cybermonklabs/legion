//go:build natslive

package catchup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func newServingLockService(t *testing.T) (*Service, *natsgo.Conn) {
	t.Helper()
	_, uri := testnats.Start(t)
	s := newFormGateService(t, uri, slog.New(slog.NewTextHandler(io.Discard, nil)))
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(testwait.Context(t), jetstream.StreamConfig{
		Name: native.ControlStream, Subjects: []string{"notifications.envoy.control.>"},
		Storage: jetstream.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "serving-lock-control"},
	}); err != nil {
		t.Fatal(err)
	}
	for _, target := range []**bus.Client{&s.answer, &s.store} {
		client, err := bus.Connect([]string{uri},
			bus.WithEnvironment(func(string) (string, bool) { return "", false }),
			bus.WithoutReconnect(), bus.WithoutStreamSubjects(),
			bus.WithStoreGate(s.holdStores, s.storePermission))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		*target = client
	}
	s.pinnedClient = s.store
	s.gate.notHolding = [servingCauses]bool{servingSendConn: true}
	s.workMu.Lock()
	t.Cleanup(func() {
		close(s.stop)
		s.workMu.Unlock()
		s.handlers.Wait()
		s.stopEndpoints()
	})
	return s, admin
}

func servingLockCall(t *testing.T, what string, free func(), call func()) {
	t.Helper()
	ids, returned := make(chan uint64, 1), make(chan struct{})
	t.Cleanup(func() {
		free()
		testwait.ReceiveInCleanup(t, what+" to finish", returned)
	})
	go func() {
		ids <- goroutinetest.ID()
		call()
		close(returned)
	}()
	id := testwait.Receive(t, what+" to start", ids)
	header := fmt.Sprintf("goroutine %d [sync.Mutex.Lock", id)
	blocked := testwait.Until(t, what+" to return without waiting for the serving transition", func() (string, bool) {
		select {
		case <-returned:
			return "", true
		default:
		}
		for _, trace := range goroutinetest.Traces() {
			if strings.HasPrefix(trace, header) &&
				(strings.Contains(trace, ".(*Service).causeHolds(") ||
					strings.Contains(trace, ".(*Service).causesHold(") ||
					strings.Contains(trace, ".(*Service).setServing(") ||
					strings.Contains(trace, ".(*Service).serving(")) {
				return trace, true
			}
		}
		return "the call has not returned", false
	})
	if blocked != "" {
		t.Fatalf("%s waits for the held serving transition:\n%s", what, blocked)
	}
}

func requireServingLockReads(t *testing.T, s *Service, sending bool, free func()) <-chan struct{} {
	t.Helper()
	servingLockCall(t, "a cause read", free, func() {
		if !s.causeHolds(servingRecordForm) || !s.causeHolds(servingHubCheck) || s.causeHolds(servingSendConn) != sending {
			t.Error("the cause read did not see the current causes")
		}
	})
	var wake <-chan struct{}
	servingLockCall(t, "an atomic cause and wake read", free, func() {
		holds, changed := s.causesHold(servingSendConn, servingHubCheck)
		wake = changed
		if holds != sending {
			t.Errorf("the causes hold = %t, want %t", holds, sending)
		}
	})
	servingLockCall(t, "an unchanged healthy hub check", free, func() {
		s.setServing(servingHubCheck, true, "")
	})
	servingLockCall(t, "an unchanged sending cause", free, func() {
		s.setServing(servingSendConn, sending, "unchanged")
	})
	servingLockCall(t, "the registration state", free, func() {
		if s.serving() {
			t.Error("the replica serves before its endpoint transition finishes")
		}
	})
	servingLockCall(t, "a healthy pinned store", free, func() {
		if _, err := s.store.StoreUnconditional(testwait.Context(t), native.ControlStream,
			bus.SubjectWrite{Subject: native.CatchupWitnessSubject, Data: []byte("witness")}); err != nil {
			t.Errorf("the healthy pinned store beside the held transition: %v", err)
		}
	})
	return wake
}

func TestServingCausesDoNotWaitForEndpointStop(t *testing.T) {
	t.Parallel()
	s, admin := newServingLockService(t)
	s.setServing(servingSendConn, true, "")
	oldID := s.service.ID()
	entered, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	var stopFinished atomic.Bool
	s.onStopServing(func(ctx context.Context) {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
		stopFinished.Store(true)
	})
	registered := make(chan struct{}, 1)
	s.hooks.endpointsFlush = func(ctx context.Context, flush func(context.Context) error) error {
		if !stopFinished.Load() {
			t.Error("a newer endpoint registration overtook the held stop")
		}
		registered <- struct{}{}
		return flush(ctx)
	}
	stopped := make(chan struct{})
	go func() {
		s.setServing(servingSendConn, false, "the sending connection ended")
		close(stopped)
	}()
	t.Cleanup(func() {
		free()
		testwait.ReceiveInCleanup(t, "the endpoint stop", stopped)
	})
	testwait.Receive(t, "the endpoint stop callback", entered)
	wake := requireServingLockReads(t, s, false, free)
	select {
	case <-wake:
		t.Fatal("a cause woke while the stop still held the sending cause false")
	default:
	}
	ids, reopened := make(chan uint64, 1), make(chan struct{})
	go func() {
		ids <- goroutinetest.ID()
		s.setServing(servingSendConn, true, "")
		close(reopened)
	}()
	t.Cleanup(func() {
		free()
		testwait.ReceiveInCleanup(t, "the endpoint reopen", reopened)
	})
	id := testwait.Receive(t, "the reopen to start", ids)
	header := fmt.Sprintf("goroutine %d [sync.Mutex.Lock", id)
	overtook := testwait.Until(t, "the reopen to wait behind the endpoint stop", func() (bool, bool) {
		if len(registered) != 0 {
			return true, true
		}
		for _, trace := range goroutinetest.Traces() {
			if strings.HasPrefix(trace, header) && strings.Contains(trace, ".(*Service).setServing(") {
				return false, true
			}
		}
		select {
		case <-reopened:
			return true, true
		default:
		}
		return false, false
	})
	if overtook {
		t.Fatal("a newer endpoint registration ran before the older stop finished")
	}
	free()
	testwait.Receive(t, "the endpoint stop", stopped)
	testwait.Receive(t, "the ordered endpoint reopen", reopened)
	testwait.Receive(t, "the newer registration's flush", registered)
	testwait.Receive(t, "the sending cause's wake", wake)
	if !s.serving() || !s.causeHolds(servingSendConn) {
		t.Fatal("the ordered reopen did not leave the replica serving")
	}
	newID := s.service.ID()
	if newID == oldID {
		t.Fatal("the reopen kept the stopped endpoint registration")
	}
	msg, err := admin.RequestWithContext(testwait.Context(t), "$SRV.PING."+ServiceName, nil)
	if err != nil {
		t.Fatal(err)
	}
	var ping struct{ ID string }
	if err := json.Unmarshal(msg.Data, &ping); err != nil {
		t.Fatal(err)
	}
	if ping.ID != newID {
		t.Errorf("discovery answered from registration %q, want the newer registration %q", ping.ID, newID)
	}
}

func TestServingCausesDoNotWaitForEndpointRegistration(t *testing.T) {
	t.Parallel()
	s, _ := newServingLockService(t)
	entered, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	s.hooks.endpointsFlush = func(ctx context.Context, flush func(context.Context) error) error {
		close(entered)
		select {
		case <-release:
			return flush(ctx)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	holds, wake := s.causesHold(servingSendConn)
	if holds {
		t.Fatal("the service holds a sending connection before its first registration")
	}
	registered := make(chan struct{})
	go func() {
		s.setServing(servingSendConn, true, "")
		close(registered)
	}()
	t.Cleanup(func() {
		free()
		testwait.ReceiveInCleanup(t, "the endpoint registration", registered)
	})
	testwait.Receive(t, "the endpoint registration's held flush", entered)
	testwait.Receive(t, "the cause wake before registration finishes", wake)
	nextWake := requireServingLockReads(t, s, true, free)
	select {
	case <-nextWake:
		t.Fatal("an unchanged cause closed the next wake during registration")
	default:
	}
	free()
	testwait.Receive(t, "the endpoint registration", registered)
	if !s.serving() {
		t.Fatal("the successful endpoint flush did not register the replica")
	}
}

func TestServingCauseWakesPreserveZeroValueAndStartHold(t *testing.T) {
	t.Parallel()
	s := &Service{stop: make(chan struct{}), logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if holds, _ := s.causesHold(servingStartWait, servingHubCheck, servingSendConn, servingRecordForm, servingReplyPrefix); !holds {
		t.Fatal("the zero-value serving causes do not hold")
	}
	s.setServing(servingHubCheck, true, "")
	if s.serving() {
		t.Fatal("an unchanged zero-value cause registered endpoints")
	}
	s.setServing(servingStartWait, false, "the start check waits")
	s.setServing(servingHubCheck, false, "the hub check waits")
	holds, wake := s.causesHold(servingStartWait, servingHubCheck)
	if holds {
		t.Fatal("the start and hub holds were not recorded")
	}
	s.setServing(servingHubCheck, false, "unchanged")
	select {
	case <-wake:
		t.Fatal("an unchanged false cause closed its wake")
	default:
	}
	s.setServing(servingHubCheck, true, "")
	testwait.Receive(t, "the hub cause's wake", wake)
	holds, next := s.causesHold(servingStartWait, servingHubCheck)
	if holds || next == wake || s.serving() {
		t.Fatal("the start hold or the next cause wake was lost")
	}
	select {
	case <-next:
		t.Fatal("the next cause wake is already closed")
	default:
	}
}
