package api

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (rig *rewriteRig) stoppedDefinition() string {
	rig.t.Helper()
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	defined := rig.define("alice", map[string]any{"ask_id": askID, "words": []string{"store"}})
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update definitions set started_at = now() - $2::interval, heartbeat_at = now() - $2::interval,
			finished_at = null, definitions = '[]' where id = $1::uuid`,
		defined.ID, intervalOf(runHeartbeatLapse+time.Second)); err != nil {
		rig.t.Fatalf("stop definition %s's run: %v", defined.ID, err)
	}
	return defined.ID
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
	rig := newRewriteRig(t, nil)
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
	rig := newRewriteRig(t, nil)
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
	rig := newRewriteRig(t, nil)
	id := rig.stoppedDefinition()
	other := directServer(rig.served.deps)
	testcleanup.Add(t, func() { testwait.Returns(t, "the other process's run to end", other.detached.Wait) })
	claims := make(chan error, 2)
	for _, process := range []*server{rig.served, other} {
		go func() { claims <- process.resumeDefinition(t.Context(), id, "alice") }()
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
	other.detached.Wait()
	if attempts, calls := rig.definitionAttempts(id), rig.defineCalls(); attempts != 2 || calls != 2 {
		t.Fatalf("%d attempts and %d model calls, want the first run's and one recovered run's", attempts, calls)
	}
}
