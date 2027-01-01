package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // HoldStalledWrite inspects every goroutine's stack to identify the stalled transport write.
func TestStartAnnouncerClosesAfterCanceledConnectionAdmissionWhileTheWriterRemainsHeld(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	publisher := connectDispatchPublisher(t, url, hold.URL())
	run := startHeldAnnouncer(t, publisher, hold, nil)
	admission := testwait.Until(t, "the actual announcer publish's connection-admission Status read to wait behind the stalled write", func() (string, bool) {
		trace, live := goroutinetest.Trace(run.body)
		header, _, _ := strings.Cut(trace, "\n")
		parked := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		if !live || !parked || !strings.Contains(trace, "/startup.(*Announcer).Run(") || !strings.Contains(trace, ".(*Client).sendStoredWithin(") ||
			!strings.Contains(trace, ".(*Client).ensureConnWithContext(") || !strings.Contains(trace, "/bus.readStatusWithin(") {
			return trace, false
		}
		if strings.Contains(trace, "(*Conn).StatusWithContext(") {
			return trace, true
		}
		if !strings.Contains(trace, "/bus.readWithin[") {
			return trace, false
		}
		for _, id := range goroutinetest.Running("(*Conn).Status(") {
			reader, readerLive := goroutinetest.Trace(id)
			if readerLive && strings.Contains(reader, fmt.Sprintf(" in goroutine %d\n", run.body)) && strings.Contains(reader, "/bus.readWithin[") {
				return trace + "\n\n" + reader, true
			}
		}
		return trace, false
	})
	testnats.RequireLockHeld(t, publisher.Connection())
	t.Logf("announcement %s-%d waits in connection admission behind the held writer:\n%s", run.commit, run.seq, admission)

	run.state.cancel()
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		closeAnnouncerOwners(run.state)
	}()
	if _, returned := testwait.Within(closed, time.Second); !returned {
		trace, _ := goroutinetest.Trace(run.body)
		run.release()
		testwait.Receive(t, "the announcer's owners to close after the held writer's release", closed)
		t.Fatalf("the announcer's owners did not close within 1s of cancelling its connection admission while the writer remained held:\n%s", trace)
	}
	testnats.RequireLockHeld(t, publisher.Connection())
	testwait.Until(t, "the actual announcer's retained invocation to return with the writer still held", func() (string, bool) {
		trace, live := goroutinetest.Trace(run.body)
		return trace, !live
	})
	if !run.state.publisherProducers.Stopped() || !run.state.announcerRequests.Stopped() {
		t.Fatal("the announcer's owners left admission open after the canceled connection admission")
	}
	if err := run.state.announcerRequests.WaitContext(run.state.ctx); err != nil {
		t.Fatalf("announcerRequests stayed busy after its announcer and Close returned: %v", err)
	}
	testnats.RequireLockHeld(t, publisher.Connection())
	run.requireUnpublished(t)
}

//nolint:paralleltest // logtest.SetDefault replaces the process-wide logger; HoldStalledWrite identifies a write across every goroutine.
func TestStartAnnouncerClosesAfterPhysicalSizeRefusalWhileTheWriterRemainsHeld(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	publisher := connectDispatchPublisher(t, url, hold.URL())
	limit := publisher.Connection().MaxPayload()
	if cached := publisher.PayloadLimit(); limit <= 0 || cached != limit {
		t.Fatalf("the live payload limit is %d and the effective limit is %d, want the same positive original limit", limit, cached)
	}
	var logged logtest.Recorder
	logtest.SetDefault(t, &logged)
	run := startHeldAnnouncer(t, publisher, hold, []string{strings.Repeat("a", int(limit)) + ".recorded"})
	eventID := fmt.Sprintf("dispatch-server-started-%s-%d", run.commit, run.seq)
	refused := testwait.Until(t, "the real announcer publish to report its physical-size refusal before cancellation", func() (error, bool) {
		for _, record := range logged.Records() {
			if record.Level != slog.LevelWarn || record.Message != "dispatch: publish the server fleet's build; the pass retries" {
				continue
			}
			var cause error
			record.Attrs(func(attr slog.Attr) bool {
				if attr.Key == "error" {
					cause, _ = attr.Value.Any().(error)
				}
				return true
			})
			return cause, true
		}
		return nil, false
	})
	var size *bus.MessageTooLargeError
	if !errors.As(refused, &size) || size.MaxPayload != limit || size.Size <= limit || size.Data != 0 ||
		!errors.Is(refused, bus.ErrTooLarge) || !errors.Is(refused, bus.ErrRefused) ||
		!strings.Contains(refused.Error(), "publish "+eventID+":") {
		t.Fatalf("the actual announcer returned %v, want a physical-size refusal for %s against the original limit %d", refused, eventID, limit)
	}
	if errors.Is(refused, context.Canceled) || errors.Is(refused, context.DeadlineExceeded) ||
		errors.Is(refused, bus.ErrReconnecting) || errors.Is(refused, bus.ErrRequestLostWithConnection) ||
		errors.Is(refused, bus.ErrUnacknowledged) || errors.Is(refused, bus.ErrPublishUnconfirmed) {
		t.Fatalf("the actual announcer's physical refusal includes a cancellation or transport outcome: %v", refused)
	}
	testnats.RequireLockHeld(t, publisher.Connection())
	run.requireUnpublished(t)
	run.state.cancel()
	testwait.Returns(t, "publisherProducers.Close to return once the oversized announcer's Run returned", run.state.publisherProducers.Close)
	ids, closed := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(closed)
		ids <- goroutinetest.ID()
		run.state.announcerRequests.Close()
	}()
	closer := testwait.Receive(t, "the announcer's retained-request owner's Close caller to start", ids)
	testwait.Until(t, "announcerRequests.Close to return while the actual writer remains held", func() (string, bool) {
		select {
		case <-closed:
			return "", true
		default:
		}
		trace, live := goroutinetest.Trace(closer)
		header, _, _ := strings.Cut(trace, "\n")
		parked := live && !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		if bodyTrace, bodyLive := goroutinetest.Trace(run.body); bodyLive && retainsRequestsAfterRun(bodyTrace) &&
			parked && strings.Contains(trace, "/duty.(*Work).Wait(") && strings.Contains(trace, "/duty.(*Work).Close(") {
			t.Fatalf("the oversized announcer returned from Run, but its retained request children kept announcerRequests.Close waiting while the actual writer remained held:\nannouncer:\n%s\nClose:\n%s", bodyTrace, trace)
		}
		return trace, false
	})
	testwait.Until(t, "the oversized announcer's actual retained invocation to return with the writer still held", func() (string, bool) {
		trace, live := goroutinetest.Trace(run.body)
		return trace, !live
	})
	if !run.state.announcerRequests.Stopped() {
		t.Fatal("announcerRequests.Close left retained-request admission open after the size refusal")
	}
	if err := run.state.announcerRequests.WaitContext(run.state.ctx); err != nil {
		t.Fatalf("announcerRequests stayed busy after its oversized announcer and Close returned: %v", err)
	}
	testnats.RequireLockHeld(t, publisher.Connection())
	run.requireUnpublished(t)
}

type heldAnnouncerRun struct {
	state    *startupState
	database *store.Store
	body     uint64
	seq      int64
	commit   string
	release  func()
}

func startHeldAnnouncer(t *testing.T, publisher *bus.Client, hold *testnats.HandshakeHold, emits []string) heldAnnouncerRun {
	t.Helper()
	run := heldAnnouncerRun{database: storetest.Open(t), commit: strings.Repeat("cd", 20)}
	if err := run.database.Pool.QueryRow(testwait.Context(t),
		`insert into server_build_announcements (commit, tuple_kinds, emits) values ($1, $2, $3) returning seq`,
		run.commit, []string{"in_document"}, emits).Scan(&run.seq); err != nil {
		t.Fatalf("insert an unpublished announcement: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	run.state = &startupState{ctx: ctx, cancel: cancel, runner: jobRunner{roles: workerRole}, announcer: startup.New(startup.Deps{
		Pool: run.database.Pool, Publisher: publisher, Commit: run.commit, TupleKinds: func() []string { return nil },
	})}
	run.release = hold.HoldStalledWrite(t, publisher.Connection())
	t.Cleanup(func() {
		run.release()
		cancel()
		testwait.Returns(t, "the announcer and its request children to return at cleanup", func() { closeAnnouncerOwners(run.state) })
	})
	if t.Failed() {
		t.FailNow()
	}
	parent := goroutinetest.ID()
	run.state.startAnnouncer()
	run.body = testwait.Until(t, "the actual startup announcer to run on its publisher producer", func() (uint64, bool) {
		for _, id := range goroutinetest.Running("/startup.(*Announcer).Run(") {
			trace, live := goroutinetest.Trace(id)
			if live && strings.Contains(trace, ".(*startupState).startAnnouncer.func1(") &&
				strings.Contains(trace, "/duty.(*Work).launch") && strings.Contains(trace, fmt.Sprintf(" in goroutine %d\n", parent)) {
				return id, true
			}
		}
		if run.state.publisherProducers.Running() == 0 {
			t.Fatal("the startup announcer runs on no publisher producer: its start was refused or its body has returned")
		}
		return 0, false
	})
	return run
}

func retainsRequestsAfterRun(trace string) bool {
	header, _, _ := strings.Cut(trace, "\n")
	parked := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
	return parked && strings.Contains(trace, "/bus.RetainRequests(") &&
		strings.Contains(trace, "sync.(*WaitGroup).Wait(") && !strings.Contains(trace, "/startup.(*Announcer).Run(")
}

func closeAnnouncerOwners(state *startupState) {
	state.publisherProducers.Close()
	state.announcerRequests.Close()
}

func (run heldAnnouncerRun) requireUnpublished(t *testing.T) {
	t.Helper()
	var unpublished bool
	if err := run.database.Pool.QueryRow(testwait.Context(t), `select published_at is null from server_build_announcements where seq = $1`, run.seq).Scan(&unpublished); err != nil {
		t.Fatalf("read the announcement's publish state: %v", err)
	}
	if !unpublished {
		t.Fatal("the announcement was recorded published despite its unanswered or refused publish")
	}
}
