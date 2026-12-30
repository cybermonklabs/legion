package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldCardModelCall struct {
	words string
	ctx   context.Context
	reply chan struct{}
}

type heldWindowAnswerer struct {
	entered chan heldCardModelCall
}

func (a heldWindowAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	call := heldCardModelCall{words: request.Words, ctx: ctx, reply: make(chan struct{})}
	a.entered <- call
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-call.reply:
		if err := emit(going.Text("The ferry left.")); err != nil {
			return err
		}
		return emit(going.End(3, 0))
	}
}

func startWindowCard(t *testing.T, h http.Handler, login, words string) askedRun {
	t.Helper()
	asked := dispatchRequest(t, h, http.MethodPost, "/api/v2/going-requests", map[string]string{"words": words}, login)
	return decodeBody[askedRun](t, wantStatus(t, "start short card", asked, http.StatusCreated))
}

func requireWindowFrame(t *testing.T, rig goingRoutesRig, id, expected string) {
	t.Helper()
	frames := strings.Join(rig.awaitTerminal(t, id), "\n")
	if !strings.Contains(frames, expected) {
		t.Fatalf("card frames = %q, want %q", frames, expected)
	}
}

func TestShortCardAcceptsAnAnswerAfterThirtyOneSeconds(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	model := heldWindowAnswerer{entered: make(chan heldCardModelCall, 1)}
	h, db, deps, _ := newRegisteredTestServer(t, testServerOptions{answerer: model, clock: clock})
	rig := goingRoutesRig{handler: h, database: db, server: directServer(deps)}
	run := startWindowCard(t, h, "alice", "When did the ferry leave?")
	call := testwait.Receive(t, "the card's model call", model.entered)
	defer close(call.reply)
	clock.Advance(run.CreatedAt.Add(31 * time.Second).Sub(clock.Now()))
	if err := call.ctx.Err(); err != nil {
		t.Fatalf("card stopped before the model answered at 31 seconds: %v", err)
	}
	if got := run.EndsAt.Sub(run.CreatedAt); got != goingRunLease {
		t.Errorf("the card's recorded lease = %v, want %v, which its server renews while it works", got, goingRunLease)
	}
	call.reply <- struct{}{}
	requireWindowFrame(t, rig, run.ID, "The ferry left.")
}

func TestAShortCardHasNoTimeLimit(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	model := heldWindowAnswerer{entered: make(chan heldCardModelCall, 1)}
	h, db, deps, _ := newRegisteredTestServer(t, testServerOptions{answerer: model, clock: clock})
	rig := goingRoutesRig{handler: h, database: db, server: directServer(deps)}
	run := startWindowCard(t, h, "alice", "What is the slow model doing?")
	call := testwait.Receive(t, "the held model call", model.entered)
	defer close(call.reply)
	if deadline, bounded := call.ctx.Deadline(); bounded {
		t.Fatalf("the card's answer works under the deadline %v, %v after it was asked; want no time limit on it",
			deadline, deadline.Sub(run.CreatedAt))
	}
	clock.Advance(2 * time.Hour)
	if err := call.ctx.Err(); err != nil {
		t.Fatalf("the card's answer stopped within %v of its ask: %v; want no time limit on it", 2*time.Hour, err)
	}
	call.reply <- struct{}{}
	requireWindowFrame(t, rig, run.ID, "The ferry left.")
}

func TestAShortCardKeepsItsLeaseWhileItWorks(t *testing.T) {
	t.Parallel()
	const lease = time.Second
	model := heldWindowAnswerer{entered: make(chan heldCardModelCall, 1)}
	h, db, deps, _ := newRegisteredTestServer(t, testServerOptions{answerer: model, goingRunLease: lease})
	rig := goingRoutesRig{handler: h, database: db, server: directServer(deps)}
	run := startWindowCard(t, h, "alice", "When did the late ferry leave?")
	call := testwait.Receive(t, "the card's model call", model.entered)
	defer close(call.reply)
	if got := run.EndsAt.Sub(run.CreatedAt); got != lease {
		t.Fatalf("the card's recorded lease = %v, want %v", got, lease)
	}
	held := time.Now().Add(3*lease + lease/2)
	testwait.Eventually(t, "the card held for three and a half terms of its lease", func() bool { return time.Now().After(held) })
	if err := sweepGoingRequests(t.Context(), db.Pool, nil); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	var live, leased bool
	var ending int
	if err := db.Pool.QueryRow(t.Context(), `
		select r.ends_at > now(), r.ends_at <= now() + make_interval(secs => $2), coalesce(`+graphstore.RunEndingSQL("r.id")+`, 0)
		from going_requests r where r.id = $1::uuid`, run.ID, lease.Seconds()).Scan(&live, &leased, &ending); err != nil {
		t.Fatalf("read the card's lease: %v", err)
	}
	if !live || !leased || ending != 0 {
		t.Fatalf("after %v of work under a %v lease the card's lease is live %t, at most one term ahead %t, its ending frame %d; want a live lease its server renews, and no ending",
			3*lease+lease/2, lease, live, leased, ending)
	}
	call.reply <- struct{}{}
	frames := strings.Join(rig.awaitTerminal(t, run.ID), "\n")
	if !strings.Contains(frames, "The ferry left.") || strings.Contains(frames, "ANSWER_DID_NOT_ARRIVE") {
		t.Fatalf("the card's frames are %q; want its answer, and no ending for a lapsed lease", frames)
	}
}

func TestShortCardSupersedesTheSamePersonsEarlierQuestion(t *testing.T) {
	t.Parallel()
	model := heldWindowAnswerer{entered: make(chan heldCardModelCall, 2)}
	h, db, deps, _ := newRegisteredTestServer(t, testServerOptions{answerer: model})
	rig := goingRoutesRig{handler: h, database: db, server: directServer(deps)}
	first := startWindowCard(t, h, "alice", "When did the ferry leave?")
	old := testwait.Receive(t, "the first model call", model.entered)
	defer close(old.reply)
	second := startWindowCard(t, h, "alice", "When does the next ferry leave?")
	fresh := testwait.Receive(t, "the replacement model call", model.entered)
	defer close(fresh.reply)
	if err := context.Cause(old.ctx); err == nil || err.Error() != "ANSWER_SUPERSEDED" {
		t.Fatalf("replacement started while the first card was not superseded: %v", err)
	}
	if fresh.ctx.Err() != nil || first.ID == second.ID {
		t.Fatalf("the replacement did not have a live independent run: first=%s second=%s error=%v", first.ID, second.ID, fresh.ctx.Err())
	}
	requireWindowFrame(t, rig, first.ID, "ANSWER_SUPERSEDED")
}

func TestShortCardWaitsForAFreeModelSlot(t *testing.T) {
	t.Parallel()
	model := heldWindowAnswerer{entered: make(chan heldCardModelCall, 33)}
	h, db, _, _ := newRegisteredTestServer(t, testServerOptions{answerer: model})
	var logins []string
	for i := range 33 {
		logins = append(logins, fmt.Sprintf("window-%d@example.test", i))
	}
	seedPeople(t, db, logins...)
	var held []heldCardModelCall
	defer func() {
		for _, call := range held {
			close(call.reply)
		}
	}()
	for _, login := range logins[:32] {
		startWindowCard(t, h, login, "Can this card reach the model?")
		held = append(held, testwait.Receive(t, "a reserved model slot", model.entered))
	}
	startWindowCard(t, h, logins[32], "Does this card wait for a slot?")
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case call := <-model.entered:
		held = append(held, call)
		t.Fatal("33rd card reached the model while all 32 slots were held")
	case <-timer.C:
	}
	held[0].reply <- struct{}{}
	queued := testwait.Receive(t, "the queued card to take the freed slot", model.entered)
	held = append(held, queued)
	if queued.words != "Does this card wait for a slot?" {
		t.Fatalf("unexpected model request after releasing a slot: %q", queued.words)
	}
}

func TestShortCardStoresTheServerRestartEndingOnShutdown(t *testing.T) {
	t.Parallel()
	lifetime, stop := context.WithCancel(t.Context())
	defer stop()
	model := heldWindowAnswerer{entered: make(chan heldCardModelCall, 1)}
	h, db, deps, _ := newRegisteredTestServer(t, testServerOptions{answerer: model, lifetime: lifetime})
	rig := goingRoutesRig{handler: h, database: db, server: directServer(deps)}
	run := startWindowCard(t, h, "alice", "Will this answer survive a restart?")
	call := testwait.Receive(t, "a model request before shutdown", model.entered)
	defer close(call.reply)
	stop()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-call.ctx.Done():
	case <-timer.C:
		t.Fatal("server shutdown did not stop the card's model")
	}
	requireWindowFrame(t, rig, run.ID, "SERVER_RESTARTED")
}
