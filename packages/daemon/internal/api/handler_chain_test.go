package api

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// hookProbe is a handler that records each hook intake.ApplyFact gives a handler as it runs on
// it: the read before the fact's transaction (intake.Reader), the open and the settle around it
// (intake.Settler), and the apply.
type hookProbe struct {
	read, opened, applied, settled bool
}

func (p *hookProbe) ReadFact(ctx context.Context, _ store.TxPool, _ intake.Fact) context.Context {
	p.read = true
	return ctx
}

func (p *hookProbe) OpenFact(ctx context.Context) context.Context {
	p.opened = true
	return ctx
}

func (p *hookProbe) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	p.applied = true
	return intake.Result{}, nil
}

func (p *hookProbe) SettleFact(context.Context, pgx.Tx) error {
	p.settled = true
	return nil
}

// A route's handler ahead of the server's handlers (the completion route's workflow core) takes no
// hook from them: each of the server's handlers is read, opened, applied and settled as when the
// fact applies through them alone, the workflow's read of an agent's calls and its settle among
// them. The handler ahead gets every hook too.
func TestAHandlerAheadLeavesTheServersHandlersEveryHook(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	every := hookProbe{read: true, opened: true, applied: true, settled: true}
	for i, ahead := range []*hookProbe{nil, {}} {
		probe := &hookProbe{}
		s := &server{pool: h.store.Pool(), handlers: []intake.Handler{probe}}
		var err error
		if ahead == nil {
			_, err = s.apply(t.Context(), "api", fmt.Sprintf("hook-probe:%d", i), intake.HandoffComplete{Issue: "LEGION-208"})
		} else {
			_, err = s.apply(t.Context(), "api", fmt.Sprintf("hook-probe:%d", i), intake.HandoffComplete{Issue: "LEGION-208"}, ahead)
		}
		if err != nil {
			t.Fatalf("apply with ahead %v: %v", ahead != nil, err)
		}
		if *probe != every {
			t.Errorf("with a handler ahead %v the server's handler took the hooks %+v, want every one, %+v", ahead != nil, *probe, every)
		}
		if ahead != nil && *ahead != every {
			t.Errorf("the handler ahead took the hooks %+v, want every one, %+v", *ahead, every)
		}
	}
}
