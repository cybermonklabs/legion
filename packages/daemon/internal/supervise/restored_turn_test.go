package supervise

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

type stateAsks struct {
	*fake.Conn
	asks atomic.Int64
}

func (c *stateAsks) GetState(ctx context.Context) (runtime.ConnState, error) {
	c.asks.Add(1)
	return c.Conn.GetState(ctx)
}

func TestARestoredWorkingClaimIsNotAskedWhetherItsTurnRuns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	task := h.workingOnATask("implement the plan")
	restartWithNoShim(h)
	h.wantState(StateWorking)

	counted := &stateAsks{Conn: h.conn}
	h.conns.Register(h.token, counted)
	h.conn.FailGetState(errors.New("the shim did not answer get_state in time"))
	h.must(StreamHello{Claim: h.token, Generation: h.generation()})
	for range 3 {
		h.advance(testProbe)
		h.observe(runtime.Alive)
	}

	h.wantState(StateWorking)
	h.wantPrompts(1)
	if asks := counted.asks.Load(); asks != 0 {
		t.Fatalf("the restored claim's agent was asked %d times whether its turn runs, want never", asks)
	}
	if p := h.claim().Pending; p == nil || p.ID != task || p.ConfirmedAt.IsZero() {
		t.Fatalf("after the hello and the sweeps pending = %+v, want the turn's confirmed task %s kept", p, task)
	}

	h.conn.FailGetState(nil)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	if p := h.claim().Pending; p == nil || p.ID != task || p.ConfirmedAt.IsZero() {
		t.Fatalf("after the turn's end pending = %+v, want the turn's task %s held for its own result", p, task)
	}
}
