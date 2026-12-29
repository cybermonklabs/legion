package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (rig *rewriteRig) stoppedDefinition() string {
	rig.t.Helper()
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	defined := rig.define("alice", map[string]any{"ask_id": askID, "words": []string{"store"}})
	testwait.Returns(rig.t, "the first run to end", rig.served.detached.Wait)
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update definitions set started_at = now() - $2::interval, heartbeat_at = now() - $2::interval,
			finished_at = null, definitions = '[]' where id = $1::uuid`,
		defined.ID, intervalOf(runHeartbeatLapse+time.Second)); err != nil {
		rig.t.Fatalf("stop definition %s's run: %v", defined.ID, err)
	}
	return defined.ID
}

func (rig *rewriteRig) heldDefinition(id string) pgx.Tx {
	rig.t.Helper()
	holder, err := rig.database.Pool.Begin(rig.t.Context())
	if err != nil {
		rig.t.Fatal(err)
	}
	testcleanup.Add(rig.t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(rig.t.Context(), `select 1 from definitions where id = $1::uuid for update`, id); err != nil {
		rig.t.Fatalf("hold definition %s: %v", id, err)
	}
	return holder
}

func (rig *rewriteRig) definitionAttempts(id string) int64 {
	rig.t.Helper()
	return countRows(rig.t, rig.database, `select attempts from definitions where id = $1::uuid`, id)
}

type claimCut struct {
	leave     context.CancelFunc
	committed func() bool

	mu         sync.Mutex
	claimEnded func() error
	left       bool
}

func (c *claimCut) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.claimEnded == nil && strings.Contains(data.SQL, "update definitions d set heartbeat_at = now()") {
		c.claimEnded = ctx.Err
	}
	return ctx
}

func (c *claimCut) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *claimCut) endsTheAnswer() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.claimEnded == nil || c.left || !c.committed() {
		return false
	}
	c.left = true
	c.leave()
	return c.claimEnded() != nil
}

type claimCutConn struct {
	net.Conn
	cut *claimCut
}

func (c *claimCutConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err == nil && c.cut.endsTheAnswer() {
		return 0, os.ErrDeadlineExceeded
	}
	return n, err
}

func TestADefinitionAttemptCountedAsItsCallerLeavesIsRun(t *testing.T) {
	t.Parallel()
	rig := newRewriteRigWith(t, nil, rewriteRigOptions{clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
	id := rig.stoppedDefinition()
	caller, leave := context.WithCancel(t.Context())
	defer leave()
	cut := &claimCut{leave: leave, committed: func() bool { return rig.definitionAttempts(id) == 2 }}
	deps := rig.served.deps
	deps.Store = storetest.Reopened(t, rig.database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = cut
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &claimCutConn{Conn: conn, cut: cut}, nil
		}
	})
	served := directServer(deps)
	testcleanup.Add(t, func() { testwait.Returns(t, "the recovered run to end", served.detached.Wait) })

	err := served.resumeDefinition(caller, id, "alice")
	if caller.Err() == nil {
		t.Fatalf("the caller never left between the claim's commit and its answer, so the test forced nothing: %v", err)
	}
	if err != nil {
		t.Fatalf("attempt %d of 3 is counted and nothing runs it, because its caller left before the claim's answer: %v",
			rig.definitionAttempts(id), err)
	}
	read := rig.completedDefinition("alice", definitionRead{ID: id, State: definitionDefining})
	if read.State != definitionDefined || len(read.Definitions) != 1 {
		t.Fatalf("the definition after the recovered run = %+v, want its one meaning", read)
	}
	if attempts, calls := rig.definitionAttempts(id), rig.defineCalls(); attempts != 2 || calls != 2 {
		t.Fatalf("%d attempts and %d model calls, want the first run's and the recovered run's", attempts, calls)
	}
}

func TestADefinitionAttemptIsNotCountedAfterItsCallerOrTheServerEnded(t *testing.T) {
	t.Parallel()
	rig := newRewriteRigWith(t, nil, rewriteRigOptions{clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
	id := rig.stoppedDefinition()
	live := t.Context()
	ended, end := context.WithCancel(live)
	end()
	for _, end := range []struct {
		what             string
		caller, lifetime context.Context
	}{
		{what: "the caller had left", caller: ended, lifetime: live},
		{what: "the server had stopped", caller: live, lifetime: ended},
	} {
		served := directServer(rig.served.deps)
		served.lifetime = end.lifetime
		err := served.resumeDefinition(end.caller, id, "alice")
		testwait.Returns(t, "a run that should not have started", served.detached.Wait)
		if attempts := rig.definitionAttempts(id); attempts != 1 {
			t.Fatalf("%s, and the claim counted attempt %d (%v), which no worker runs", end.what, attempts, err)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%s, and the claim answered %v, want an error that wraps context.Canceled", end.what, err)
		}
	}
}

func TestAStoppedDefinitionIsClaimedByOneProcessAndNotAfterItsAnswer(t *testing.T) {
	t.Parallel()
	rig := newRewriteRigWith(t, nil, rewriteRigOptions{clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
	id := rig.stoppedDefinition()
	other := directServer(rig.served.deps)
	testcleanup.Add(t, func() { testwait.Returns(t, "the other process's run to end", other.detached.Wait) })
	holder := rig.heldDefinition(id)
	claims := make(chan error, 2)
	for _, process := range []*server{rig.served, other} {
		go func() { claims <- process.resumeDefinition(t.Context(), id, "alice") }()
	}
	storetest.WaitForLockWaiters(t, holder, cap(claims))
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("let both claims go on: %v", err)
	}
	for range cap(claims) {
		if err := testwait.Receive(t, "both processes' claims", claims); err != nil {
			t.Fatalf("a claim beside another process's: %v", err)
		}
	}
	rig.completedDefinition("alice", definitionRead{ID: id, State: definitionDefining})
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update definitions set heartbeat_at = started_at where id = $1::uuid`, id); err != nil {
		t.Fatalf("lapse the answered definition's heartbeat: %v", err)
	}
	if err := other.resumeDefinition(t.Context(), id, "alice"); err != nil {
		t.Fatalf("a claim of an answered definition: %v", err)
	}
	testwait.Returns(t, "the other process's runs to end", other.detached.Wait)
	testwait.Returns(t, "the first process's runs to end", rig.served.detached.Wait)
	if attempts, calls := rig.definitionAttempts(id), rig.defineCalls(); attempts != 2 || calls != 2 {
		t.Fatalf("%d attempts and %d model calls, want the first run's and one recovered run's", attempts, calls)
	}
}

func TestAClaimWithNoAnswerEndsAtItsLimitAndCountsNoAttempt(t *testing.T) {
	t.Parallel()
	rig := newRewriteRigWith(t, nil, rewriteRigOptions{clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
	id := rig.stoppedDefinition()
	holder := rig.heldDefinition(id)
	fake := clocktest.New(time.Now())
	deps := rig.served.deps
	deps.Clock = fake
	served := directServer(deps)
	claimed := make(chan error, 1)
	go func() { claimed <- served.resumeDefinition(t.Context(), id, "alice") }()
	storetest.WaitForLockWaiters(t, holder, 1)
	limit := fake.Now().Add(definitionClaimWait)
	if armed := fake.Armed(); !slices.ContainsFunc(armed, limit.Equal) {
		t.Fatalf("a claim that waits for the database has the limits %v, want one at %v", armed, limit)
	}
	fake.Advance(definitionClaimWait)
	if err := testwait.Receive(t, "the claim to end at its limit", claimed); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the claim at its limit answered %v, want an error that wraps context.DeadlineExceeded", err)
	}
	testwait.Until(t, "the database to drop the ended claim (the waiting claims last read)", func() (int, bool) {
		waiting, err := storetest.LockWaiters(t.Context(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 0
	})
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("free the definition: %v", err)
	}
	testwait.Returns(t, "a run that should not have started", served.detached.Wait)
	if attempts := rig.definitionAttempts(id); attempts != 1 {
		t.Fatalf("a claim that ended at its limit counted attempt %d", attempts)
	}
}

func TestAnOpenDefinitionStreamRecoversARunThatStopsLater(t *testing.T) {
	t.Parallel()
	rig := newRewriteRigWith(t, nil, rewriteRigOptions{clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
	id := rig.stoppedDefinition()
	const draft = "The first run's draft."
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update definitions set heartbeat_at = now() + interval '1 hour', draft = jsonb_build_object('definitions',
			jsonb_build_array(jsonb_build_object('words', 'store', 'meaning', $2::text))) where id = $1::uuid`,
		id, draft); err != nil {
		t.Fatalf("give the run a live heartbeat and a draft: %v", err)
	}
	stream := &definitionStreamRecorder{ResponseRecorder: httptest.NewRecorder(), onFirstFrame: func() {
		if attempts := rig.definitionAttempts(id); attempts != 1 {
			t.Fatalf("the stream took attempt %d while the run was live", attempts)
		}
		if _, err := rig.database.Pool.Exec(t.Context(), `
			update definitions set heartbeat_at = started_at where id = $1::uuid`, id); err != nil {
			t.Fatalf("stop the run once the stream has sent its draft: %v", err)
		}
	}}
	request := httptest.NewRequestWithContext(testwait.Context(t), http.MethodGet, "/api/v1/definitions/"+id+"/stream", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	rig.handler.ServeHTTP(stream, request)

	if body := stream.Body.String(); !strings.Contains(body, draft) || !strings.Contains(body, "event: end") {
		t.Fatalf("the open stream sent %q, want the first run's draft and then its end", body)
	}
	if attempts, calls := rig.definitionAttempts(id), rig.defineCalls(); attempts != 2 || calls != 2 {
		t.Fatalf("%d attempts and %d model calls after the open stream ended, want the first run's and the recovered run's", attempts, calls)
	}
	if read := rig.completedDefinition("alice", definitionRead{ID: id, State: definitionDefining}); read.State != definitionDefined {
		t.Fatalf("the definition after the open stream ended = %+v, want defined", read)
	}
}

func TestARepeatedDefineIsAnsweredPendingByAStoppingServer(t *testing.T) {
	t.Parallel()
	hold, release := heldReply(t)
	rig := newRewriteRigWith(t, nil, rewriteRigOptions{
		clock:   clocktest.TimeoutsAtGiveUp(t, clock.Real()),
		timeout: testwait.UntilGiveUp(t),
		rules: []modeltest.Rule{{Contains: defineMarker, Once: true, Reply: modeltest.Reply{
			Text: `{"definitions":[{"words":"store","meaning":"The first run's answer.","links":[]}]}`,
			Hold: hold,
		}}},
	})
	body := map[string]any{"ask_id": rig.ask("The store keeps the deploy record."), "words": []string{"store"}}
	const route, key = "/api/v1/definitions", "define-repeated-at-a-stop"
	created := keyedRequest(t, rig.handler, http.MethodPost, route, body, "alice", key)
	if created.Code != http.StatusCreated {
		t.Fatalf("the first process answered %d %s, want 201", created.Code, created.Body)
	}
	id := decodeBody[definitionRead](t, created).ID
	testwait.Until(t, "the first process to call the held model (the calls last read)", func() (int, bool) {
		calls := rig.defineCalls()
		return calls, calls == 1
	})
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update definitions set started_at = now() - $2::interval, heartbeat_at = now() - $2::interval where id = $1::uuid`,
		id, intervalOf(runHeartbeatLapse+5*time.Second)); err != nil {
		t.Fatalf("lapse the first run's heartbeat: %v", err)
	}
	mux := http.NewServeMux()
	deps := rig.served.deps
	deps.Notices = nil
	lifetime, stop := context.WithCancel(t.Context())
	stopping := register(mux, lifetime, deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, stopping) })
	stop()

	repeated := keyedRequest(t, mux, http.MethodPost, route, body, "alice", key)
	if repeated.Code != http.StatusCreated || !replayed(repeated) {
		t.Fatalf("the stopping server answered the repeat %d %s (replayed %v), want 201 replayed", repeated.Code, repeated.Body, replayed(repeated))
	}
	if read := decodeBody[definitionRead](t, repeated); read.ID != id || read.State != definitionDefining {
		t.Fatalf("the stopping server answered the repeat %+v, want definition %s still pending", read, id)
	}
	if attempts := rig.definitionAttempts(id); attempts != 1 {
		t.Fatalf("the stopping server counted attempt %d, which it cannot run", attempts)
	}
	release()
	if read := rig.completedDefinition("alice", definitionRead{ID: id, State: definitionDefining}); read.State != definitionDefined {
		t.Fatalf("the definition after its first run = %+v, want defined", read)
	}
}
