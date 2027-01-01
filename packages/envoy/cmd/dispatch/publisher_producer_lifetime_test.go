package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStartAnnouncerKeepsTheAnnouncerCountedUntilItsHeldPublishReturns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commit := strings.Repeat("ab", 20)
	var seq int64
	if err := database.Pool.QueryRow(testwait.Context(t), `insert into server_build_announcements (commit, tuple_kinds) values ($1, $2) returning seq`,
		commit, []string{"in_document"}).Scan(&seq); err != nil {
		t.Fatalf("insert an unpublished announcement: %v", err)
	}
	publisher := &heldAnnouncementPublisher{entered: make(chan uint64, 1), release: make(chan struct{})}
	releasePublish := sync.OnceFunc(func() { close(publisher.release) })
	ctx, cancel := context.WithCancel(t.Context())
	state := &startupState{ctx: ctx, cancel: cancel, runner: jobRunner{roles: workerRole}, announcer: startup.New(startup.Deps{
		Pool: database.Pool, Publisher: publisher, Commit: commit, TupleKinds: func() []string { return nil },
	})}
	t.Cleanup(func() {
		releasePublish()
		cancel()
		testwait.Returns(t, "the counted announcer to return at cleanup", func() { closeAnnouncerOwners(state) })
	})

	state.startAnnouncer()
	if state.publisherProducers.Running() == 0 {
		t.Fatal("the startup announcer runs on no publisher producer: its start was refused or its body has returned")
	}
	body := testwait.Receive(t, "the announcer's publish of the unpublished announcement to begin", publisher.entered)
	cancel()

	ended, end := context.WithCancel(context.Background())
	end()
	if err := state.publisherProducers.WaitContext(ended); err == nil {
		t.Fatal("publisherProducers counts no work while the announcer's publish is held past cancellation")
	}
	ids, closed := make(chan uint64, 1), make(chan struct{})
	go func() {
		ids <- goroutinetest.ID()
		defer close(closed)
		state.publisherProducers.Close()
	}()
	closer := testwait.Receive(t, "the owner's Close caller to start", ids)
	testwait.Until(t, "the owner's Close to wait on the counted announcer", func() (string, bool) {
		select {
		case <-closed:
			t.Fatal("publisherProducers.Close returned while the announcer's publish was held")
		default:
		}
		trace, live := goroutinetest.Trace(closer)
		if !live {
			t.Fatalf("the owner's Close caller ended while the announcer's publish was held:\n%s", trace)
		}
		header, _, _ := strings.Cut(trace, "\n")
		parked := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		return trace, parked && strings.Contains(trace, "/duty.(*Work).Wait(")
	})
	if trace, live := goroutinetest.Trace(body); !live || !strings.Contains(trace, ".(*heldAnnouncementPublisher).PublishReportingDuplicateWithin(") ||
		!strings.Contains(trace, "/duty.(*Work).launch") {
		t.Fatalf("the held publish is not running on a goroutine the announcer's retained-request owner launched:\n%s", trace)
	}

	releasePublish()
	testwait.Receive(t, "the owner's Close to return once the announcer's body returned", closed)
	if !publisher.hasReturned() {
		t.Fatal("publisherProducers.Close returned before the announcer's publish returned")
	}
	if got, want := publisher.eventIDs(), fmt.Sprintf("dispatch-server-started-%s-%d", commit, seq); len(got) != 1 || got[0] != want {
		t.Fatalf("the announcer published %v, want only %s", got, want)
	}
	var unpublished bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select published_at is null from server_build_announcements where seq = $1`, seq).Scan(&unpublished); err != nil {
		t.Fatalf("read the announcement: %v", err)
	}
	if !unpublished {
		t.Fatal("the announcement was recorded published by a pass cancelled before its publish returned")
	}
}

func TestStartAnnouncerRefusedByAStoppedOwnerHoldsNoReservation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		stop func(*startupState)
	}{
		{name: "body owner stopped", stop: func(state *startupState) { state.publisherProducers.Stop() }},
		{name: "retained-request owner stopped", stop: func(state *startupState) { state.announcerRequests.Stop() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			commit := strings.Repeat("ae", 20)
			if _, err := database.Pool.Exec(testwait.Context(t), `insert into server_build_announcements (commit, tuple_kinds) values ($1, $2)`,
				commit, []string{"in_document"}); err != nil {
				t.Fatalf("insert an unpublished announcement: %v", err)
			}
			publisher := &heldAnnouncementPublisher{entered: make(chan uint64, 1), release: make(chan struct{})}
			ctx, cancel := context.WithCancel(t.Context())
			state := &startupState{ctx: ctx, cancel: cancel, runner: jobRunner{roles: workerRole}, announcer: startup.New(startup.Deps{
				Pool: database.Pool, Publisher: publisher, Commit: commit, TupleKinds: func() []string { return nil },
			})}
			t.Cleanup(func() {
				cancel()
				if !t.Failed() {
					testwait.Returns(t, "the announcer's owners to close at cleanup", func() { closeAnnouncerOwners(state) })
				}
			})
			t.Cleanup(sync.OnceFunc(func() { close(publisher.release) }))

			row.stop(state)
			state.startAnnouncer()
			ended, end := context.WithCancel(context.Background())
			end()
			if err := state.publisherProducers.WaitContext(ended); err != nil {
				t.Fatalf("a refused start left the announcer's body reservation held: publisherProducers.WaitContext = %v", err)
			}
			if err := state.announcerRequests.WaitContext(ended); err != nil {
				t.Fatalf("a refused start left work on the announcer's retained-request owner: announcerRequests.WaitContext = %v", err)
			}
		})
	}
}

type heldAnnouncementPublisher struct {
	entered chan uint64
	release chan struct{}

	mu        sync.Mutex
	returned  bool
	published []string
}

func (p *heldAnnouncementPublisher) Connected() bool { return true }

func (p *heldAnnouncementPublisher) PublishReportingDuplicateWithin(_ context.Context, item contracts.Envelope) (bool, error) {
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.returned = true
	}()
	p.entered <- goroutinetest.ID()
	<-p.release
	p.mu.Lock()
	defer p.mu.Unlock()
	p.published = append(p.published, item.EventID)
	return false, nil
}

func (p *heldAnnouncementPublisher) hasReturned() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.returned
}

func (p *heldAnnouncementPublisher) eventIDs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.published...)
}
